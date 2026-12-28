package application

import (
	"context"
	"errors"
	"time"

	"codex-lb/internal/domain"
)

const (
	modelRecheckTick = 10 * time.Minute
	// modelRecheckAge is how long an account goes without an answer before it
	// is asked. It also separates the requests to a paused account and model
	// whatever their outcome: nothing else shows that the account is used up.
	modelRecheckAge = 3 * time.Hour
	// modelRecheckRetry separates requests to one active account and model
	// whatever their outcome.
	modelRecheckRetry  = 30 * time.Minute
	modelRecheckPrompt = "Reply with OK."
)

type modelRecheckStore interface {
	ListAccounts(context.Context) ([]domain.Account, error)
	LoadSettings(context.Context) (domain.RuntimeSettings, error)
	AccountSelectionSnapshots
	ModelChecks
}

type modelAsker interface {
	ExecuteWarmupForGeneration(ctx context.Context, accountID string, generation int64, model string, reasoningEffort *string, prompt string) error
}

// ModelRecheckService realizes use case 4 of specs/substituted-model-routing.md:
// an avoided account gets no traffic that could show that ChatGPT serves the
// real model again, so it is asked with one tiny request. A paused account gets
// no traffic at all and is asked about every model that can be judged.
type ModelRecheckService struct {
	store modelRecheckStore
	asker modelAsker
	now   func() time.Time
	asked map[[2]string]time.Time // by account and model; used by one loop only
}

func NewModelRecheckService(store modelRecheckStore, asker modelAsker, now func() time.Time) *ModelRecheckService {
	if now == nil {
		now = time.Now
	}
	return &ModelRecheckService{store: store, asker: asker, now: now, asked: map[[2]string]time.Time{}}
}

// Run asks due accounts until ctx ends.
func (s *ModelRecheckService) Run(ctx context.Context, schedule BackgroundSchedule) {
	RunPeriodic(ctx, "model_rechecks", schedule, modelRecheckTick, nil, s.recheck)
}

func (s *ModelRecheckService) recheck(ctx context.Context) error {
	settings, err := s.store.LoadSettings(ctx)
	if err != nil || !settings.AvoidSubstitutedModels {
		return err
	}
	checks, err := s.store.ModelChecks(ctx, "")
	if err != nil || len(checks) == 0 {
		return err
	}
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(accounts))
	for _, account := range accounts {
		ids = append(ids, account.ID)
	}
	usage, err := s.store.AccountSelectionSnapshot(ctx, ids)
	if err != nil {
		return err
	}
	now := s.now()
	for target, at := range s.asked {
		if now.Sub(at) >= modelRecheckAge {
			delete(s.asked, target)
		}
	}
	effort := "low"
	var failed error
	for _, account := range accounts {
		paused := account.Status == domain.AccountPaused
		if paused {
			account.Status = domain.AccountActive // Judge its quota without the pause.
		}
		if account.Status != domain.AccountActive || !warmupEligible(account) {
			continue
		}
		state := usage[account.ID]
		if EffectiveAccountQuotaStatus(account, state.Quotas, state.Credits, state.RefusalAt, now) != domain.AccountActive {
			continue // Usage already shows that ChatGPT would refuse.
		}
		candidates, retry := checks.Substituted(account.ID, account.Generation, now), modelRecheckRetry
		if paused {
			candidates, retry = checks.Comparable(account.ID, account.Generation, now), modelRecheckAge
		}
		for _, check := range candidates {
			if now.Sub(check.SentAt) < modelRecheckAge || !paused && !domain.SteersSubstitutedModel(check.Model) {
				continue
			}
			target := [2]string{account.ID, check.Model}
			if at, asked := s.asked[target]; asked && now.Sub(at) < retry {
				continue
			}
			s.asked[target] = s.now() // Earlier requests of this pass may have been slow.
			failed = errors.Join(failed, s.asker.ExecuteWarmupForGeneration(ctx, account.ID, account.Generation, check.Model, &effort, modelRecheckPrompt))
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	return failed
}
