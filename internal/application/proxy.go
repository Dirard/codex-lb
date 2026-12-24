package application

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

type ProxyStore interface {
	Accounts
	AccountQuotaMetadata
	AccountSelectionSnapshots
	QuotaCandidateAccounts(context.Context, string) ([]domain.Account, error)
	APIKeys
	UsageLedger
	Settings
	Continuations
	ResponseFinalizer
	CodexResourceOwners
	ScopedOwnerAccounts
	CapabilityLineageStore
	AffinityRoutingStore
	ModelChecks
}

type ProxyConfig struct {
	MaxStreams         int
	MaxQueued          int
	QueueTimeout       time.Duration
	ResponseTimeout    time.Duration
	ContinuationTTL    time.Duration
	ContinuationBounds domain.ContinuationBounds
}

type ResponseOptions struct {
	KeyID                  string
	Codex                  bool
	SessionID              string
	ThreadID               string
	ClientAffinity         string
	NativeCodexClient      bool
	NativeTransportHint    bool
	CompatibilityMetadata  map[string]string
	TurnState              string
	SynthesizedTurnState   bool
	ConversationID         string
	UserAgent              string
	UserAgentGroup         string
	ClientIP               string
	Transport              string
	CapabilityHeaderValues []string
	ParentTaskIDs          []string
	WindowIDs              []string
	CapabilityRoute        *CapabilityRoute
	LiteState              *ResponsesLiteState
	WebSocketMessageBytes  int
	OnDispatch             func()
	// OnResponseID observes startup before buffering; an empty ID ends the attempt.
	OnResponseID func(string)
	// OnInterruptReady exposes a request-owned control queue; nil revokes it.
	OnInterruptReady func(chan<- string)
}

type Proxy struct {
	OpenResponsePrelude func() (ResponsePrelude, error)
	store               ProxyStore
	provider            ResponseProvider
	cipher              SecretCipher
	config              ProxyConfig
	streams             chan struct{}
	admitted            chan struct{}
	admissionMu         sync.Mutex
	draining            chan struct{}
	stopping            bool
	nextAccount         atomic.Uint64
	selectionMu         sync.Mutex
	lastSelected        map[string]uint64
	accountAdmission    *accountAdmission
	ResolvePrice        func(context.Context, domain.Account, string) (pricing.Price, error)
	Diagnostics         DiagnosticRecorder
	Catalog             ModelCatalogRoutingPolicy
	Capabilities        *CapabilityRouter
	compact             *CodexOperations
	stateless           statelessResponses
	audio               accountRefusals
	failedMoves         accountRefusals   // Accounts and chats whose move failed.
	leftAccounts        accountRefusals   // Accounts that chats left for a better model.
	omitted             omittedRecordings // Recordings that chats went on without.

	// sessions closes when drain or retirement began: long-lived client
	// sessions end at their next idle point. Retirement alone keeps admission
	// open. Guarded by admissionMu, like the fields below.
	sessions chan struct{}
	retiring bool
	// Tokens this process holds in streams/admitted for its peers' work, and
	// the counts the latest peer load asks for (see SetPeerLoad).
	peerStreams, peerAdmitted             int
	peerStreamsWanted, peerAdmittedWanted int
}

func NewProxy(store ProxyStore, provider ResponseProvider, cipher SecretCipher, config ProxyConfig) *Proxy {
	if config.MaxStreams <= 0 {
		config.MaxStreams = 512
	}
	if config.MaxQueued <= 0 {
		config.MaxQueued = 128
	}
	if config.QueueTimeout <= 0 {
		config.QueueTimeout = 15 * time.Second
	}
	if config.ResponseTimeout <= 0 {
		config.ResponseTimeout = 2 * time.Hour
	}
	if config.ContinuationTTL <= 0 {
		config.ContinuationTTL = 24 * time.Hour
	}
	if config.ContinuationBounds.MaxRecords <= 0 {
		config.ContinuationBounds.MaxRecords = defaultContinuationBounds.MaxRecords
	}
	if config.ContinuationBounds.MaxContextBytes <= 0 {
		config.ContinuationBounds.MaxContextBytes = defaultContinuationBounds.MaxContextBytes
	}
	return &Proxy{store: store, provider: provider, cipher: cipher, config: config, streams: make(chan struct{}, config.MaxStreams), admitted: make(chan struct{}, config.MaxStreams+config.MaxQueued), draining: make(chan struct{}), sessions: make(chan struct{}), accountAdmission: newAccountAdmission(), Capabilities: NewCapabilityRouter(store), ResolvePrice: func(_ context.Context, account domain.Account, model string) (pricing.Price, error) {
		if account.Kind != domain.AccountChatGPT {
			return pricing.Price{}, pricing.ErrUnpriced
		}
		_, price, err := pricing.LookupCodex(model)
		return price, err
	}}
}

// Acquire shares the server's bounded admission and drain state with ancillary
// Codex operations and operator-enabled synthetic requests.
func (p *Proxy) Acquire(ctx context.Context) (func(), error) { return p.acquire(ctx) }

func (p *Proxy) ConfigureCompaction(operations *CodexOperations) { p.compact = operations }

func (p *Proxy) Respond(ctx context.Context, options ResponseOptions, body json.RawMessage, emit func(ResponseEvent) error) (ResponseResult, error) {
	started := time.Now()
	key, err := RequireGeneralKey(activeProxyKey(ctx, p.store, options.KeyID, started))
	if err != nil {
		return ResponseResult{}, err
	}
	var route CapabilityRoute
	if options.CapabilityRoute == nil {
		signal, prepared, err := p.PrepareCapability(ctx, options, body)
		if err != nil {
			return ResponseResult{}, err
		}
		body, route = signal.Payload, prepared
		options.CapabilityRoute = &route
	} else {
		// The ingress may prevalidate a raw WebSocket frame, but an internal caller
		// cannot use that route to bypass the real-key and transport boundary.
		if options.KeyID == domain.LocalProxyKeyID && options.CapabilityRoute.RequireSecurityWorkAuthorized {
			return ResponseResult{}, capabilityForbidden("capability_signal_untrusted", "Required capability signal requires an authenticated proxy API key")
		}
		if options.CapabilityRoute.RequireSecurityWorkAuthorized && options.Transport != CapabilityTransportWebSocket {
			return ResponseResult{}, capabilityTransportUnsupported()
		}
		route = *options.CapabilityRoute
	}
	settings, err := p.store.LoadSettings(ctx)
	if err != nil {
		return ResponseResult{}, err
	}
	request, err := parseResponse(body, key, settings, options.Codex)
	if err != nil {
		return ResponseResult{}, err
	}
	if err := prepareResponsesLite(&request, options); err != nil {
		return ResponseResult{}, err
	}
	if request.Stream && emit == nil {
		return ResponseResult{}, errors.New("stream consumer is required")
	}
	if request.CompactionTrigger && request.Stream && options.Transport != CapabilityTransportWebSocket {
		ctx, cancel := context.WithTimeout(ctx, p.config.ResponseTimeout)
		defer cancel()
		return p.compactTriggered(ctx, options, request, emit)
	}
	ctx, cancel := context.WithTimeout(ctx, p.config.ResponseTimeout)
	defer cancel()
	release, err := p.acquire(ctx)
	if err != nil {
		return ResponseResult{}, err
	}
	defer release()
	queueMS := time.Since(started).Milliseconds()
	resolved, storedHistory, err := p.resolveOwner(ctx, options, request)
	if resolved.Former != nil {
		p.retireRequiredSocket(route, resolved.Former.AccountID, key.ID)
		if route.RequireSecurityWorkAuthorized {
			return ResponseResult{}, ownerUnavailable() // Only a quota refusal moves such a conversation.
		}
	}
	if err != nil {
		return ResponseResult{}, err
	}
	defer storedHistory.join()
	// A continuation may submit only its new text while the audio lives in the
	// encrypted history of the previous response. Transport selection must see
	// that media before the upstream request is dispatched.
	if resolved.Owner != nil {
		if stored, loadErr := storedHistory.get(); loadErr == nil {
			request.includeHistoryAudio(stored)
		}
	}
	var history responseContext
	var historyErr error
	owner, former := resolved.Owner, resolved.Former
	fileOwner, err := p.resolveFileOwner(ctx, key.ID, request.Object["input"])
	if err != nil {
		return ResponseResult{}, err
	}
	fileOwnerID := fileOwner.AccountID
	if err := resolved.validateFileOwner(fileOwnerID, fileOwner.AccountGeneration, fileOwner.RouteRevision); err != nil {
		return ResponseResult{}, err
	}
	var affinity *requestAffinity
	if owner == nil && fileOwnerID == "" {
		affinity, err = lookupRequestAffinity(ctx, p.store, key.ID, options.identity(), options.ClientAffinity, request, settings)
		if err != nil {
			return ResponseResult{}, err
		}
	}
	// After the affinity lookup, whose key may depend on the original input, and
	// before the choice of an account, which old recordings must not affect.
	recordings := options.identity().recordings(key.ID, request.Model)
	noted, err := p.omitted.apply(recordings, &request, time.Now())
	if err != nil {
		return ResponseResult{}, err
	}
	if noted {
		options.WebSocketMessageBytes = 0 // The client's frame is not what is sent.
		if owner != nil {
			if stored, loadErr := storedHistory.get(); loadErr == nil {
				request.includeHistoryAudio(stored)
			}
		}
	}
	if former != nil && request.FilePinned && (fileOwnerID == "" || fileOwnerID == former.AccountID) {
		return ResponseResult{}, ownerUnavailable()
	}
	var pinned domain.Account
	if former != nil {
		if pinned, err = p.store.GetAccount(ctx, former.AccountID); err != nil {
			return ResponseResult{}, err
		}
	}
	if owner != nil {
		pinned, err = p.store.GetAccount(ctx, owner.AccountID)
		if err != nil || !heldBy(*owner, pinned) {
			p.retireRequiredSocket(route, owner.AccountID, key.ID)
			return ResponseResult{}, ownerUnavailable()
		}
		if owner, err = p.currentOwner(ctx, owner, pinned, request.Model); err != nil {
			return ResponseResult{}, err
		}
	}
	if owner != nil && owner.QuotaRefused && (request.FilePinned || request.Previous != "" && owner.FilePinned) {
		return ResponseResult{}, replayUnavailable(errAccountBound)
	}
	var account domain.Account
	var price pricing.Price
	var accountLease *accountLease
	defer func() { accountLease.release() }()
	var moved *departure
	if owner != nil && fileOwnerID == "" {
		if moved = p.leaveSubstitute(ctx, key.ID, request, settings, route, *owner, pinned, storedHistory); moved != nil {
			// From here on the turn is one whose owner refused quota.
			left := *owner
			left.QuotaRefused = true
			owner, request = &left, moved.request
			account, price, accountLease = moved.account, moved.price, moved.lease
		}
	}
	if owner != nil && owner.QuotaRefused {
		// The replay below is built before dispatch and needs the history now.
		if history, err = storedHistory.get(); err != nil {
			return ResponseResult{}, resendConversation() // Only a named response has one.
		}
		request.ResponsesLite = request.ResponsesLite || inputUsesResponsesLite(history.Items)
	}
	if moved != nil {
		// The account is chosen.
	} else if fileOwnerID != "" && owner == nil {
		account, err = p.store.ScopedAccountForOwner(ctx, key.ID, fileOwnerID, time.Now())
		if err != nil || account.Generation != fileOwner.AccountGeneration || account.RouteRevision != fileOwner.RouteRevision {
			p.retireRequiredSocket(route, fileOwnerID, key.ID)
			return ResponseResult{}, ownerUnavailable()
		}
		if _, err := FilterCapabilityAccounts(route, []domain.Account{account}, fileOwnerID); err != nil {
			p.retireRequiredSocket(route, fileOwnerID, key.ID)
			return ResponseResult{}, err
		}
		if _, err := p.catalogAccounts(&request, []domain.Account{account}, account.ID); err != nil {
			p.retireRequiredSocket(route, fileOwnerID, key.ID)
			return ResponseResult{}, err
		}
		price, err = p.ResolvePrice(ctx, account, request.Model)
		if err == nil {
			_, accountLease, err = p.admittedAccount(ctx, []accountCandidate{{account: account, price: price}}, settings, key.ID, true, true)
		}
	} else {
		account, price, accountLease, err = p.selectAccountAdmitted(ctx, key.ID, &request, settings, route, owner, pinned, nil, owner != nil && !owner.QuotaRefused, true, affinity.preferredAccountID())
		if owner != nil && ownerCannotServe(err) && !request.FilePinned && !route.RequireSecurityWorkAuthorized {
			if request.Previous != "" && !owner.FilePinned {
				return ResponseResult{}, resendConversation()
			}
			if request.Previous == "" {
				// The account lost the model or never had it. The chat goes on elsewhere.
				owner, former = nil, owner
				account, price, accountLease, err = p.selectAccountAdmitted(ctx, key.ID, &request, settings, route, nil, pinned, nil, false, true)
				if err == nil && heldBy(*former, account) { // For new work an incomplete catalog rules nobody out.
					accountLease.release()
					account, price, accountLease, err = p.selectAccountAdmitted(ctx, key.ID, &request, settings, route, nil, pinned, map[string]bool{pinned.ID: true}, false, true)
				}
			}
		}
	}
	if err != nil {
		return ResponseResult{}, err
	}
	if request.CompactionTrigger && account.Kind != domain.AccountChatGPT {
		return ResponseResult{}, compactionUnsupported()
	}
	if err := request.resolveReasoningEffort(account.Kind); err != nil {
		return ResponseResult{}, err
	}
	request.PreserveReasoning = account.Kind == domain.AccountExternal
	wire := request.Wire
	if !request.WireClean {
		wire, _ = json.Marshal(request.Object)
	}
	if options.Transport == CapabilityTransportWebSocket && request.Previous != "" && owner != nil && !owner.QuotaRefused {
		// An HTTP answer has no connection, and this one cannot carry the message.
		tooLarge := account.Kind == domain.AccountChatGPT && !owner.FilePinned && httpCanServe(options, request, settings) &&
			max(options.WebSocketMessageBytes, len(wire)) > p.webSocketMessageLimit()
		if tooLarge || p.stateless.contains(*owner) {
			return ResponseResult{}, resendConversation()
		}
	}
	if owner != nil && owner.QuotaRefused {
		if err := request.loadInput(); err != nil {
			return ResponseResult{}, err
		}
		if request.Previous != "" && len(owner.ContextEncrypted) == 0 {
			return ResponseResult{}, resendConversation() // It is not bound: checked above.
		}
		if wire, err = replayBody(request, history); err != nil {
			return ResponseResult{}, request.replayRefusal(err)
		}
	}
	// rebuilt is the conversation for an account that does not hold it.
	rebuilt := func() (json.RawMessage, error) {
		if former != nil {
			return newBody(request) // There is no owner to return to.
		}
		return replayBody(request, history)
	}
	if former != nil {
		if wire, err = rebuilt(); err != nil {
			return ResponseResult{}, err
		}
	}
	excluded := map[string]bool{}
	hydrated := former != nil || owner != nil && owner.QuotaRefused
	audioReplaced := false
	// firstRefused is the attempt that first met an audio refusal. Its account
	// gets the notes with its own body when no account takes the audio (R9).
	type audioAttempt struct {
		account  domain.Account
		price    pricing.Price
		request  responseRequest
		wire     json.RawMessage
		hydrated bool
		refusal  error
	}
	var firstRefused *audioAttempt
	var audioRefusers []string
	// stay sends the turn to the first refusing account with notes instead of
	// old audio, else returns its refusal. nil means: dispatch again.
	stay := func() error {
		first := firstRefused
		account, price, request, wire, hydrated = first.account, first.price, first.request, first.wire, first.hydrated
		continuation := owner != nil && request.Previous != "" && !hydrated
		historyMissing := continuation && len(owner.ContextEncrypted) == 0
		if history, historyErr = storedHistory.get(); historyErr != nil {
			historyMissing = true
		}
		resend := continuation && options.Transport == CapabilityTransportWebSocket
		if !request.CompactionTrigger && hasNewAudio(request.Input) {
			if resend && historyMissing && !owner.FilePinned {
				return resendConversation() // The complete conversation can move.
			}
			return first.refusal
		}
		complete := wire
		if continuation {
			err := errInvalidStoredContinuation
			if !historyMissing {
				complete, err = ownBody(request, history)
			}
			if err != nil && resend {
				return resendConversation() // Notes need the complete conversation.
			}
			if err != nil {
				return first.refusal
			}
			request.FilePinned = request.FilePinned || owner.FilePinned // The history came along.
		}
		text, ok := request.withoutAudio(complete)
		if !ok {
			return first.refusal
		}
		request, wire, audioReplaced = text, text.Wire, true
		options.WebSocketMessageBytes = 0
		hydrated = hydrated || continuation
		storedHistory, history, historyErr = nil, responseContext{}, nil
		for _, id := range audioRefusers {
			delete(excluded, id) // These accounts can answer the text.
		}
		_, lease, err := p.admittedAccount(ctx, []accountCandidate{{account: account, price: price}}, settings, key.ID, true, true)
		accountLease = lease
		return err
	}
	// reroute realizes use cases 1 and 3 of specs/audio-capable-routing.md for
	// an account that does not accept the request's audio: move the turn to
	// another permitted account, else stay. nil means: dispatch again.
	reroute := func(refusal error) error {
		if err := request.loadInput(); err != nil {
			return err
		}
		continuation := owner != nil && request.Previous != ""
		historyMissing := continuation && len(owner.ContextEncrypted) == 0
		if history, historyErr = storedHistory.get(); historyErr != nil {
			historyMissing = true
		}
		if firstRefused == nil {
			original := request
			original.Object = maps.Clone(request.Object) // Selection may change the service tier.
			firstRefused = &audioAttempt{account: account, price: price, request: original, wire: wire, hydrated: hydrated, refusal: refusal}
		}
		audioRefusers = append(audioRefusers, account.ID)
		excluded[account.ID] = true
		if fileOwnerID != "" || request.FilePinned || historyMissing || continuation && owner.FilePinned || keepsStickyConversation(owner, account) {
			return stay()
		}
		request.SkipAudioRefusers = request.CompactionTrigger || !hasNewAudio(request.Input)
		next, nextPrice, nextLease, err := p.selectAccountAdmitted(ctx, key.ID, &request, settings, route, nil, account, excluded, false, true)
		request.SkipAudioRefusers = false
		if err != nil {
			if noOtherAccount(err) {
				return stay()
			}
			return err
		}
		// Built after selection, which may change the service tier.
		moved := request.Wire
		if owner != nil || hydrated {
			moved, err = rebuilt()
		} else if !request.WireClean {
			moved, err = json.Marshal(request.Object)
		}
		if err != nil {
			nextLease.release()
			return stay()
		}
		account, price, accountLease, wire = next, nextPrice, nextLease, moved
		hydrated = hydrated || owner != nil
		request.ResponsesLite = request.ResponsesLite || inputUsesResponsesLite(history.Items)
		return nil
	}
	var output *responseOutput
	defer func() { output.close() }()
	for {
		output.close() // A quota replay must discard the rejected owner's prelude.
		if err := ctx.Err(); err != nil {
			return ResponseResult{}, err
		}
		if request.RequiresAudio && p.audio.refused(account, request.Model, time.Now()) {
			if err := request.loadInput(); err != nil {
				return ResponseResult{}, err
			}
			if request.CompactionTrigger || !hasNewAudio(request.Input) {
				// Its answer is known, and old audio needs no answer of its own (R10).
				accountLease.release()
				accountLease = nil
				if err := reroute(AudioRefusal()); err != nil {
					return ResponseResult{}, err
				}
				continue
			}
		}
		id := "req_" + rand.Text()
		attemptAt := time.Now()
		useWebSocket, allowHTTPFallback := responseTransport(options, request, settings, key, account, wire, hydrated, p.webSocketMessageLimit())
		// A queued frame may have acquired a WebSocket-only requirement since ingress.
		bridge := (!useWebSocket || allowHTTPFallback) && options.Transport == CapabilityTransportWebSocket && account.Kind == domain.AccountChatGPT
		if bridge {
			required, err := p.store.IsCapabilityRequired(ctx, domain.TrustedCyberCapability, key.ID, route.Aliases)
			if err != nil {
				return ResponseResult{}, capabilityUnavailable()
			}
			if required && !useWebSocket {
				return ResponseResult{}, capabilityTransportUnsupported()
			}
			if required {
				bridge, allowHTTPFallback = false, false
			}
		}
		// Select a supported transport before reserving budget: Codex retries
		// this service-level WS error over HTTP with its complete context.
		if options.Transport == CapabilityTransportWebSocket && account.Kind == domain.AccountExternal && !useWebSocket {
			return ResponseResult{}, &ProxyError{Code: "model_source_requires_http_transport", Status: 503, Message: "This model source requires HTTP transport; retry the request over HTTP"}
		}
		budget := domain.UsageAmount{InputTokens: max(1, min(8192, int64(len(wire)/4))), OutputTokens: request.MaxOutput}
		if account.Kind == domain.AccountChatGPT {
			// A rejected wire parameter cannot promise a smaller billed response.
			budget.OutputTokens = max(budget.OutputTokens, defaultOutputTokenEstimate)
		}
		budget.CostMicrodollars, err = price.Cost(budget, request.Tier)
		if err != nil {
			return ResponseResult{}, err
		}
		_, err = p.store.ReserveUsage(ctx, domain.ReservationRequest{ID: id, APIKeyID: key.ID, AccountID: account.ID, AccountGeneration: account.Generation, RouteRevision: account.RouteRevision,
			Continuation: fileOwnerID != "" || owner != nil && account.ID == owner.AccountID,
			Model:        request.Model, Budget: budget, Now: attemptAt, Affinity: affinity.cas(account.ID, attemptAt)})
		if err != nil {
			return ResponseResult{}, reservationError(err)
		}
		// Fresh replay severs inherited trust. Only its retained Lite prefix can
		// enable the new request; no previous owner signal crosses accounts.
		lite := request.ResponsesLite || hydrated && inputUsesResponsesLite(history.Items) || !hydrated && useWebSocket && request.ResponsesLite
		lite = lite && account.Kind == domain.AccountChatGPT
		output = newResponseOutput(responsesLiteOutput(options, request.Model, lite, emit), p.OpenResponsePrelude)
		target := ResponseTarget{Account: account, KeyID: key.ID, UseWebSocket: useWebSocket, SSEToWebSocket: bridge,
			AllowHTTPFallback: allowHTTPFallback, RequiredCapability: route.RequireSecurityWorkAuthorized, ResponsesLite: lite}
		target.OnInterruptReady = options.OnInterruptReady
		if !hydrated {
			target.CompatibilityMetadata = options.CompatibilityMetadata
		}
		if accountLease != nil {
			target.OnFirstUpstreamEvent = accountLease.releaseCreate
		}
		target.SessionID = options.identity().upstreamSessionID(key.ID, account.ID)
		if !hydrated && (fileOwnerID != "" || owner != nil && account.ID == owner.AccountID && !owner.QuotaRefused) {
			target.TurnState = resolved.UpstreamTurnState
		}
		var consumer func(ResponseEvent) error
		var diagnostics DiagnosticEvents
		var deliveryErr error
		marked := map[string]bool{}
		var capabilityErr error
		markResponse := func(ids ...string) error {
			if !route.RequireSecurityWorkAuthorized {
				return nil
			}
			var newIDs []string
			for _, responseID := range ids {
				if responseID != "" && !marked[responseID] {
					newIDs = append(newIDs, responseID)
				}
			}
			if len(newIDs) == 0 {
				return nil
			}
			if err := p.Capabilities.MarkResponseCreated(ctx, key.ID, newIDs...); err != nil {
				capabilityErr = err
				return err
			}
			for _, responseID := range newIDs {
				marked[responseID] = true
			}
			return nil
		}
		if request.Stream {
			consumer = func(event ResponseEvent) error {
				switch event.Type {
				case "response.created", "response.in_progress", "response.completed", "response.failed", "response.incomplete":
					responseID := responseEventID(event.Data)
					if err := markResponse(responseID); err != nil {
						return err
					}
					if options.OnResponseID != nil && (event.Type == "response.created" || event.Type == "response.in_progress") {
						options.OnResponseID(responseID)
					}
				}
				if p.Diagnostics != nil {
					diagnostics.Add(event)
				}
				deliveryErr = output.send(event)
				return deliveryErr
			}
		}
		if options.OnDispatch != nil {
			options.OnDispatch()
		}
		storedHistory.start() // Decrypt and parse beside the upstream call.
		result, callErr := p.dispatch(ctx, target, wire, consumer)
		if options.OnResponseID != nil {
			options.OnResponseID("")
		}
		affinity = nil // Retries use quota/replay rules, never locality hints.
		accountLease.release()
		accountLease = nil
		if deliveryErr != nil {
			callErr = deliveryErr // Adapters must not disguise a local delivery/buffer failure as upstream_error.
		}
		if capabilityErr == nil && callErr == nil {
			if err := markResponse(result.ResponseID); err != nil {
				callErr = err
			}
		}
		if capabilityErr != nil {
			callErr = capabilityErr
		}
		if callErr == nil && result.ResponseID == "" {
			callErr = &ProviderFailure{Code: "invalid_upstream_response", Status: 502, Dispatched: true}
		}
		if callErr == nil && !result.Failed && !result.UsageKnown &&
			!(account.Kind == domain.AccountExternal && result.AllowMissingUsage && !nativeKeyRequiresUsage(key, request.Model)) {
			callErr = &ProviderFailure{Code: "usage_unavailable", Status: 502, Dispatched: true}
		}
		uncharged := !result.UsageKnown && !result.UsageReported || result.UsageKnown && result.Usage.InputTokens == 0 && result.Usage.OutputTokens == 0
		quota := quotaFailure(result, callErr)
		audioRefused := audioInputRefused(callErr)
		if audioRefused {
			p.audio.remember(account, request.Model, time.Now(), audioRefusalTTL)
		} else {
			succeeded := callErr == nil && !result.Failed
			if succeeded {
				p.omitted.remember(recordings, request.Omitted, time.Now())
			}
			// Audio is refused before any output, so output proves acceptance even
			// when the answer then fails or is interrupted.
			if request.RequiresAudio && (succeeded || result.OutputObserved) {
				p.audio.forget(account, request.Model)
				if err := request.loadInput(); err == nil {
					p.omitted.forget(recordings, request.Input, time.Now()) // Also its earlier copies.
				}
			}
		}
		safeZero := !output.visible && !result.OutputObserved && uncharged && (quota || audioRefused || imageLimitRefusal(result, callErr) || missingPreviousResponse(result, callErr))
		plan, settleErr := p.settlement(id, options, account, request, price, result, callErr, safeZero, started, attemptAt, queueMS, output.firstEventMS, output.firstTokenMS)
		settled := !plan.RetainUncertain
		if moved != nil && account.ID != owner.AccountID && (callErr != nil || result.Failed) && !quota && !audioRefused && deliveryErr == nil && !errors.Is(ctx.Err(), context.Canceled) {
			p.moveFailed(*owner, account, request.Model)
		}
		if settleErr == nil && callErr == nil && !result.Failed && (hydrated || !hiddenHistory(request, owner, storedHistory)) {
			plan.Observation = observedModel(account, request, result, attemptAt)
		}
		if settleErr == nil && capabilityErr == nil && (quota || settled && callErr == nil && !result.Failed) {
			plan.Outcome = &domain.AccountOutcome{AccountID: account.ID, QuotaRefused: quota, Success: !quota}
			if quota && owner != nil && owner.AccountID == account.ID && !account.StickyOnly {
				plan.Outcome.QuotaMark = &domain.ContinuationQuotaMark{KeyID: key.ID, ResponseID: owner.ResponseID}
			}
		}
		// Everything this attempt publishes is prepared outside the writer, then
		// committed once; a local planning failure is returned after that commit.
		var sameAccountReplay *responseRequest
		var replayWire json.RawMessage
		var plannedErr error
		if settleErr == nil && capabilityErr == nil && settled {
			lostCache := !hydrated && owner != nil && request.Previous != "" && len(owner.ContextEncrypted) > 0 && !owner.FilePinned && safeZero && missingPreviousResponse(result, callErr)
			if lostCache {
				history, historyErr = storedHistory.get()
			}
			if lostCache && historyErr == nil {
				replayRequest := request
				replayRequest.ResponsesLite = request.ResponsesLite || inputUsesResponsesLite(history.Items)
				if plannedErr = request.loadInput(); plannedErr == nil {
					replayRequest.Input = request.Input
					if _, plannedErr = p.catalogAccounts(&replayRequest, []domain.Account{account}, account.ID); plannedErr == nil {
						// Only a complete history is replayed, with the account's own reasoning.
						replay, err := replayBody(replayRequest, history)
						if err == nil && account.Kind == domain.AccountChatGPT {
							replay, err = ownBody(replayRequest, history)
						}
						if err == nil {
							sameAccountReplay, replayWire = &replayRequest, replay
						}
					}
				}
			}
			if plannedErr == nil && sameAccountReplay == nil && !quota && result.ResponseID != "" && (callErr == nil || output.visible) {
				history, historyErr = storedHistory.get()
				if plannedErr = request.loadInput(); plannedErr == nil {
					stored, earlier := request, history
					if hydrated {
						// Store what was sent (R11): a rebuilt body is complete and
						// lacks the former owner's encrypted reasoning.
						var sent struct{ Input []json.RawMessage }
						plannedErr = json.Unmarshal(wire, &sent)
						stored.Input, earlier = sent.Input, responseContext{}
					}
					if plannedErr == nil {
						plan.Continuation, plan.Aliases, plannedErr = p.continuationPlan(options, stored, earlier, historyErr == nil, owner, account, result, target.TurnState != "", callErr == nil && !result.Failed)
					}
				}
			}
		}
		cleanup, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		finalized, finalizeErr := p.store.FinalizeResponse(cleanup, plan)
		cancelCleanup()
		if finalizeErr != nil {
			settleErr = &ProxyError{Code: "usage_settlement_failed", Status: 503, Message: "Could not persist request accounting; do not blindly repeat the request"}
		} else if plan.RetainUncertain && !finalized.Retained {
			settleErr = &ProxyError{Code: "usage_settlement_failed", Status: 503, Message: "Unknown operation usage could not be retained for reconciliation"}
		}
		if p.Diagnostics != nil && (callErr != nil || result.Failed || settleErr != nil) && !errors.Is(callErr, context.Canceled) {
			code := result.ErrorCode
			if callErr != nil {
				code = operationErrorCode(callErr)
			}
			if settleErr != nil {
				code = "usage_settlement_failed"
				var failure *ProxyError
				if errors.As(settleErr, &failure) {
					code = failure.Code
				}
			}
			p.Diagnostics(ctx, ErrorDiagnostic{RequestID: id, AccountID: account.ID, AccountGeneration: account.Generation, KeyID: key.ID, Transport: options.Transport, Model: request.Model, Status: "error", ErrorCode: code, OccurredAt: attemptAt, Request: wire, Response: result.Response, Events: diagnostics.Events, EventsTruncated: diagnostics.Truncated})
		}
		if settleErr != nil {
			return result, settleErr
		}
		if capabilityErr != nil {
			p.retireRequiredSocket(route, account.ID, key.ID)
			return result, capabilityErr
		}
		if finalized.OutcomeErr != nil {
			return result, finalized.OutcomeErr
		}
		if !settled {
			return result, finishOutput(output, callErr)
		}
		if plannedErr != nil {
			return result, plannedErr
		}
		if sameAccountReplay != nil {
			request = *sameAccountReplay
			wire, hydrated = replayWire, true
			_, accountLease, err = p.admittedAccount(ctx, []accountCandidate{{account: account, price: price}}, settings, key.ID, true, true)
			if err != nil {
				return result, err
			}
			continue // Same account only; a lost cache is not a quota refusal.
		}
		if audioRefused && safeZero && !audioReplaced {
			request.RequiresAudio = true // Possibly known only to the provider.
			if err := reroute(finishOutput(output, callErr)); err != nil {
				return result, err
			}
			continue
		}
		if !quota {
			if options.Transport == CapabilityTransportWebSocket && operationErrorCode(callErr) == "continuation_not_found" {
				return result, resendConversation() // Only the connection is gone; the client has the whole chat.
			}
			if finalized.ContinuationErr != nil {
				return result, finalized.ContinuationErr
			}
			if (!useWebSocket || result.OverHTTP) && account.Kind == domain.AccountChatGPT && plan.Continuation != nil &&
				max(options.WebSocketMessageBytes, len(wire)) > webSocketHistoryThreshold {
				p.stateless.remember(*plan.Continuation, p.config.ContinuationBounds.MaxRecords)
			}
			return result, finishOutput(output, callErr)
		}
		if !safeZero {
			return result, finishOutput(output, callErr)
		}
		if keepsStickyConversation(owner, account) {
			return result, finishOutput(output, stickyQuotaError(callErr))
		}
		if history, historyErr = storedHistory.get(); historyErr != nil || request.FilePinned ||
			owner != nil && request.Previous != "" && (owner.FilePinned || len(owner.ContextEncrypted) == 0) {
			if err := finishOutput(output, callErr); callErr == nil && err != nil {
				return result, err
			}
			if request.FilePinned || owner != nil && owner.FilePinned {
				return result, replayUnavailable(errAccountBound)
			}
			return result, resendConversation() // The complete conversation can move.
		}
		hydrated = true
		request.ResponsesLite = request.ResponsesLite || inputUsesResponsesLite(history.Items)
		excluded[account.ID] = true
		// Account scope and candidate state are re-read after each explicit quota
		// refusal. Generic 429/timeouts never enter this branch.
		account, price, accountLease, err = p.selectAccountAdmitted(ctx, key.ID, &request, settings, route, nil, account, excluded, false, true)
		if err != nil && firstRefused != nil && !audioReplaced && noOtherAccount(err) {
			if err := stay(); err != nil {
				return result, err
			}
			continue // The account that refused only the audio can answer the text.
		}
		if err != nil {
			return result, err
		}
		if err := request.loadInput(); err != nil {
			return result, err
		}
		wire, err = rebuilt()
		if err != nil {
			if firstRefused == nil || audioReplaced {
				return result, request.replayRefusal(err)
			}
			accountLease.release() // The selected account cannot take this conversation.
			accountLease = nil
			if err := stay(); err != nil {
				return result, err
			}
		}
	}
}

// imageLimitRefusal is a refusal by the subscription's separate image window.
// It is settled uncharged like a quota refusal but neither marks the account
// nor moves the request: the account's own quota is untouched.
func imageLimitRefusal(result ResponseResult, err error) bool {
	code := result.ErrorCode
	var failure *ProviderFailure
	if errors.As(err, &failure) {
		code = failure.Code
	}
	return code == ImageGenerationLimitCode
}

func missingPreviousResponse(result ResponseResult, err error) bool {
	code := result.ErrorCode
	var failure *ProviderFailure
	if errors.As(err, &failure) {
		code = failure.Code
	}
	return code == "previous_response_not_found" || code == "continuation_not_found"
}

func (p *Proxy) dispatch(ctx context.Context, target ResponseTarget, body json.RawMessage, emit func(ResponseEvent) error) (result ResponseResult, err error) {
	defer func() {
		if recover() != nil {
			result = ResponseResult{}
			err = &ProviderFailure{Code: "upstream_adapter_failure", Status: 502, Dispatched: true}
		}
	}()
	return p.provider.Respond(ctx, target, body, emit)
}

// AdmissionCapacity includes active and queued Responses, independent of idle sockets.
func (p *Proxy) AdmissionCapacity() int { return cap(p.admitted) }

// AdmissionUsage reports this process's currently executing generations and
// those admitted but still waiting for a stream slot; slots held for peer
// processes are excluded.
func (p *Proxy) AdmissionUsage() (active, queued int) {
	p.admissionMu.Lock()
	defer p.admissionMu.Unlock()
	active = max(0, len(p.streams)-p.peerStreams)
	return active, max(0, len(p.admitted)-p.peerAdmitted-active)
}

func (p *Proxy) acquire(ctx context.Context) (func(), error) {
	p.admissionMu.Lock()
	draining := p.draining
	p.admissionMu.Unlock()
	select {
	case <-draining:
		return nil, drainingError()
	default:
	}
	select {
	case p.admitted <- struct{}{}:
	default:
		return nil, &ProxyError{Code: "local_capacity_exceeded", Status: 503, Message: "Request queue is full; retry shortly"}
	}
	timer := time.NewTimer(p.config.QueueTimeout)
	defer timer.Stop()
	select {
	case p.streams <- struct{}{}:
		p.admissionMu.Lock()
		defer p.admissionMu.Unlock()
		select {
		case <-draining:
			p.releaseSlotsLocked(true)
			return nil, drainingError()
		default:
		}
		return func() { p.releaseSlots(true) }, nil
	case <-draining:
		p.releaseSlots(false)
		return nil, drainingError()
	case <-ctx.Done():
		p.releaseSlots(false)
		return nil, ctx.Err()
	case <-timer.C:
		p.releaseSlots(false)
		return nil, &ProxyError{Code: "local_capacity_exceeded", Status: 503, Message: "Timed out waiting for local stream capacity"}
	}
}

func (p *Proxy) releaseSlots(stream bool) {
	p.admissionMu.Lock()
	defer p.admissionMu.Unlock()
	p.releaseSlotsLocked(stream)
}

// releaseSlotsLocked gives back one local admission's admission token and,
// when stream is set, its stream token. While the peers' load wants more peer
// tokens than this process holds, a released token stays in its channel as a
// peer token instead of going to a local waiter, which would otherwise always
// win against the non-blocking top-up in holdPeerSlotsLocked. The receives
// never block: the channel still holds the caller's own token.
func (p *Proxy) releaseSlotsLocked(stream bool) {
	if stream {
		if p.peerStreams < p.peerStreamsWanted {
			p.peerStreams++
		} else {
			<-p.streams
		}
	}
	if p.peerAdmitted < p.peerAdmittedWanted {
		p.peerAdmitted++
	} else {
		<-p.admitted
	}
}

// BeginDrain rejects new turns (including turns on an existing WebSocket) and
// releases queued admissions. Already admitted work retains its grace period.
func (p *Proxy) BeginDrain() {
	p.admissionMu.Lock()
	defer p.admissionMu.Unlock()
	p.stopping = true
	closeSignal(p.draining)
	closeSignal(p.sessions)
}

// BeginRetire moves client sessions to the replacement process while this
// one finishes what it accepted: idle client WebSockets close and active ones
// close after their turn, but queued and new admissions are still served.
// Only BeginDrain rejects work.
func (p *Proxy) BeginRetire() {
	p.admissionMu.Lock()
	defer p.admissionMu.Unlock()
	p.retiring = true
	closeSignal(p.sessions)
}

// SessionsClosing is closed once retirement or a drain began. Long-lived client
// sessions select on it between turns.
func (p *Proxy) SessionsClosing() <-chan struct{} {
	p.admissionMu.Lock()
	defer p.admissionMu.Unlock()
	return p.sessions
}

// TryBeginIdleDrain closes admission only when no local work owns a stream
// lease; slots held for peer processes do not count.
// A concurrent acquire either owns its lease first or observes the closed gate.
func (p *Proxy) TryBeginIdleDrain() bool {
	p.admissionMu.Lock()
	defer p.admissionMu.Unlock()
	if p.stopping {
		return false
	}
	select {
	case <-p.draining:
		return false
	default:
	}
	if len(p.streams) != p.peerStreams {
		return false
	}
	close(p.draining)
	closeSignal(p.sessions)
	return true
}

// ResumeAfterIdleDrain reopens admission only for a cancelled update switch.
// Callers already waiting on the closed channel still retry on a new request.
func (p *Proxy) ResumeAfterIdleDrain() bool {
	p.admissionMu.Lock()
	defer p.admissionMu.Unlock()
	if p.stopping {
		return false
	}
	select {
	case <-p.draining:
		p.draining = make(chan struct{})
		if !p.retiring {
			p.sessions = make(chan struct{})
		}
		return true
	default:
		return false
	}
}

func (p *Proxy) DrainStarted() <-chan struct{} {
	p.admissionMu.Lock()
	defer p.admissionMu.Unlock()
	return p.draining
}

func closeSignal(signal chan struct{}) {
	select {
	case <-signal:
	default:
		close(signal)
	}
}

func drainingError() error {
	return &ProxyError{Code: "server_draining", Status: 503, Message: "Server is shutting down; retry on the replacement server"}
}

// finishOutput releases the buffered terminal of a successful attempt after
// its finalization committed, then returns the attempt's error.
func finishOutput(output *responseOutput, callErr error) error {
	if output.terminal != nil && callErr == nil {
		if err := output.finish(); err != nil {
			return err
		}
	}
	return callErr
}

// settlement plans the attempt's ledger step: settle known or confirmed-absent
// usage, or retain an uncertain reservation for reconciliation.
func (p *Proxy) settlement(id string, options ResponseOptions, account domain.Account, request responseRequest, price pricing.Price, result ResponseResult, callErr error, safeZero bool, started, attemptAt time.Time, queueMS, firstMS, firstTokenMS int64) (domain.ResponseFinalization, error) {
	plan := domain.ResponseFinalization{ReservationID: id, Bounds: p.config.ContinuationBounds}
	if operationUsageUncertain(200, result.UsageKnown, callErr) && !safeZero {
		plan.RetainUncertain = true
		return plan, nil
	}
	usage := result.Usage
	if !result.UsageKnown {
		usage = domain.UsageAmount{}
	}
	tier := result.ServiceTier
	if tier == "" {
		tier = request.Tier
	}
	if result.UsageKnown {
		cost, err := price.Cost(usage, tier)
		if err != nil {
			plan.RetainUncertain = true
			return plan, &ProxyError{Code: "invalid_upstream_usage", Status: 502, Message: "Upstream usage could not be accounted; reservation retained"}
		}
		usage.CostMicrodollars = cost
	}
	status, settlement := "success", "finalized"
	code := result.ErrorCode
	if callErr != nil || result.Failed {
		status, settlement = "error", "failed"
		if failure := new(ProviderFailure); errors.As(callErr, &failure) {
			code = failure.Code
		}
		if code == "" {
			code = "stream_incomplete"
		}
		if errors.Is(callErr, context.Canceled) {
			status, code = "cancelled", "request_cancelled"
		} else if errors.Is(callErr, context.DeadlineExceeded) {
			code = "upstream_timeout"
		}
	}
	event := domain.UsageEvent{RequestID: id, APIKeyID: options.KeyID, AccountID: account.ID, AccountGeneration: account.Generation, Model: request.Model, ServiceTier: tier, RequestKind: "normal", Status: status, ErrorCode: code, RequestedAt: attemptAt, QueueLatencyMS: queueMS, FirstEventMS: firstMS, FirstTokenMS: firstTokenMS, TotalLatencyMS: time.Since(started).Milliseconds(), Usage: usage,
		ConversationID: options.ConversationID, UserAgent: options.UserAgent, UserAgentGroup: options.UserAgentGroup,
		ClientIP: options.ClientIP, Transport: options.Transport, ReasoningEffort: request.ReasoningEffort, PlanType: account.PlanType, Source: "openai"}
	if account.Kind == domain.AccountExternal {
		event.ModelSourceID, event.Source = account.ID, "model_source"
	}
	event.ConnectLatencyMS = result.ConnectLatencyMS
	event.ReasoningTokensKnown = result.ReasoningTokensKnown
	if result.TimingsKnown {
		event.FirstEventMS = result.FirstEventMS
	}
	plan.Settlement = domain.UsageSettlement{Status: settlement, Event: event}
	return plan, nil
}

func quotaFailure(result ResponseResult, err error) bool {
	var failure *ProviderFailure
	if errors.As(err, &failure) && failure.QuotaRefused {
		return true
	}
	if !result.Failed {
		return false
	}
	switch result.ErrorCode {
	case "insufficient_quota", "usage_limit_reached", "usage_limit_exceeded", "quota_exceeded", "billing_hard_limit_reached":
		return true
	default:
		return false
	}
}

func ownerUnavailable() error {
	return &ProxyError{Code: "previous_response_owner_unavailable", Status: 409, Message: "The previous response owner is no longer allowed for this key"}
}

// ownerCannotServe recognizes ownerUnavailable: the account is gone, or its plan
// does not serve the model or tier.
func ownerCannotServe(err error) bool {
	var failure *ProxyError
	return errors.As(err, &failure) && failure.Code == "previous_response_owner_unavailable"
}

// replayUnavailable names what keeps the conversation on its account.
func replayUnavailable(reason error) error {
	return &ProxyError{Code: "quota_failover_requires_context", Status: 409, Message: "Quota was refused but this request cannot safely be replayed on another account: " + reason.Error()}
}

// replayRefusal reports that the conversation could not be rebuilt for another
// account. A client that named previous_response_id can still send all of it.
func (request responseRequest) replayRefusal(reason error) error {
	if request.Previous != "" {
		return resendConversation()
	}
	return replayUnavailable(reason)
}
