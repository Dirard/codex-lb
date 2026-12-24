package application

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

func sessionLookupID(session string) string {
	return fmt.Sprintf("session:%x", sha256.Sum256([]byte(session)))
}

var errInvalidStoredContinuation = errors.New("invalid stored continuation")

// resolveOwner resolves hard conversation owners. The owner's stored history is
// returned unloaded: decryption and parsing are deferred until a replay or the
// next continuation needs them.
func (p *Proxy) resolveOwner(ctx context.Context, options ResponseOptions, request responseRequest) (resolvedConversation, *lazyHistory, error) {
	resolved, err := resolveConversation(ctx, p.store, options.KeyID, request.Previous, options.identity(), time.Now())
	if err != nil {
		return resolved, nil, err
	}
	owner := resolved.Owner
	// Without previous_response_id the request is the complete conversation,
	// even when a thread alias names its owner; adding the stored history would
	// double it (specs/audio-capable-routing.md R8).
	if request.Previous == "" || owner == nil || len(owner.ContextEncrypted) == 0 {
		return resolved, nil, nil
	}
	encrypted := owner.ContextEncrypted
	return resolved, &lazyHistory{load: func() (responseContext, error) {
		var history responseContext
		plain, err := p.cipher.Decrypt(encrypted)
		if err != nil {
			return history, err
		}
		if len(plain) > maxReplayBytes || json.Unmarshal(plain, &history) != nil {
			return responseContext{}, errInvalidStoredContinuation
		}
		return history, nil
	}}, nil
}

func (p *Proxy) resolveFileOwner(ctx context.Context, keyID string, input json.RawMessage) (CodexResourceOwner, error) {
	ids := collectFileIDs(input)
	if len(ids) > 32 {
		return CodexResourceOwner{}, &ProxyError{Code: "invalid_request", Status: 400, Message: "Too many input files"}
	}
	var fileOwner CodexResourceOwner
	for _, id := range ids {
		if len(id) > 512 {
			return CodexResourceOwner{}, &ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid input file ID"}
		}
		owner, err := p.store.GetCodexResourceOwner(ctx, CodexResourceFile, id, keyID, time.Now())
		if errors.Is(err, domain.ErrNotFound) {
			return CodexResourceOwner{}, &ProxyError{Code: "file_owner_not_found", Status: 409, Message: "Input file owner is unavailable"}
		}
		if err != nil {
			return CodexResourceOwner{}, err
		}
		if fileOwner.AccountID != "" && (fileOwner.AccountID != owner.AccountID || fileOwner.AccountGeneration != owner.AccountGeneration || fileOwner.RouteRevision != owner.RouteRevision) {
			return CodexResourceOwner{}, &ProxyError{Code: "file_owners_conflict", Status: 409, Message: "Input files belong to different accounts"}
		}
		fileOwner = owner
	}
	return fileOwner, nil
}

// switchesQuota reports a chat that turns to a separately metered model, whose
// quota says nothing about the account that served the chat so far.
func switchesQuota(from, to string) bool {
	_, metered := domain.AdditionalQuotaForModel(to)
	return metered && canonicalModel(from) != canonicalModel(to)
}

func (p *Proxy) accountCandidates(ctx context.Context, keyID string, request *responseRequest, settings domain.RuntimeSettings, route CapabilityRoute, owner *domain.Continuation, previous domain.Account, excluded map[string]bool) ([]accountCandidate, error) {
	model := request.Model
	if owner != nil && !owner.QuotaRefused {
		scoped, err := p.store.ScopedAccountForOwner(ctx, keyID, owner.AccountID, time.Now())
		if err != nil && !errors.Is(err, domain.ErrNoAccounts) {
			return nil, err
		}
		if err != nil || scoped.Provider != owner.ProviderID || !heldBy(*owner, scoped) {
			p.retireRequiredSocket(route, owner.AccountID, keyID)
			return nil, ownerUnavailable()
		}
		if switchesQuota(owner.Model, model) && !scoped.StickyOnly {
			if blocked, err := p.quotaBlocked(ctx, scoped, model); err != nil || blocked {
				return nil, cmp.Or(err, ownerUnavailable())
			}
		}
		if request.CompactionTrigger && scoped.Kind != domain.AccountChatGPT {
			return nil, compactionUnsupported()
		}
		if scoped.Kind == domain.AccountChatGPT && canonicalModel(owner.Model) != canonicalModel(model) && p.onlyAnotherProviderServes(ctx, keyID, scoped, model) {
			return nil, chatOfAnotherProvider()
		}
		if _, err := FilterCapabilityAccounts(route, []domain.Account{scoped}, owner.AccountID); err != nil {
			p.retireRequiredSocket(route, owner.AccountID, keyID)
			return nil, err
		}
		if _, _, err := p.catalogAccountsWithOmissions(request, []domain.Account{scoped}, scoped.ID); err != nil {
			p.retireRequiredSocket(route, owner.AccountID, keyID)
			return nil, err
		}
		price, err := p.ResolvePrice(ctx, scoped, model)
		if errors.Is(err, ErrModelNotServed) && p.onlyAnotherProviderServes(ctx, keyID, scoped, model) {
			return nil, chatOfAnotherProvider()
		}
		if err != nil {
			return nil, err
		}
		return []accountCandidate{{account: scoped, price: price}}, nil
	}
	if request.CompactionTrigger && owner == nil && previous.ID == "" && p.onlySourcesServe(ctx, keyID, model) {
		return nil, compactionUnsupported()
	}
	accounts, err := p.store.QuotaCandidateAccounts(ctx, keyID)
	if err != nil {
		return nil, err
	}
	candidates := make([]domain.Account, 0, len(accounts))
	for _, account := range accounts {
		if (request.CompactionTrigger || request.ImageGeneration) && account.Kind != domain.AccountChatGPT {
			continue
		}
		if excluded[account.ID] || owner != nil && owner.AccountID == account.ID {
			continue
		}
		if previous.ID != "" && (previous.Provider != account.Provider || previous.Kind != account.Kind) {
			continue
		}
		if previous.Kind == domain.AccountExternal && previous.BaseURL != account.BaseURL {
			continue // A compatible protocol does not make unrelated endpoints one provider.
		}
		if settings.RoutingStrategy == "single_account" && account.ID != settings.SingleAccountID {
			continue
		}
		candidates = append(candidates, account)
	}
	accounts, err = FilterCapabilityAccounts(route, candidates, "")
	if err != nil {
		return nil, err
	}
	var quotaOmissions map[string]bool
	if !request.ImageGeneration {
		accounts, quotaOmissions, err = p.catalogAccountsWithOmissions(request, accounts, "")
		if err != nil {
			return nil, err
		}
	}
	choices := make([]accountCandidate, 0, len(accounts))
	now := time.Now()
	quotaDefinition, quotaMapped := domain.AdditionalQuotaForModel(model)
	blockedByData, blockedByAdditionalQuota := false, false
	unpriced, notServed := 0, 0
	ids := make([]string, 0, len(accounts))
	for _, account := range accounts {
		ids = append(ids, account.ID)
	}
	snapshot, err := p.store.AccountSelectionSnapshot(ctx, ids)
	if err != nil {
		return nil, err
	}
	// A subscription price depends only on the model; external sources keep
	// their own per-account price.
	var subscriptionPrice *pricing.Price
	var subscriptionPriceErr error
	resolvePrice := func(account domain.Account) (pricing.Price, error) {
		if account.Kind != domain.AccountChatGPT {
			return p.ResolvePrice(ctx, account, model)
		}
		if subscriptionPrice == nil && subscriptionPriceErr == nil {
			price, err := p.ResolvePrice(ctx, account, model)
			subscriptionPrice, subscriptionPriceErr = &price, err
		}
		return *subscriptionPrice, subscriptionPriceErr
	}
	for _, account := range accounts {
		state := snapshot[account.ID]
		price, err := resolvePrice(account)
		if errors.Is(err, pricing.ErrUnpriced) {
			unpriced++
			continue
		}
		if errors.Is(err, ErrModelNotServed) {
			// A model source that does not list the model is no candidate;
			// it says nothing about prices.
			notServed++
			continue
		}
		if err != nil {
			return nil, err
		}
		entry := accountCandidate{account: account, price: price, holder: account.ID == request.Holder}
		if quotaMapped && account.Kind == domain.AccountChatGPT {
			policy := settings.AdditionalQuotaRoutingPolicies[quotaDefinition.QuotaKey]
			if policy == "" {
				policy = quotaDefinition.RoutingPolicy
			}
			if policy != "inherit" {
				entry.account.RoutingPolicy = policy
			}
			applies, eligibility, primary, secondary := additionalQuotaEligibility(account, quotaDefinition, state.Additional, quotaOmissions[account.ID], now)
			if eligibility == "data_unavailable" {
				blockedByData = true
				continue
			}
			if eligibility == "quota_exhausted" {
				blockedByAdditionalQuota = true
				continue
			}
			if applies {
				if account.Status == domain.AccountQuotaExceeded {
					if !additionalQuotaBlockRecovered(state.RefusalAt, primary, secondary, now) {
						continue
					}
				} else if account.Status != domain.AccountActive {
					continue
				}
				if primary != nil {
					entry.primary, entry.primaryReset = quotaSelectionValue(primary.UsedPercent, primary.ResetAt, now)
				}
				if secondary != nil {
					entry.secondary, entry.secondaryReset = quotaSelectionValue(secondary.UsedPercent, secondary.ResetAt, now)
					entry.secondaryKnown = true
				}
				choices = append(choices, entry)
				continue
			}
		}
		quotas := state.Quotas
		var refusalAt *time.Time
		if account.Status == domain.AccountQuotaExceeded {
			refusalAt = state.RefusalAt
		}
		if EffectiveAccountQuotaStatus(account, quotas, state.Credits, refusalAt, now) != domain.AccountActive {
			continue
		}
		primary, long := selectionQuotaWindows(account, quotas)
		if primary != nil {
			entry.primary, entry.primaryReset = quotaSelectionValue(primary.UsedPercent, primary.ResetAt, now)
		}
		if long != nil {
			entry.secondary, entry.secondaryReset = quotaSelectionValue(long.UsedPercent, long.ResetAt, now)
			entry.secondaryKnown = true
		}
		choices = append(choices, entry)
	}
	if len(choices) == 0 {
		// A chat may change its account, not its provider.
		if previous.ID != "" && p.onlyAnotherProviderServes(ctx, keyID, previous, model) {
			return nil, chatOfAnotherProvider()
		}
		if blockedByData {
			return nil, &ProxyError{Code: "additional_quota_data_unavailable", Status: 429, Message: "No fresh additional quota data available for the requested model"}
		}
		if blockedByAdditionalQuota {
			return nil, &ProxyError{Code: "quota_exhausted", Status: 429, Message: "Additional quota exhausted for the requested model"}
		}
		if unpriced > 0 && unpriced+notServed == len(accounts) {
			return nil, pricing.ErrUnpriced
		}
		if notServed > 0 && notServed == len(accounts) {
			return nil, modelNotAvailable()
		}
		return nil, domain.ErrNoAccounts
	}
	if request.RequiresAudio {
		choices = p.audio.accepting(choices, model, now, request.SkipAudioRefusers)
		if len(choices) == 0 {
			return nil, domain.ErrNoAccounts
		}
	}
	return choices, p.identify(ctx, choices, settings, model)
}

func (p *Proxy) selectAccountAdmitted(ctx context.Context, keyID string, request *responseRequest, settings domain.RuntimeSettings, route CapabilityRoute, owner *domain.Continuation, previous domain.Account, excluded map[string]bool, confirmedOwner, streamWork bool, preferredAccountID ...string) (domain.Account, pricing.Price, *accountLease, error) {
	choices, err := p.accountCandidates(ctx, keyID, request, settings, route, owner, previous, excluded)
	if err != nil {
		return domain.Account{}, pricing.Price{}, nil, err
	}
	selected, lease, err := p.admittedAccount(ctx, choices, settings, keyID, confirmedOwner, streamWork, preferredAccountID...)
	return selected.account, selected.price, lease, err
}

func (p *Proxy) retireRequiredSocket(route CapabilityRoute, accountID, keyID string) {
	if !route.RequireSecurityWorkAuthorized {
		return
	}
	if retire, ok := p.provider.(interface{ RetireRequiredCapability(string, string) }); ok {
		retire.RetireRequiredCapability(accountID, keyID)
	}
}

func (p *Proxy) catalogAccounts(request *responseRequest, candidates []domain.Account, ownerID string) ([]domain.Account, error) {
	accounts, _, err := filterCatalogAccounts(p.Catalog, request, candidates, ownerID, false)
	return accounts, err
}

func (p *Proxy) catalogAccountsWithOmissions(request *responseRequest, candidates []domain.Account, ownerID string) ([]domain.Account, map[string]bool, error) {
	return filterCatalogAccounts(p.Catalog, request, candidates, ownerID, true)
}

// continuationPlan builds the response owner and, for a successful turn, its
// conversation aliases. Marshal and encryption run before the write job.
func (p *Proxy) continuationPlan(options ResponseOptions, request responseRequest, history responseContext, historyComplete bool, previous *domain.Continuation, account domain.Account, result ResponseResult, forwardTurn, successful bool) (*domain.Continuation, []domain.Continuation, error) {
	var response struct {
		Output []json.RawMessage `json:"output"`
	}
	valid := json.Unmarshal(result.Response, &response) == nil && response.Output != nil
	// A same-owner follow-up can still work in the provider's live session after
	// local history was evicted. Its new tail must not become a supposedly full
	// conversation for a later cross-account replay.
	// An unreadable stored history makes the new tail just as incomplete, and so
	// does a provider-side conversation, whose earlier turns only the provider has.
	valid = valid && historyComplete && !providerConversationBound(request.Object["conversation"]) && (request.Previous == "" || previous != nil && len(previous.ContextEncrypted) != 0)
	items := append(slices.Clone(history.Items), request.Input...)
	items = append(items, response.Output...)
	now := time.Now().UTC()
	// The history is the previous owner's stored items and the input was checked
	// at parse time; only the new output needs a scan. A complete request carries
	// its whole history, so an earlier response binds it only through its input.
	filePinned := request.FilePinned || request.Previous != "" && previous != nil && previous.FilePinned || accountBoundItems(response.Output)
	owner := domain.Continuation{ResponseID: result.ResponseID, KeyID: options.KeyID, AccountID: account.ID, AccountGeneration: account.Generation, RouteRevision: account.RouteRevision, ProviderID: account.Provider, Model: request.Model, CreatedAt: now, ExpiresAt: now.Add(p.config.ContinuationTTL), FilePinned: filePinned}
	if valid {
		plain, err := json.Marshal(responseContext{Items: items})
		if err != nil {
			return nil, nil, err
		}
		if len(plain) <= maxReplayBytes {
			owner.ContextEncrypted, err = p.cipher.Encrypt(plain)
			if err != nil {
				return nil, nil, err
			}
		}
	}
	if !successful {
		return &owner, nil, nil // Retain partial response ownership without establishing new aliases.
	}
	return &owner, conversationAliases(owner, options.identity(), forwardTurn), nil
}

// onlySourcesServe reports whether a permitted model source serves the model
// and no subscription does.
func (p *Proxy) onlySourcesServe(ctx context.Context, keyID, model string) bool {
	if _, err := p.ResolvePrice(ctx, domain.Account{Kind: domain.AccountChatGPT}, model); !errors.Is(err, pricing.ErrUnpriced) {
		return false
	}
	accounts, err := p.store.QuotaCandidateAccounts(ctx, keyID)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(accounts, func(account domain.Account) bool {
		if account.Kind != domain.AccountExternal {
			return false
		}
		_, err := p.ResolvePrice(ctx, account, model)
		return !errors.Is(err, ErrModelNotServed)
	})
}

// onlyAnotherProviderServes reports whether the provider of a chat's account
// lacks the model while a permitted account of another provider serves it.
func (p *Proxy) onlyAnotherProviderServes(ctx context.Context, keyID string, account domain.Account, model string) bool {
	if account.Kind == domain.AccountChatGPT {
		return p.onlySourcesServe(ctx, keyID, model)
	}
	if _, err := p.ResolvePrice(ctx, account, model); !errors.Is(err, ErrModelNotServed) {
		return false
	}
	accounts, err := p.store.QuotaCandidateAccounts(ctx, keyID)
	return err == nil && slices.ContainsFunc(accounts, func(other domain.Account) bool {
		_, err := p.ResolvePrice(ctx, other, model)
		return err == nil
	})
}

// chatOfAnotherProvider refuses a model that the owner of the chat lacks: a
// chat never changes its provider, and without this reason the operator looks
// for a missing price or permission.
func chatOfAnotherProvider() error {
	return &ProxyError{Code: "model_not_available", Status: 400, Message: "This chat belongs to another provider, which does not serve the requested model; start a new chat to use it"}
}

// compactionUnsupported refuses to compact a chat of a model source.
func compactionUnsupported() error {
	return &ProxyError{Code: "compaction_unsupported", Status: 400, Message: "The provider of this model cannot compact the chat; set capabilities = { remote_compaction = \"unsupported\" } for this provider in Codex, so that Codex compacts it itself"}
}

// modelNotAvailable refuses a model that no permitted account serves.
func modelNotAvailable() error {
	return &ProxyError{Code: "model_not_available", Status: 404, Message: "No permitted account supports the requested model"}
}
