package application

import (
	"context"
	"time"

	"codex-lb/internal/domain"
)

// QuotaCheckpoint pairs the last provider outcome with the accepted usage
// observation. Either can change while a probe or usage fetch is in flight.
type QuotaCheckpoint struct {
	Version        int64
	Observation    int64
	PendingRenewal bool
}

// AccountQuotaRecovery applies the confirmed-reset transition without writing
// a stale full Account snapshot over credentials or administrator policy.
type AccountQuotaRecovery interface {
	CaptureQuotaCheckpoint(context.Context, string) (QuotaCheckpoint, error)
	RecoverAccountQuota(context.Context, string, int64, int64) (bool, error)
	SaveBlockedUsage(ctx context.Context, snapshot domain.AccountUsageSnapshot, checkpoint QuotaCheckpoint, recoverQuota, pendingRenewal bool) error
}

func (s *AccountUsageService) ConfigureQuotaRecovery(store AccountQuotaRecovery) {
	s.quotaRecovery = store
}

func quotaBlockedStatus(status domain.AccountStatus) bool {
	return status == domain.AccountRateLimited || status == domain.AccountQuotaExceeded
}

func rateLimitPermission(snapshot UsageSnapshot) (allowed, denied bool) {
	if snapshot.RateLimitAllowed != nil && !*snapshot.RateLimitAllowed {
		denied = true
	}
	if snapshot.RateLimitReached != nil && *snapshot.RateLimitReached {
		denied = true
	}
	return !denied && snapshot.RateLimitAllowed != nil && *snapshot.RateLimitAllowed &&
		snapshot.RateLimitReached != nil && !*snapshot.RateLimitReached, denied
}

// A renewed paid allowance can supersede a Free monthly or daily window.
// Only an exact lone weekly primary proves that a normal five-hour window went away.
func paidQuotaLayout(plan string, snapshot UsageSnapshot, before []domain.AccountQuota) bool {
	const dayMinutes = 24 * 60
	const weekMinutes = 7 * dayMinutes
	week := snapshot.Secondary
	if plan == "" || plan == "free" || snapshot.Monthly != nil || week == nil ||
		week.WindowMinutes == nil || *week.WindowMinutes != weekMinutes {
		return false
	}
	if snapshot.Primary != nil || snapshot.WeeklyOnly {
		return true
	}
	for _, old := range before {
		if old.Window == "primary" {
			// Provider windows are truncated to minutes, so a day can appear as 1439.
			return old.WindowMinutes != nil && (*old.WindowMinutes == dayMinutes-1 || *old.WindowMinutes == dayMinutes || *old.WindowMinutes == weekMinutes)
		}
	}
	return true
}

// Check reset evidence only after checking availability of the governing layout.
func quotaResetAdvanced(before, after []domain.AccountQuota, started, observed time.Time) bool {
	for _, old := range before {
		fresh := quotaByWindow(after, old.Window)
		if old.ResetAt != nil && !old.ResetAt.After(started) && fresh != nil && fresh.ResetAt != nil &&
			fresh.ResetAt.After(observed) && fresh.ResetAt.Sub(*old.ResetAt) >= time.Minute {
			return true
		}
	}
	return false
}
