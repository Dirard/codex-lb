package application

import (
	"context"
	"errors"
	"net/http"
	"time"

	"codex-lb/internal/domain"
)

// UsageLimitCode is the code a client receives when the sticky-only owner of
// its conversation ran out of quota: the account limit, not a billing error.
const UsageLimitCode = "usage_limit_reached"

// currentOwner drops a quota mark that no longer counts, so that the
// conversation is dispatched to its owner again. A sticky-only account keeps
// its conversations whatever an earlier refusal said, and any other account
// takes them back once it is not blocked for the model any more
// (specs/chat-account-continuity.md R11). Other owners are returned unchanged.
func (p *Proxy) currentOwner(ctx context.Context, owner *domain.Continuation, account domain.Account, model string) (*domain.Continuation, error) {
	if owner == nil || !owner.QuotaRefused || account.ID != owner.AccountID {
		return owner, nil
	}
	if !account.StickyOnly {
		if blocked, err := p.quotaBlocked(ctx, account, model); err != nil || blocked {
			return owner, err
		}
	}
	kept := *owner
	kept.QuotaRefused = false
	return &kept, nil
}

// quotaBlocked judges one account by the evidence that selection uses.
func (p *Proxy) quotaBlocked(ctx context.Context, account domain.Account, model string) (bool, error) {
	snapshot, err := p.store.AccountSelectionSnapshot(ctx, []string{account.ID})
	if err != nil {
		return false, err
	}
	state, now := snapshot[account.ID], time.Now()
	if definition, metered := domain.AdditionalQuotaForModel(model); metered && account.Kind == domain.AccountChatGPT {
		applies, eligibility, primary, secondary := additionalQuotaEligibility(account, definition, state.Additional, false, now)
		if applies {
			return eligibility != "eligible" || account.Status == domain.AccountQuotaExceeded && !additionalQuotaBlockRecovered(state.RefusalAt, primary, secondary, now), nil
		}
	}
	return account.Status != domain.AccountActive && EffectiveAccountQuotaStatus(account, state.Quotas, state.Credits, state.RefusalAt, now) != domain.AccountActive, nil
}

// keepsStickyConversation realizes "settle it uncharged without marking the
// conversation or replaying it": an explicit quota refusal by the sticky-only
// owner of the conversation reaches the client instead of a replay elsewhere.
// A request without an owner has not started a conversation on the account
// and may still move.
func keepsStickyConversation(owner *domain.Continuation, account domain.Account) bool {
	return owner != nil && account.StickyOnly && owner.AccountID == account.ID
}

// stickyQuotaError gives the client the owner's quota refusal as a usage
// limit, the shape Codex shows as "usage limit reached", instead of a
// generic upstream failure. Other errors are returned unchanged.
func stickyQuotaError(err error) error {
	var failure *ProviderFailure
	if !errors.As(err, &failure) || !failure.QuotaRefused {
		return err
	}
	kept := *failure
	kept.Code, kept.Status = UsageLimitCode, http.StatusTooManyRequests
	return &kept
}
