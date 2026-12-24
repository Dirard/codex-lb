package application

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

// ModelChecks reads which model the accounts get for a model name; an empty
// name reads every model.
type ModelChecks interface {
	ModelChecks(context.Context, string) (domain.ModelChecks, error)
}

// observedModel is what a successful answer tells about its account's model
// (specs/substituted-model-routing.md R1), nil when it tells nothing. ChatGPT
// serves audio by the real model even where text gets a substitute.
func observedModel(account domain.Account, request responseRequest, result ResponseResult, sentAt time.Time) *domain.ModelObservation {
	if account.Kind != domain.AccountChatGPT || result.TopP == nil || result.Usage.OutputTokens == 0 || request.RequiresAudio || jsonSet(request.Object["top_p"]) {
		return nil
	}
	return &domain.ModelObservation{AccountID: account.ID, Generation: account.Generation, Model: canonicalModel(request.Model), TopP: *result.TopP, SentAt: sentAt.UTC()}
}

func jsonSet(raw json.RawMessage) bool { return len(raw) != 0 && string(raw) != "null" }

// steeredChecks reads the checks of a model whose substitutes are avoided, or
// none for other models and with the option off.
func (p *Proxy) steeredChecks(ctx context.Context, settings domain.RuntimeSettings, model string) (domain.ModelChecks, error) {
	if model = canonicalModel(model); !settings.AvoidSubstitutedModels || !domain.SteersSubstitutedModel(model) {
		return nil, nil
	}
	return p.store.ModelChecks(ctx, model)
}

// identify marks each candidate with the model its account gets.
func (p *Proxy) identify(ctx context.Context, choices []accountCandidate, settings domain.RuntimeSettings, model string) error {
	checks, err := p.steeredChecks(ctx, settings, model)
	if err != nil || len(checks) == 0 {
		return err
	}
	now := time.Now()
	for i, choice := range choices {
		choices[i].identity = checks.Identity(choice.account.ID, choice.account.Generation, canonicalModel(model), now)
	}
	return nil
}

// withoutSubstitutes is the step "drop the substituted ones" (R4): a
// preference among accounts with free capacity, never a refusal.
func withoutSubstitutes(available []accountCandidate) []accountCandidate {
	substituted := func(choice accountCandidate) bool { return choice.identity == domain.ModelSubstituted }
	if !slices.ContainsFunc(available, substituted) {
		return available
	}
	if better := slices.DeleteFunc(slices.Clone(available), substituted); len(better) != 0 {
		return better
	}
	return available
}

// hiddenHistory reports whether earlier turns are known only to the provider:
// they may have audio (R1).
func hiddenHistory(request responseRequest, owner *domain.Continuation, stored *lazyHistory) bool {
	if request.Previous == "" {
		return providerConversationBound(request.Object["conversation"])
	}
	if owner == nil || len(owner.ContextEncrypted) == 0 {
		return true
	}
	_, err := stored.get()
	return err != nil
}

const (
	// failedMoveTTL is how long a chat stays with its owner after a move that
	// failed, and how long no other chat is moved to the account that failed it.
	failedMoveTTL = 5 * time.Minute
	// leftAccountTTL is how long no chat is moved to an account that a chat
	// left: a value that changes back and forth must not move chats each time.
	leftAccountTTL = modelRecheckAge
)

// movedChat stands for a chat in the memory of failed moves.
func movedChat(owner domain.Continuation) domain.Account {
	return domain.Account{ID: "chat " + owner.KeyID + " " + owner.ResponseID}
}

// moveFailed leaves the client's retry to the owner of the chat.
func (p *Proxy) moveFailed(owner domain.Continuation, account domain.Account, model string) {
	now := time.Now()
	p.failedMoves.remember(account, model, now, failedMoveTTL)
	p.failedMoves.remember(movedChat(owner), model, now, failedMoveTTL)
}

// departure is a chat that leaves an account with a substituted model: its
// request, prepared for the chosen account, and that account.
type departure struct {
	request responseRequest
	account domain.Account
	price   pricing.Price
	lease   *accountLease
}

// leaveSubstitute realizes use case 3: it finds an account with the genuine
// model for a chat whose owner gets a substitute. nil leaves the chat with its
// owner, whatever the reason; the ordinary path reports what is wrong there.
func (p *Proxy) leaveSubstitute(ctx context.Context, keyID string, request responseRequest, settings domain.RuntimeSettings, route CapabilityRoute, owner domain.Continuation, account domain.Account, stored *lazyHistory) *departure {
	if owner.QuotaRefused || account.StickyOnly || account.Kind != domain.AccountChatGPT || route.RequireSecurityWorkAuthorized ||
		request.CompactionTrigger || request.FilePinned || request.Previous != "" && (owner.FilePinned || len(owner.ContextEncrypted) == 0) {
		return nil
	}
	now := time.Now()
	checks, err := p.steeredChecks(ctx, settings, request.Model)
	if err != nil || checks.Identity(account.ID, account.Generation, canonicalModel(request.Model), now) != domain.ModelSubstituted ||
		p.failedMoves.refused(movedChat(owner), request.Model, now) {
		return nil
	}
	history, err := stored.get()
	if err != nil || request.loadInput() != nil {
		return nil
	}
	request.Object = maps.Clone(request.Object) // Selection may change the service tier.
	request.ResponsesLite = request.ResponsesLite || inputUsesResponsesLite(history.Items)
	choices, err := p.accountCandidates(ctx, keyID, &request, settings, route, nil, account, nil)
	// The owner must be a candidate itself: a turn that the other account
	// refuses can then return to it.
	if err != nil || !slices.ContainsFunc(choices, func(choice accountCandidate) bool { return choice.account.ID == account.ID }) {
		return nil
	}
	choices = slices.DeleteFunc(choices, func(choice accountCandidate) bool {
		return choice.identity != domain.ModelGenuine || choice.account.StickyOnly ||
			!withinReallocationThresholds(choice, settings) || p.failedMoves.refused(choice.account, request.Model, now) || p.leftAccounts.refused(choice.account, request.Model, now)
	})
	if len(choices) == 0 {
		return nil
	}
	if _, err := replayBody(request, history); err != nil {
		return nil
	}
	atOnce, cancel := context.WithCancel(ctx) // Admission tries once before it waits.
	cancel()
	chosen, lease, err := p.admittedAccount(atOnce, choices, settings, keyID, false, true)
	if err != nil {
		return nil
	}
	p.leftAccounts.remember(account, request.Model, now, leftAccountTTL)
	request.Holder = account.ID
	return &departure{request: request, account: chosen.account, price: chosen.price, lease: lease}
}
