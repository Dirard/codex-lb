package application

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync"
	"time"

	"codex-lb/internal/domain"
)

const (
	// liveCallLifetime is how long the subscription keeps a GPT-Live call
	// (session.started reports creation plus two hours); observation ends a
	// grace period after it.
	liveCallLifetime = 2 * time.Hour
	liveCallGrace    = 5 * time.Minute
	// liveStableAttachment resets the reattach backoff.
	liveStableAttachment = 30 * time.Second
)

// liveAttachDelays space the attempts to attach to a call whose media is not
// connected yet; the last one repeats until the attach window closes.
var liveAttachDelays = []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, 800 * time.Millisecond, time.Second}

// CodexLiveCallObserver attaches a read-only sideband to a GPT-Live call so
// the runtime can follow its usage.
type CodexLiveCallObserver interface {
	ObserveLiveCall(ctx context.Context, target CodexOperationTarget, callID string, observe func([]byte)) error
}

func (s *CodexOperations) CreateOpenAILiveSession(ctx context.Context, options CodexOperationOptions, body []byte) (CodexOperationResult, error) {
	if len(body) == 0 || len(body) > MaxRealtimeCallBytes {
		return CodexOperationResult{}, &ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid live session request"}
	}
	var object struct {
		Session struct {
			Model string `json:"model"`
		} `json:"session"`
		Transport struct {
			Type string `json:"type"`
			SDP  string `json:"sdp"`
		} `json:"transport"`
	}
	if json.Unmarshal(body, &object) != nil || object.Transport.Type != "webrtc" || strings.TrimSpace(object.Transport.SDP) == "" {
		return CodexOperationResult{}, &ProxyError{Code: "invalid_request", Status: 400, Message: "OpenAI Live requires a WebRTC SDP offer"}
	}
	model := strings.TrimSpace(object.Session.Model)
	if model == "" {
		model = "gpt-live-1.2"
	}
	if model != "gpt-live-1.2" {
		return CodexOperationResult{}, &ProxyError{Code: "model_not_available", Status: 404, Message: "This OpenAI Live source does not serve the requested model"}
	}
	body = ensureOpenAILiveModel(body, model)
	key, err := s.activeKey(ctx, options.KeyID)
	if err != nil {
		return CodexOperationResult{}, err
	}
	source, err := s.openAILiveSource(ctx, key, model)
	if err != nil {
		return CodexOperationResult{}, err
	}
	provider, ok := s.provider.(OpenAILiveProvider)
	if !ok {
		return CodexOperationResult{}, &ProxyError{Code: "live_unavailable", Status: 503, Message: "OpenAI Live support is not configured"}
	}
	if s.live == nil {
		return CodexOperationResult{}, &ProxyError{Code: "live_unavailable", Status: 503, Message: "OpenAI Live calls are not available"}
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return CodexOperationResult{}, err
	}
	defer release()
	observerRelease, err := s.live.acquire()
	if err != nil {
		return CodexOperationResult{}, err
	}
	observing := false
	defer func() {
		if !observing {
			observerRelease()
		}
	}()
	account, err := s.store.GetAccount(ctx, source.ID)
	if err != nil || account.Kind != domain.AccountExternal || account.Status != domain.AccountActive {
		return CodexOperationResult{}, &ProxyError{Code: "live_unavailable", Status: 503, Message: "The OpenAI Live source account is unavailable"}
	}
	target := CodexOperationTarget{Account: account, KeyID: key.ID, accountNeutral: true}
	reservationID := "req_" + rand.Text()
	attemptAt := s.now()
	if _, err := s.store.ReserveUsage(ctx, domain.ReservationRequest{
		ID: reservationID, APIKeyID: key.ID, AccountID: account.ID, AccountGeneration: account.Generation,
		RouteRevision: account.RouteRevision, Model: model, Budget: domain.LiveCallBudget(), Now: attemptAt,
	}); err != nil {
		return CodexOperationResult{}, reservationError(err)
	}
	result, sessionID, err := provider.CreateOpenAILiveSession(ctx, target, body)
	if err != nil || result.Status < 200 || result.Status >= 300 || sessionID == "" {
		_ = s.settle(ctx, reservationID, domain.UsageSettlement{Status: "failed"})
		if err == nil {
			err = &ProxyError{Code: "live_session_invalid_response", Status: 502, Message: "OpenAI Live returned an invalid session"}
		}
		return result, err
	}
	call := liveCall{options: options, target: target, callID: sessionID, model: model, reservation: reservationID,
		started: s.now(), attemptAt: attemptAt}
	if err := s.owners.SaveCodexResourceOwner(ctx, CodexResourceOwner{
		ResourceType: CodexResourceOpenAILive, ResourceID: sessionID, KeyID: key.ID,
		AccountID: account.ID, AccountGeneration: account.Generation, RouteRevision: account.RouteRevision,
		ExpiresAt: s.now().Add(liveCallLifetime + liveCallGrace),
	}); err != nil {
		// OpenAI has already created the session. Keep observing it even though
		// the client receives a binding failure, so an eventual session.closed
		// event can settle the reservation instead of leaking an active call.
		observing = s.live.start(observerRelease, func(observeCtx context.Context) {
			s.observeOpenAILiveCall(observeCtx, provider, call)
		})
		if !observing {
			s.settleOpenAILiveCall(ctx, call, liveObservation{stopped: true})
		}
		return CodexOperationResult{}, &ProxyError{Code: "live_session_binding_failed", Status: 503, Message: "OpenAI Live session could not be bound"}
	}
	observing = s.live.start(observerRelease, func(observeCtx context.Context) {
		s.observeOpenAILiveCall(observeCtx, provider, call)
	})
	if !observing {
		s.settleOpenAILiveCall(ctx, call, liveObservation{stopped: true})
	}
	return result, nil
}

func (s *CodexOperations) openAILiveSource(ctx context.Context, key domain.APIKey, model string) (domain.ModelSource, error) {
	sources, err := s.store.ListModelSources(ctx)
	if err != nil {
		return domain.ModelSource{}, err
	}
	for _, source := range sources {
		entry, served := source.Model(model)
		if !source.Enabled || !(source.SupportsLive || source.ProviderConfig.Live) || source.Kind != domain.ModelSourceOpenAICompatible || !served || !entry.Enabled || source.Validate() != nil {
			continue
		}
		if !s.openAILiveCredentialPresent(ctx, source.ID) {
			continue
		}
		if key.SourceAssignmentScopeEnabled && !contains(key.AssignedSourceIDs, source.ID) {
			continue
		}
		if len(key.AllowedModels) != 0 && !modelAllowed(key.AllowedModels, model) {
			continue
		}
		return source, nil
	}
	return domain.ModelSource{}, &ProxyError{Code: "live_unavailable", Status: 503, Message: "No permitted OpenAI Live source is available"}
}

func (s *CodexOperations) openAILiveCredentialPresent(ctx context.Context, accountID string) (present bool) {
	defer func() {
		if recover() != nil {
			present = false
		}
	}()
	credential, err := s.store.GetAccountCredential(ctx, accountID)
	if err != nil || len(credential.ExternalKeyEncrypted) == 0 {
		return false
	}
	if s.cipher == nil {
		return true
	}
	plain, err := s.cipher.Decrypt(credential.ExternalKeyEncrypted)
	return err == nil && len(plain) != 0
}

// ensureOpenAILiveModel makes the default explicit for OpenAI's session
// endpoint. The public API permits the model to be omitted, while the
// upstream session contract expects it inside the session object.
func ensureOpenAILiveModel(body []byte, model string) []byte {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil || envelope == nil {
		return body
	}
	var session map[string]json.RawMessage
	if raw := envelope["session"]; len(raw) != 0 && string(raw) != "null" {
		_ = json.Unmarshal(raw, &session)
	}
	if session == nil {
		session = map[string]json.RawMessage{}
	}
	if _, ok := session["model"]; !ok {
		session["model"], _ = json.Marshal(model)
		envelope["session"], _ = json.Marshal(session)
		updated, err := json.Marshal(envelope)
		if err == nil {
			return updated
		}
	} else {
		var value string
		if json.Unmarshal(session["model"], &value) != nil || strings.TrimSpace(value) == "" {
			session["model"], _ = json.Marshal(model)
			envelope["session"], _ = json.Marshal(session)
			updated, err := json.Marshal(envelope)
			if err == nil {
				return updated
			}
		}
	}
	return body
}

func (s *CodexOperations) observeOpenAILiveCall(ctx context.Context, observer OpenAILiveProvider, call liveCall) {
	var mu sync.Mutex
	var seen liveObservation
	observe := func(data []byte) {
		var event struct {
			Type  string          `json:"type"`
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(data, &event) != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if event.Type == "session.usage.updated" || event.Type == "session.closed" {
			if audioMS, known := openAILiveUsage(event.Usage); known {
				seen.audioMS = max(seen.audioMS, audioMS)
				seen.usageKnown = true
			}
			seen.closed = seen.closed || event.Type == "session.closed"
		}
	}
	config := s.live.config
	deadline := call.started.Add(liveCallLifetime + liveCallGrace)
	attachUntil := s.now().Add(config.AttachWindow)
	attempts, backoff := 0, config.RetryMin
	attached := false
	for {
		attemptCtx, cancel := context.WithDeadline(ctx, deadline)
		err := observer.ObserveOpenAILiveSession(attemptCtx, call.target, call.callID, observe)
		cancel()
		mu.Lock()
		closed := seen.closed
		mu.Unlock()
		if closed || ctx.Err() != nil || !s.now().Before(deadline) {
			break
		}
		var failure *ProviderFailure
		if errors.As(err, &failure) && (failure.Status == 404 || failure.Status == 410) {
			break
		}
		if errors.As(err, &failure) && failure.Code == "live_sideband_incomplete" {
			attached = true
		}
		if !attached && !s.now().Before(attachUntil) {
			break
		}
		var delay time.Duration
		if attempts < len(liveAttachDelays) {
			delay = liveAttachDelays[attempts]
			attempts++
		} else {
			delay, backoff = backoff, min(2*backoff, config.RetryMax)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	mu.Lock()
	observation := seen
	mu.Unlock()
	observation.stopped = ctx.Err() != nil && !observation.closed
	s.settleOpenAILiveCall(ctx, call, observation)
}

// settleOpenAILiveCall keeps the reservation held when the OpenAI sideband
// ended before a terminal session.closed event. A disconnected observer does
// not prove that the session was free, so reconciliation must decide the
// actual usage later. A terminal event has enough evidence for the regular
// Live accounting path and remains account-neutral because the external
// source has no ChatGPT quota health to update.
func (s *CodexOperations) settleOpenAILiveCall(ctx context.Context, call liveCall, observation liveObservation) {
	if !observation.closed || !observation.usageKnown {
		_ = retainUncertainUsage(ctx, s.store, call.reservation)
		return
	}
	s.settleLiveCall(ctx, call, observation)
}

func openAILiveUsage(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var values map[string]json.RawMessage
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return 0, false
	}
	var milliseconds float64
	known := false
	for _, field := range []struct {
		name       string
		multiplier float64
	}{
		{"seconds", 1000}, {"active_seconds", 1000}, {"total_seconds", 1000},
		{"audio_duration_ms", 1}, {"duration_ms", 1},
	} {
		value, ok := values[field.name]
		if !ok || string(value) == "null" {
			continue
		}
		var number float64
		if json.Unmarshal(value, &number) != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || number > 9e15 {
			return 0, false
		}
		known = true
		milliseconds = max(milliseconds, number*field.multiplier)
	}
	if !known || milliseconds > 9e18 {
		return 0, false
	}
	return int64(milliseconds), true
}

// LiveCallConfig bounds GPT-Live observation; zero values take the defaults.
type LiveCallConfig struct {
	// Observers is how many calls one worker meters at once.
	Observers int
	// AttachWindow is how long a new call may take to become attachable.
	AttachWindow time.Duration
	// RetryMin and RetryMax bound the backoff after a dropped sideband.
	RetryMin, RetryMax time.Duration
}

// liveObservers owns the metering sidebands of GPT-Live calls. Each outlives
// the request that created its call, so the runtime closes the group before
// storage.
type liveObservers struct {
	config LiveCallConfig
	slots  chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// ConfigureLiveCalls enables GPT-Live calls for apps. It must run before the
// first operation and is wired by the composition root.
func (s *CodexOperations) ConfigureLiveCalls(config LiveCallConfig) {
	if config.Observers <= 0 {
		config.Observers = 256
	}
	if config.AttachWindow <= 0 {
		config.AttachWindow = 30 * time.Second
	}
	if config.RetryMin <= 0 {
		config.RetryMin = 200 * time.Millisecond
	}
	if config.RetryMax < config.RetryMin {
		config.RetryMax = max(5*time.Second, config.RetryMin)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.live = &liveObservers{config: config, slots: make(chan struct{}, config.Observers), ctx: ctx, cancel: cancel}
}

// CloseLiveCalls stops observing GPT-Live calls: every observer settles what
// it knows and is joined, and later calls are refused.
func (s *CodexOperations) CloseLiveCalls() {
	if s.live == nil {
		return
	}
	s.live.mu.Lock()
	s.live.closed = true
	s.live.mu.Unlock()
	s.live.cancel()
	s.live.wg.Wait()
}

// acquire takes an observer slot without waiting.
func (o *liveObservers) acquire() (func(), error) {
	o.mu.Lock()
	closed := o.closed
	o.mu.Unlock()
	if closed {
		return nil, &ProxyError{Code: "live_calls_unavailable", Status: 503, Message: "GPT-Live calls are not available"}
	}
	select {
	case o.slots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-o.slots }) }, nil
	default:
		return nil, &ProxyError{Code: "live_calls_busy", Status: 503, Message: "Too many GPT-Live calls; retry later"}
	}
}

// start runs observe on its own goroutine until the group closes; it
// returns false once the group is closed.
func (o *liveObservers) start(release func(), observe func(context.Context)) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return false
	}
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		defer release()
		observe(o.ctx)
	}()
	return true
}

// liveCall is a created GPT-Live call and the reservation that pays for it.
type liveCall struct {
	options     CodexOperationOptions
	target      CodexOperationTarget
	callID      string
	model       string
	reservation string
	started     time.Time
	attemptAt   time.Time
}

// liveObservation is what an observer learned about its call.
type liveObservation struct {
	audioMS    int64
	usageKnown bool
	attached   bool
	closed     bool
	stopped    bool
}

// CreateAppLiveCall completes an app's GPT-Live session, reserves the call
// budget on a subscription account, creates the call with the quicksilver
// alpha and binds its owner, then leaves an observer to meter the call.
func (s *CodexOperations) CreateAppLiveCall(ctx context.Context, options CodexOperationOptions, credential RealtimeCredential,
	contentType string, body []byte, model string) (CodexOperationResult, error) {
	if len(body) == 0 || len(body) > MaxRealtimeCallBytes {
		return CodexOperationResult{}, &ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid live call request"}
	}
	sdp, session, err := realtimeOffer(contentType, body)
	if err != nil {
		return CodexOperationResult{}, err
	}
	if session == nil {
		session = credential.Session
	}
	session, model, err = liveSession(session, model)
	if err != nil {
		return CodexOperationResult{}, err
	}
	key, err := s.activeKey(ctx, options.KeyID)
	if err != nil {
		return CodexOperationResult{}, err
	}
	observer, ok := s.provider.(CodexLiveCallObserver)
	if !ok || s.live == nil {
		return CodexOperationResult{}, &ProxyError{Code: "live_calls_unavailable", Status: 503, Message: "GPT-Live calls are not available"}
	}
	release, err := s.live.acquire()
	if err != nil {
		return CodexOperationResult{}, err
	}
	observing := false
	defer func() {
		if !observing {
			release()
		}
	}()
	resolved, err := s.resolveConversationOwner(ctx, options)
	if err != nil {
		return CodexOperationResult{}, err
	}
	candidates, err := s.voiceAccounts(ctx, key.ID, resolved.Owner)
	if err != nil {
		return CodexOperationResult{}, err
	}
	offer, _ := json.Marshal(struct {
		SDP     string          `json:"sdp"`
		Session json.RawMessage `json:"session"`
	}{sdp, session})
	var result CodexOperationResult
	for _, account := range candidates[:min(voiceAttempts, len(candidates))] {
		call := liveCall{options: options, model: model, reservation: "req_" + rand.Text(), started: s.now(),
			target: CodexOperationTarget{Account: account, KeyID: key.ID, SessionID: options.upstreamSessionID(account.ID),
				TurnState: resolved.UpstreamTurnState, accountNeutral: true}}
		call.attemptAt = s.now()
		if _, err := s.store.ReserveUsage(ctx, domain.ReservationRequest{
			ID: call.reservation, APIKeyID: key.ID, AccountID: account.ID, AccountGeneration: account.Generation, RouteRevision: account.RouteRevision,
			Model: model, Budget: domain.LiveCallBudget(), Now: call.attemptAt,
		}); err != nil {
			return CodexOperationResult{}, reservationError(err)
		}
		result, err = s.dispatchRealtimeCall(ctx, options, call.target, CodexControlRequest{
			Method: "POST", Path: "realtime/calls", Query: [][2]string{{"intent", "quicksilver"}, {"architecture", "avas"}},
			Body: offer, ContentType: "application/json", RealtimeHeaders: CodexRealtimeHeaders{Alpha: domain.LiveAlpha},
		})
		if err != nil {
			// No call exists, so nothing ran: the reservation goes back unused.
			_ = s.settle(ctx, call.reservation, domain.UsageSettlement{Status: "released"})
			cooldown, refused := voiceQuotaRefusal(err)
			if !refused {
				return result, err
			}
			// A limit refusal created nothing, so the next account may try.
			s.voice.refuse(account.ID, s.now().Add(cooldown))
			continue
		}
		call.callID = realtimeCallID(resultHeaderValue(result.Headers, "Location"))
		counted := s.voice.begin(account.ID)
		observing = s.live.start(release, func(ctx context.Context) {
			defer counted()
			s.observeLiveCall(ctx, observer, call)
		})
		if !observing {
			// The worker began stopping while the call was created.
			counted()
			s.settleLiveCall(ctx, call, liveObservation{stopped: true})
		}
		result.ContentType = "application/sdp"
		result.Headers = map[string][]string{"Location": {"/v1/live/" + call.callID}}
		return result, nil
	}
	return result, err
}

// liveSession completes an app's GPT-Live session: a missing model becomes
// the requested or default Live model and a missing delegation the client
// one, while present fields pass unchanged.
func liveSession(session json.RawMessage, model string) (json.RawMessage, string, error) {
	invalid := &ProxyError{Code: "invalid_request", Status: 400, Message: "session must be an object", Param: "session"}
	fields := map[string]json.RawMessage{}
	if session != nil && (json.Unmarshal(session, &fields) != nil || fields == nil) {
		return nil, "", invalid
	}
	if raw, ok := fields["model"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &model) != nil {
			model = ""
		}
	} else {
		if model == "" {
			model = domain.DefaultLiveModel
		}
		fields["model"], _ = json.Marshal(model)
	}
	if !domain.ValidRealtimeModel(model) {
		return nil, "", &ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid live model", Param: "model"}
	}
	if _, ok := fields["delegation"]; !ok {
		fields["delegation"] = json.RawMessage(`{"type":"client"}`)
	}
	completed, _ := json.Marshal(fields)
	return completed, model, nil
}

// observeLiveCall attaches a read-only sideband on the creating account,
// tracks the cumulative audio duration and settles the reservation once at
// the Live price when observation ends.
func (s *CodexOperations) observeLiveCall(ctx context.Context, observer CodexLiveCallObserver, call liveCall) {
	var mu sync.Mutex
	var seen liveObservation
	deadline := call.started.Add(liveCallLifetime + liveCallGrace)
	observe := func(data []byte) {
		var event struct {
			Type    string `json:"type"`
			Session struct {
				ExpiresAt int64 `json:"expires_at"`
			} `json:"session"`
			Usage struct {
				AudioDurationMS int64 `json:"audio_duration_ms"`
			} `json:"usage"`
			UsageLimit struct {
				Status       json.RawMessage `json:"status"`
				ResetSeconds json.RawMessage `json:"reset_seconds"`
			} `json:"usage_limit"`
		}
		if json.Unmarshal(data, &event) != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch event.Type {
		case "session.started":
			if event.Session.ExpiresAt > 0 {
				deadline = time.Unix(event.Session.ExpiresAt, 0).Add(liveCallGrace)
			}
		case "session.usage.updated", "session.closed":
			seen.audioMS = max(seen.audioMS, event.Usage.AudioDurationMS)
			seen.closed = seen.closed || event.Type == "session.closed"
			if status := event.UsageLimit.Status; len(status) != 0 && string(status) != "null" {
				// The subscription's voice limit is near: new calls go elsewhere.
				var reset float64
				_ = json.Unmarshal(event.UsageLimit.ResetSeconds, &reset)
				s.voice.warn(call.target.Account.ID, s.now().Add(voiceCooldown(reset)))
			}
		}
	}
	config := s.live.config
	attachUntil := s.now().Add(config.AttachWindow)
	attempts, backoff := 0, config.RetryMin
	attached := false
	for {
		mu.Lock()
		until := deadline
		mu.Unlock()
		attemptCtx, cancel := context.WithDeadline(ctx, until)
		began := s.now()
		err := observer.ObserveLiveCall(attemptCtx, call.target, call.callID, observe)
		cancel()
		mu.Lock()
		closed := seen.closed
		mu.Unlock()
		var failure *ProviderFailure
		refused := errors.As(err, &failure) && failure.Code == "live_observer_unavailable"
		if err == nil || errors.As(err, &failure) && failure.Code == "live_observer_disconnected" {
			attached = true
		}
		now := s.now()
		if closed || ctx.Err() != nil || !now.Before(until) {
			break
		}
		var delay time.Duration
		switch {
		case !attached:
			// Media may still be connecting; only the attach window waits.
			if now.Before(attachUntil) {
				delay = liveAttachDelays[min(attempts, len(liveAttachDelays)-1)]
				attempts++
			}
		case refused && (failure.Status == 404 || failure.Status == 410):
			// The call is over and its sideband with it.
		default:
			if now.Sub(began) >= liveStableAttachment {
				backoff = config.RetryMin
			}
			delay, backoff = backoff, min(2*backoff, config.RetryMax)
		}
		if delay == 0 {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
	mu.Lock()
	observation := seen
	mu.Unlock()
	observation.attached = attached
	observation.stopped = ctx.Err() != nil && !observation.closed
	s.settleLiveCall(ctx, call, observation)
}

// settleLiveCall charges a call's known audio duration once at the Live
// price.
func (s *CodexOperations) settleLiveCall(ctx context.Context, call liveCall, observation liveObservation) {
	status, code := "success", ""
	switch {
	case observation.closed:
	case observation.stopped:
		status, code = "cancelled", "live_usage_incomplete"
	case !observation.attached:
		status, code = "error", "live_call_unobserved"
	default:
		status, code = "error", "live_usage_incomplete"
	}
	usage, err := domain.LiveUsage(observation.audioMS)
	if err != nil {
		usage, code = domain.UsageAmount{}, "invalid_upstream_usage"
		if status == "success" {
			status = "error"
		}
	}
	options := call.options
	options.Transport = "webrtc"
	event := s.usageEvent(options, call.target.Account, call.model, "live_session", status, CodexOperationResult{ErrorCode: code}, usage,
		call.reservation, call.started, call.attemptAt)
	settlement := "finalized"
	if status != "success" {
		settlement = "failed"
	}
	// A failed write leaves the reservation to reconciliation.
	_ = s.settle(ctx, call.reservation, domain.UsageSettlement{Status: settlement, Event: event})
}
