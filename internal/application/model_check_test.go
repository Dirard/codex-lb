package application

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"codex-lb/internal/domain"
)

// An account with a substitute loses to any other free one before policies and
// affinity, and still serves when the others are full or absent
// (specs/substituted-model-routing.md R4).
func TestSelectionPrefersAccountsWithoutASubstitute(t *testing.T) {
	settings := domain.RuntimeSettings{RoutingStrategy: "usage_weighted", ProxyAccountStreamLimit: 1,
		StickyReallocationPrimaryBudgetThresholdPct: 95, StickyReallocationSecondaryBudgetThresholdPct: 100}
	weak, other := admissionTestChoices("weak")[0], admissionTestChoices("other")[0]
	weak.identity, weak.account.RoutingPolicy = domain.ModelSubstituted, "burn_first"
	other.primary = 90
	for _, identity := range []domain.ModelIdentity{domain.ModelGenuine, domain.ModelUnknown} {
		p := admissionTestProxy()
		other.identity = identity
		choices := func() []accountCandidate { return []accountCandidate{weak, other} }
		selected, lease, err := p.admittedAccount(t.Context(), choices(), settings, "key", false, true, "weak")
		if err != nil || selected.account.ID != "other" {
			t.Fatalf("identity %d: %s %v", identity, selected.account.ID, err)
		}
		selected, spill, err := p.admittedAccount(t.Context(), choices(), settings, "key", false, true, "weak")
		if err != nil || selected.account.ID != "weak" {
			t.Fatalf("beside a full account: %s %v", selected.account.ID, err)
		}
		spill.release()
		lease.release()
	}
	selected, lease, err := admissionTestProxy().admittedAccount(t.Context(), []accountCandidate{weak}, settings, "key", false, true)
	if err != nil || selected.account.ID != "weak" {
		t.Fatalf("alone: %s %v", selected.account.ID, err)
	}
	lease.release()
}

// The owner of a chat keeps the rights of a confirmed owner among candidates:
// neither the recovery reserve nor the fair share of its key holds it back.
func TestOwnerAmongCandidatesIsAdmittedLikeAnOwner(t *testing.T) {
	p := admissionTestProxy()
	settings := domain.RuntimeSettings{RoutingStrategy: "round_robin", ProxyAccountStreamLimit: 3, ProxyAccountStreamRecoveryReserve: 1, ProxyApiKeyFairShareCongestionThresholdPct: 1}
	for range 2 {
		for _, id := range []string{"owner", "other"} {
			if _, _, err := p.admittedAccount(t.Context(), admissionTestChoices(id), settings, "key", true, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	choices := admissionTestChoices("other", "owner")
	choices[0].identity, choices[1].identity, choices[1].owned = domain.ModelGenuine, domain.ModelSubstituted, true
	selected, _, err := p.admittedAccount(t.Context(), choices, settings, "key", false, true)
	if err != nil || !selected.owned {
		t.Fatalf("%+v %v", selected.account, err)
	}
}

type recheckStub struct {
	settings domain.RuntimeSettings
	accounts []domain.Account
	checks   domain.ModelChecks
	asked    []string
	err      error
}

func (s *recheckStub) ListAccounts(context.Context) ([]domain.Account, error) { return s.accounts, nil }
func (s *recheckStub) LoadSettings(context.Context) (domain.RuntimeSettings, error) {
	return s.settings, nil
}
func (s *recheckStub) ModelChecks(context.Context, string) (domain.ModelChecks, error) {
	return s.checks, nil
}
func (s *recheckStub) ExecuteWarmupForGeneration(_ context.Context, account string, generation int64, model string, effort *string, prompt string) error {
	if generation != 4 || effort == nil || *effort != "low" || prompt == "" {
		return errors.New("unexpected request")
	}
	s.asked = append(s.asked, account+" "+model)
	return s.err
}

// Only active accounts whose substitute was seen three hours ago or earlier are
// asked, one failure is not repeated at once, and nothing is sent with the
// option off (R7).
func TestAvoidedAccountsAreAskedAgain(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	stub := &recheckStub{settings: domain.RuntimeSettings{AvoidSubstitutedModels: true}, err: errors.New("synthetic")}
	add := func(id string, status domain.AccountStatus, model string, topP float64, age time.Duration) {
		account := warmupAccount(id, status)
		account.Generation = 4
		if !slices.ContainsFunc(stub.accounts, func(a domain.Account) bool { return a.ID == id }) {
			stub.accounts = append(stub.accounts, account)
		}
		check := domain.ModelCheck{ModelObservation: domain.ModelObservation{AccountID: id, Generation: 4, Model: model, TopP: topP, SentAt: now.Add(-age)}}
		if topP >= 1 {
			check.FullAt = &check.SentAt
		}
		stub.checks = append(stub.checks, check)
	}
	add("real", domain.AccountActive, "gpt-6.3-astra", 1, 5*time.Hour)
	add("real", domain.AccountActive, "gpt-6.2-sol", 1, 5*time.Hour)
	add("due", domain.AccountActive, "gpt-6.3-astra", 0.98, 3*time.Hour)
	add("due", domain.AccountActive, "gpt-6.2-sol", 0.98, 5*time.Hour)
	add("due", domain.AccountActive, "gpt-6-astra", 0.98, 5*time.Hour) // Nobody has a better one.
	add("recent", domain.AccountActive, "gpt-6.3-astra", 0.98, 2*time.Hour)
	add("paused", domain.AccountPaused, "gpt-6.3-astra", 0.98, 5*time.Hour)
	add("exhausted", domain.AccountQuotaExceeded, "gpt-6.3-astra", 0.98, 5*time.Hour)
	service := NewModelRecheckService(stub, stub, func() time.Time { return now })
	run := func(wantErr bool, want ...string) {
		t.Helper()
		stub.asked = nil
		if err := service.recheck(t.Context()); (err != nil) != wantErr || !slices.Equal(stub.asked, want) {
			t.Fatalf("asked %v, want %v: %v", stub.asked, want, err)
		}
	}
	run(true, "due gpt-6.3-astra")
	now = now.Add(29 * time.Minute)
	run(false)
	now = now.Add(time.Minute)
	stub.err = nil
	run(false, "due gpt-6.3-astra")
	now = now.Add(30 * time.Minute)
	run(false, "due gpt-6.3-astra", "recent gpt-6.3-astra")
	now = now.Add(time.Hour)
	stub.settings.AvoidSubstitutedModels = false
	run(false)
}

// A synthetic request tells about the model like any other answer (R7).
func TestWarmupObservesTheModel(t *testing.T) {
	topP := 1.0
	provider := &stubResponseProvider{result: ResponseResult{ResponseID: "resp_1", TopP: &topP, Usage: domain.UsageAmount{InputTokens: 3, OutputTokens: 2}, UsageKnown: true}}
	service, store, _, _, _, now := newWarmupTestService(t, provider)
	account := warmupAccount("acct", domain.AccountActive)
	if err := store.SaveAccount(t.Context(), account); err != nil {
		t.Fatal(err)
	}
	var seen []domain.ModelObservation
	service.Observe = func(_ context.Context, observation domain.ModelObservation) error {
		seen = append(seen, observation)
		return errors.New("a lost observation does not fail the request")
	}
	for range 2 {
		if err := service.ExecuteWarmup(t.Context(), "acct", "gpt-6-astra", nil, ""); err != nil {
			t.Fatal(err)
		}
		provider.result.TopP = nil
	}
	want := []domain.ModelObservation{{AccountID: "acct", Model: "gpt-6-astra", TopP: 1, SentAt: *now}}
	if !slices.Equal(seen, want) {
		t.Fatalf("%+v, want %+v", seen, want)
	}
}
