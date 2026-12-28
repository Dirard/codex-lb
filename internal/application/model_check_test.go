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

type recheckStub struct {
	settings domain.RuntimeSettings
	accounts []domain.Account
	checks   domain.ModelChecks
	usage    map[string]domain.AccountSelectionState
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
func (s *recheckStub) AccountSelectionSnapshot(context.Context, []string) (map[string]domain.AccountSelectionState, error) {
	return s.usage, nil
}
func (s *recheckStub) ExecuteWarmupForGeneration(_ context.Context, account string, generation int64, model string, effort *string, prompt string) error {
	if generation != 4 || effort == nil || *effort != "low" || prompt == "" {
		return errors.New("unexpected request")
	}
	s.asked = append(s.asked, account+" "+model)
	return s.err
}

// recheckTest runs the job by hand against recorded answers.
type recheckTest struct {
	*recheckStub
	service *ModelRecheckService
	now     time.Time
	takes   time.Duration // how long ChatGPT needs for an answer
}

func (test *recheckTest) ExecuteWarmupForGeneration(ctx context.Context, account string, generation int64, model string, effort *string, prompt string) error {
	test.now = test.now.Add(test.takes)
	return test.recheckStub.ExecuteWarmupForGeneration(ctx, account, generation, model, effort, prompt)
}

func newRecheckTest() *recheckTest {
	test := &recheckTest{recheckStub: &recheckStub{settings: domain.RuntimeSettings{AvoidSubstitutedModels: true}, usage: map[string]domain.AccountSelectionState{}},
		now: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)}
	test.service = NewModelRecheckService(test, test, func() time.Time { return test.now })
	return test
}

// add records an answer that the account's generation 4 gave age ago.
func (test *recheckTest) add(id string, status domain.AccountStatus, model string, topP float64, age time.Duration) {
	account := warmupAccount(id, status)
	account.Generation = 4
	if !slices.ContainsFunc(test.accounts, func(a domain.Account) bool { return a.ID == id }) {
		test.accounts = append(test.accounts, account)
	}
	check := domain.ModelCheck{ModelObservation: domain.ModelObservation{AccountID: id, Generation: 4, Model: model, TopP: topP, SentAt: test.now.Add(-age)}}
	if topP >= 1 {
		check.FullAt = &check.SentAt
	}
	test.checks = append(test.checks, check)
}

// useUp records a week without quota left until reset.
func (test *recheckTest) useUp(id string, reset time.Time) {
	week := 7 * 24 * 60
	test.usage[id] = domain.AccountSelectionState{Quotas: []domain.AccountQuota{{AccountID: id, Window: "secondary", UsedPercent: 100, WindowMinutes: &week, ResetAt: &reset, ObservedAt: test.now}}}
}

func (test *recheckTest) wantAsked(t *testing.T, wantErr bool, want ...string) {
	t.Helper()
	test.asked = nil
	if err := test.service.recheck(t.Context()); (err != nil) != wantErr || !slices.Equal(test.asked, want) {
		t.Fatalf("asked %v, want %v: %v", test.asked, want, err)
	}
}

// Of the active accounts only those whose substitute was seen three hours ago
// or earlier are asked, one failure is not repeated at once, and nothing is
// sent with the option off (R7).
func TestAvoidedAccountsAreAskedAgain(t *testing.T) {
	test := newRecheckTest()
	test.err = errors.New("synthetic")
	test.add("real", domain.AccountActive, "gpt-6.3-astra", 1, 5*time.Hour)
	test.add("real", domain.AccountActive, "gpt-6.2-sol", 1, 5*time.Hour)
	test.add("due", domain.AccountActive, "gpt-6.3-astra", 0.98, 3*time.Hour)
	test.add("due", domain.AccountActive, "gpt-6.2-sol", 0.98, 5*time.Hour)
	test.add("due", domain.AccountActive, "gpt-6-astra", 0.98, 5*time.Hour) // Nobody has a better one.
	test.add("recent", domain.AccountActive, "gpt-6.3-astra", 0.98, 2*time.Hour)
	test.add("exhausted", domain.AccountQuotaExceeded, "gpt-6.3-astra", 0.98, 5*time.Hour)
	// ChatGPT has refused nothing yet, but the week is used up.
	test.add("used up", domain.AccountActive, "gpt-6.3-astra", 0.98, 5*time.Hour)
	test.useUp("used up", test.now.Add(24*time.Hour))
	test.wantAsked(t, true, "due gpt-6.3-astra")
	test.now = test.now.Add(29 * time.Minute)
	test.wantAsked(t, false)
	test.now = test.now.Add(time.Minute)
	test.err = nil
	test.wantAsked(t, false, "due gpt-6.3-astra")
	test.now = test.now.Add(30 * time.Minute)
	test.wantAsked(t, false, "due gpt-6.3-astra", "recent gpt-6.3-astra")
	test.now = test.now.Add(time.Hour)
	test.settings.AvoidSubstitutedModels = false
	test.wantAsked(t, false)
}

// A paused account has no traffic, so it is asked about every model that can be
// judged, whatever it answered last and however long ago (R9).
func TestPausedAccountsAreAskedToo(t *testing.T) {
	test := newRecheckTest()
	test.err = errors.New("synthetic")
	test.add("real", domain.AccountActive, "gpt-6.3-astra", 1, 5*time.Hour)
	test.add("real", domain.AccountActive, "gpt-6.2-sol", 1, 5*time.Hour)
	test.add("weak", domain.AccountPaused, "gpt-6.3-astra", 0.98, 3*time.Hour)
	test.add("weak", domain.AccountPaused, "gpt-6.2-sol", 0.98, 9*24*time.Hour)
	test.add("weak", domain.AccountPaused, "gpt-6.1-sol", 0.98, 5*time.Hour) // Nobody has a better one.
	test.add("good", domain.AccountPaused, "gpt-6.3-astra", 1, 4*time.Hour)
	test.add("recent", domain.AccountPaused, "gpt-6.3-astra", 0.98, 2*time.Hour)
	test.add("renewed", domain.AccountPaused, "gpt-6.3-astra", 0.98, 5*time.Hour)
	test.accounts[len(test.accounts)-1].Generation = 5
	for _, status := range []domain.AccountStatus{domain.AccountReauthRequired, domain.AccountDeactivated} {
		test.add(string(status), status, "gpt-6.3-astra", 0.98, 5*time.Hour)
	}
	test.add("used up", domain.AccountPaused, "gpt-6.3-astra", 0.98, 5*time.Hour)
	test.useUp("used up", test.now.Add(2*time.Hour))
	test.add("credits", domain.AccountPaused, "gpt-6.3-astra", 0.98, 5*time.Hour)
	test.useUp("credits", test.now.Add(48*time.Hour))
	paid := test.usage["credits"]
	paid.Credits = &domain.AccountCreditStatus{Balance: new(12.5)}
	test.usage["credits"] = paid
	all := []string{"weak gpt-6.2-sol", "weak gpt-6.3-astra", "good gpt-6.3-astra", "credits gpt-6.3-astra"}
	test.wantAsked(t, true, all...)
	// Usage of a paused account is not polled: only time shows that it can answer again.
	test.now = test.now.Add(time.Hour)
	test.wantAsked(t, true, "recent gpt-6.3-astra")
	test.now = test.now.Add(time.Hour)
	test.wantAsked(t, true, "used up gpt-6.3-astra")
	test.now = test.now.Add(59 * time.Minute)
	test.wantAsked(t, false)
	test.now = test.now.Add(time.Minute)
	test.err = nil
	test.wantAsked(t, false, all...)
	test.now = test.now.Add(24 * time.Hour)
	test.settings.AvoidSubstitutedModels = false
	test.wantAsked(t, false)
}

// The waiting time of an account starts with its own request, not with a pass
// that other accounts made long (R7, R9).
func TestSlowAnswersDoNotShortenTheWait(t *testing.T) {
	test := newRecheckTest()
	test.err, test.takes = errors.New("synthetic timeout"), 10*time.Minute
	test.add("real", domain.AccountActive, "gpt-6.3-astra", 1, 5*time.Hour)
	test.add("real", domain.AccountActive, "gpt-6.2-sol", 1, 5*time.Hour)
	test.add("paused", domain.AccountPaused, "gpt-6.2-sol", 0.98, 5*time.Hour)
	test.add("paused", domain.AccountPaused, "gpt-6.3-astra", 0.98, 5*time.Hour)
	test.add("due", domain.AccountActive, "gpt-6.3-astra", 0.98, 5*time.Hour)
	started := test.now
	test.wantAsked(t, true, "paused gpt-6.2-sol", "paused gpt-6.3-astra", "due gpt-6.3-astra")
	test.takes = 0
	for _, step := range []struct {
		after time.Duration
		want  []string
	}{
		{49 * time.Minute, nil},
		{50 * time.Minute, []string{"due gpt-6.3-astra"}},
		{3 * time.Hour, []string{"paused gpt-6.2-sol", "due gpt-6.3-astra"}},
		{3*time.Hour + 9*time.Minute, nil},
		{3*time.Hour + 10*time.Minute, []string{"paused gpt-6.3-astra"}},
	} {
		test.now = started.Add(step.after)
		test.wantAsked(t, step.want != nil, step.want...)
	}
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
