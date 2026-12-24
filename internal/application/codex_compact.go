package application

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"codex-lb/internal/domain"
)

// CompactWithOptions settles each attempt before considering a quota-only
// account replacement, while retaining the original request's capacity lease.
func (s *CodexOperations) CompactWithOptions(ctx context.Context, options CodexOperationOptions, body json.RawMessage) (CodexOperationResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	key, err := s.activeKey(ctx, options.KeyID)
	if err != nil {
		return CodexOperationResult{}, err
	}
	settings, err := s.store.LoadSettings(ctx)
	if err != nil {
		return CodexOperationResult{}, err
	}
	prepared, previous, err := prepareCompact(ctx, body, key, settings, options.CodexResponsesTrigger, func(model string, input []json.RawMessage) []json.RawMessage {
		if s.accountAdmissionProxy == nil {
			return input
		}
		return s.accountAdmissionProxy.omitted.noteInline(options.identity().recordings(key.ID, model), input, time.Now())
	})
	if err != nil {
		return CodexOperationResult{}, err
	}
	started := s.now()
	release, err := s.acquire(ctx)
	if err != nil {
		return CodexOperationResult{}, err
	}
	defer release()
	resolved, err := resolveConversation(ctx, s.store, key.ID, previous, options.identity(), s.now())
	if err != nil {
		return CodexOperationResult{}, err
	}
	owner, former := resolved.Owner, resolved.Former
	fileOwner, _, err := s.singleFileOwner(ctx, key.ID, owner, prepared)
	if err != nil {
		return CodexOperationResult{}, err
	}
	fileOwnerID := ""
	if fileOwner != nil {
		fileOwnerID = fileOwner.AccountID
	}
	fileOwnerGeneration := int64(0)
	fileOwnerRevision := int64(0)
	if fileOwner != nil {
		fileOwnerGeneration = fileOwner.AccountGeneration
		fileOwnerRevision = fileOwner.RouteRevision
	}
	if err := resolved.validateFileOwner(fileOwnerID, fileOwnerGeneration, fileOwnerRevision); err != nil {
		return CodexOperationResult{}, err
	}
	recordings := options.identity().recordings(key.ID, modelFromCompact(prepared))
	var omitted []recordingSum
	if s.accountAdmissionProxy != nil {
		prepared = s.accountAdmissionProxy.omitted.applyCompaction(recordings, prepared, time.Now())
	}
	modelEnforced := key.EnforcedModel != nil && (!options.CodexResponsesTrigger || key.ApplyToCodexModel)
	bound := fileOwner != nil || boundCompaction(prepared)
	// Only a quota refusal moves a conversation that requires a capability.
	required := func() (bool, error) {
		if s.accountAdmissionProxy == nil {
			return false, nil
		}
		return s.accountAdmissionProxy.requiresCapability(ctx, key.ID, options.identity(), previous)
	}
	if former != nil {
		stays, err := required()
		if err != nil {
			return CodexOperationResult{}, err
		}
		if stays || bound && (fileOwner == nil || fileOwner.AccountID == former.AccountID) {
			return CodexOperationResult{}, ownerUnavailable()
		}
	}
	account, selected, lease, affinity, err := s.compactAccount(ctx, options, key, owner, fileOwner, former, nil, prepared, modelEnforced, settings)
	if owner != nil && ownerCannotServe(err) && !bound {
		if stays, requiredErr := required(); requiredErr != nil || stays {
			return CodexOperationResult{}, cmp.Or(requiredErr, err)
		}
		if previous != "" && !owner.FilePinned {
			return CodexOperationResult{}, resendConversation()
		}
		if previous == "" {
			owner, former = nil, owner // The account lost the model or never had it.
			account, selected, lease, affinity, err = s.compactAccount(ctx, options, key, nil, nil, former, nil, prepared, modelEnforced, settings)
			if err == nil && heldBy(*former, account) { // For new work an incomplete catalog rules nobody out.
				lease.release()
				account, selected, lease, affinity, err = s.compactAccount(ctx, options, key, nil, nil, former, map[string]bool{account.ID: true}, prepared, modelEnforced, settings)
			}
		}
	}
	if err != nil {
		return CodexOperationResult{}, err
	}
	prepared = selected
	defer func() { lease.release() }()
	if account.Kind != domain.AccountChatGPT {
		return CodexOperationResult{}, compactionUnsupported()
	}
	if former != nil {
		request := responseRequest{DeferredInput: true}
		_ = json.Unmarshal(prepared, &request.Object)
		if prepared, err = newBody(request); err != nil {
			return CodexOperationResult{}, err
		}
	}
	if s.accountAdmissionProxy != nil {
		if owner, err = s.accountAdmissionProxy.currentOwner(ctx, owner, account, modelFromCompact(prepared)); err != nil {
			return CodexOperationResult{}, err
		}
	}
	excluded := map[string]bool{}
	replayed := false
	var replay json.RawMessage
	var reservationID string
	// firstRefused is the attempt that first met an audio refusal. Its account
	// compacts with notes when no account takes the audio
	// (specs/audio-capable-routing.md R6, R9).
	type audioAttempt struct {
		account  domain.Account
		prepared json.RawMessage
		replayed bool
		result   CodexOperationResult
		refusal  error
	}
	var firstRefused *audioAttempt
	var audioRefusers []string
	audioReplaced := false // At most once: a second refusal must not loop.
	// stay returns the first refusing account to its own request, with notes
	// instead of the audio, and reports whether there was audio to replace.
	stay := func() bool {
		account, prepared, replayed, audioReplaced = firstRefused.account, firstRefused.prepared, firstRefused.replayed, true
		complete := prepared
		if previous != "" && owner != nil && !replayed {
			if whole, err := s.ownConversation(prepared, owner); err == nil {
				complete = whole // The audio may be in the stored history only.
			}
		}
		noted, ok := replaceAudio(complete)
		if !ok {
			return false
		}
		prepared, omitted = noted.Wire, slices.Concat(omitted, noted.Omitted)
		if noted, ok := replaceAudio(replay); ok {
			replay = noted.Wire // Proven complete already; a later quota refusal can move it.
		}
		for _, id := range audioRefusers {
			delete(excluded, id) // These accounts can answer the text.
		}
		return true
	}
	// carriesAudio also finds audio that only the owner's stored history holds.
	carriesAudio := func() bool {
		if jsonContainsType(prepared, "input_audio") {
			return true
		}
		if previous == "" || owner == nil || replayed || audioReplaced {
			return false
		}
		whole, err := s.ownConversation(prepared, owner)
		return err == nil && jsonContainsType(whole, "input_audio")
	}
	for {
		if err := ctx.Err(); err != nil {
			return CodexOperationResult{}, err
		}
		alreadyRefused := !replayed && owner != nil && owner.QuotaRefused
		audioRefused := false
		var result CodexOperationResult
		var callErr error
		if !alreadyRefused && s.accountAdmissionProxy != nil && s.accountAdmissionProxy.audio.refused(account, modelFromCompact(prepared), time.Now()) && carriesAudio() {
			lease.release() // Its answer is known (R10).
			lease, audioRefused, callErr = nil, true, AudioRefusal()
		} else if !alreadyRefused {
			target := CodexOperationTarget{Account: account, KeyID: key.ID,
				admissionLease: lease,
				ConfirmedOwner: !replayed && (fileOwner != nil || owner != nil && account.ID == owner.AccountID)}
			if !replayed {
				target.affinity = affinity
				target.SessionID = options.upstreamSessionID(account.ID)
				if fileOwner != nil || owner != nil && account.ID == owner.AccountID {
					target.TurnState = resolved.UpstreamTurnState
				}
			}
			result, callErr = s.billedAdmitted(ctx, options, key, account, modelFromCompact(prepared), "compaction", target, func(attemptReservationID string, target CodexOperationTarget) (CodexOperationResult, error) {
				reservationID = attemptReservationID
				result, err := s.provider.Compact(ctx, target, prepared)
				if options.CodexResponsesTrigger && err == nil && !result.Failed && result.Status >= 200 && result.Status < 300 {
					var item json.RawMessage
					result.Body, item = NormalizeCodexCompactOutput(result.Body)
					if item == nil {
						return result, &ProviderFailure{Code: "invalid_upstream_response", Status: 502, Dispatched: true}
					}
					result.Body = compactResponseID(result.Body)
				}
				return result, err
			}, nil, prepared, fileOwner != nil || previous != "" && owner != nil && owner.FilePinned, started)
			lease = nil // billedAdmitted released this attempt before any replay.
			audioRefused = audioInputRefused(callErr)
			if audioRefused && audioReplaced || !audioRefused && !compactQuotaRefusal(result, callErr) {
				if callErr == nil && !result.Failed && s.accountAdmissionProxy != nil {
					if jsonContainsType(prepared, "input_audio") {
						s.accountAdmissionProxy.audio.forget(account, modelFromCompact(prepared))
					}
					s.accountAdmissionProxy.omitted.remember(recordings, omitted, time.Now())
				}
				return result, callErr
			}
			if audioRefused && s.accountAdmissionProxy != nil {
				s.accountAdmissionProxy.audio.remember(account, modelFromCompact(prepared), time.Now(), audioRefusalTTL)
			}
			if !replayed && keepsStickyConversation(owner, account) && !audioRefused {
				return result, stickyQuotaError(callErr)
			}
			if owner != nil && !replayed && !audioRefused {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				err := s.store.MarkContinuationQuotaRefused(cleanup, key.ID, owner.ResponseID, owner.AccountID, reservationID)
				cancel()
				if err != nil {
					return CodexOperationResult{}, err
				}
			}
			if result.OutputObserved || result.UsageReported && !result.UsageKnown || result.UsageKnown && (result.Usage.InputTokens != 0 || result.Usage.OutputTokens != 0) {
				return result, callErr // Quota proof does not authorize a second billed compact.
			}
		}
		if audioRefused {
			if firstRefused == nil {
				firstRefused = &audioAttempt{account: account, prepared: prepared, replayed: replayed, result: result, refusal: callErr}
			}
			audioRefusers = append(audioRefusers, account.ID)
		}
		next, nextLease, request, err := s.moveCompaction(ctx, key, options, settings, account, previous, owner, former, fileOwner, prepared, body, &replay, excluded, audioRefused)
		if err != nil {
			if firstRefused == nil || audioReplaced || !noOtherAccount(err) {
				return CodexOperationResult{}, err // An accepting account may only be busy.
			}
			if stay() {
				continue
			}
			return firstRefused.result, firstRefused.refusal
		}
		lease.release()
		account, lease = next, nextLease
		prepared, _ = json.Marshal(request.Object)
		replayed = true
	}
}

// boundCompaction reports a prepared compaction that works with state of an
// account.
func boundCompaction(prepared json.RawMessage) bool {
	var request struct {
		Conversation json.RawMessage
		Input        []json.RawMessage
	}
	_ = json.Unmarshal(prepared, &request)
	return providerConversationBound(request.Conversation) || accountBoundItems(request.Input)
}

// moveCompaction selects another account for a refused compaction and the
// request it receives; replay keeps the rebuilt body between attempts.
func (s *CodexOperations) moveCompaction(ctx context.Context, key domain.APIKey, options CodexOperationOptions, settings domain.RuntimeSettings, account domain.Account,
	previous string, owner, former *domain.Continuation, fileOwner *CodexResourceOwner, prepared, body json.RawMessage, replay *json.RawMessage, excluded map[string]bool, audioRefused bool) (domain.Account, *accountLease, responseRequest, error) {
	fail := func(err error) (domain.Account, *accountLease, responseRequest, error) {
		return domain.Account{}, nil, responseRequest{}, err
	}
	if fileOwner != nil || previous != "" && owner != nil && owner.FilePinned || audioRefused && keepsStickyConversation(owner, account) {
		return fail(replayUnavailable(errAccountBound))
	}
	if owner != nil {
		if _, err := s.strictOwnerAccount(ctx, key.ID, owner.AccountID, owner.AccountGeneration, owner.RouteRevision); err != nil {
			return fail(err)
		}
	}
	if *replay == nil && (audioRefused && owner == nil || former != nil) {
		*replay = prepared // Never bound to the refusing account: resent unchanged.
	}
	if *replay == nil {
		rebuilt, err := s.compactReplay(ctx, prepared, body, owner)
		if err != nil && previous != "" && !errors.Is(err, errAccountBound) {
			return fail(resendConversation()) // The complete conversation can move.
		}
		if err != nil {
			return fail(replayUnavailable(err))
		}
		*replay = rebuilt
	}
	excluded[account.ID] = true
	request, err := parseResponse(*replay, key, settings, options.CodexResponsesTrigger)
	if err != nil {
		return fail(err)
	}
	if request.FilePinned {
		return fail(replayUnavailable(errAccountBound)) // Provider-bound state stays on its account.
	}
	request.CompactionTrigger = true // Compact is subscription-only.
	request.SkipAudioRefusers = audioRefused
	if s.selectCompact == nil {
		return fail(&ProxyError{Code: "compact_routing_unavailable", Status: 503, Message: "Compact account selection is not configured"})
	}
	next, lease, err := s.selectCompact(ctx, key.ID, &request, settings, account, excluded)
	if err != nil {
		return fail(err)
	}
	return next, lease, request, nil
}

func compactQuotaRefusal(result CodexOperationResult, err error) bool {
	if quotaFailure(ResponseResult{Failed: result.Failed, ErrorCode: result.ErrorCode}, nil) {
		return true
	}
	if err != nil {
		var failure *ProviderFailure
		return errors.As(err, &failure) && failure.QuotaRefused
	}
	return false
}
