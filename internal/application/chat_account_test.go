package application_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

const chatTurn = `{"model":"gpt-6-sol","input":[{"role":"user","content":"hello"},{"type":"reasoning","encrypted_content":"former-thought"},{"role":"assistant","content":"hi"},{"role":"user","content":"go on"}]}`

// scopeFailure answers the owner check with an error of the database.
type scopeFailure struct {
	*sqlite.Store
	err error
}

func (s *scopeFailure) ScopedAccountForOwner(ctx context.Context, keyID, accountID string, now time.Time) (domain.Account, error) {
	if s.err != nil {
		return domain.Account{}, s.err
	}
	return s.Store.ScopedAccountForOwner(ctx, keyID, accountID, now)
}

// The new account gets neither the turn state nor the reasoning of the former
// one, and a failed check says nothing about the account
// (specs/chat-account-continuity.md R8).
func TestChatOfAGoneAccountTakesNoStateAlong(t *testing.T) {
	_, database, stub, vault := proxyFixtureParts(t)
	store := &scopeFailure{Store: database}
	proxy := application.NewProxy(store, stub, vault, application.ProxyConfig{})
	var turnStates []string
	stub.respond = func(_ context.Context, target application.ResponseTarget, _ json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		turnStates = append(turnStates, target.TurnState)
		return complete("resp_"+target.Account.ID, emit)
	}
	ctx := context.Background()
	chat := application.ResponseOptions{KeyID: "key-test", SessionID: "session", ThreadID: "thread"}
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil || stub.accounts[0] != "account-a" {
		t.Fatalf("first turn: %v %v", err, stub.accounts)
	}
	chat.TurnState = "state-of-account-a"
	if _, err := proxy.Respond(ctx, application.ResponseOptions{KeyID: "key-test", TurnState: "unknown"}, json.RawMessage(chatTurn), nil); err == nil {
		t.Fatal("an unknown turn state without a chat was accepted")
	}
	store.err = errors.New("synthetic database failure")
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); !errors.Is(err, store.err) || len(stub.accounts) != 1 {
		t.Fatalf("a failed check released the chat: %v %v", err, stub.accounts)
	}
	store.err = nil
	account, err := database.GetAccount(ctx, "account-a")
	if err != nil {
		t.Fatal(err)
	}
	account.Status = domain.AccountDeactivated
	if err := database.SaveAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil {
		t.Fatal(err)
	}
	if stub.accounts[1] != "account-b" || turnStates[1] != "" || strings.Contains(string(stub.bodies[1]), "former-thought") || !strings.Contains(string(stub.bodies[1]), "go on") {
		t.Fatalf("moved chat: %v, turn state %q, body %s", stub.accounts, turnStates[1], stub.bodies[1])
	}
}

// A chat never changes its provider, also when its account is gone.
func TestChatOfAGoneAccountKeepsItsProvider(t *testing.T) {
	proxy, store, stub := proxyFixture(t)
	proxy.ResolvePrice = func(context.Context, domain.Account, string) (pricing.Price, error) {
		return pricing.Price{Standard: pricing.Rates{Input: 1_000_000, Output: 1_000_000}}, nil
	}
	ctx := context.Background()
	chat := application.ResponseOptions{KeyID: "key-test", SessionID: "session", ThreadID: "thread"}
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	source := domain.ModelSource{ID: "source-c", Name: "Synthetic", Kind: domain.ModelSourceOpenAICompatible, BaseURL: "http://127.0.0.1:1/v1",
		Enabled: true, Responses: true, Models: []domain.ModelSourceModel{{Model: "gpt-6-sol", Enabled: true, Streaming: true}}, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveModelSource(ctx, source, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"account-a", "account-b"} {
		account, err := store.GetAccount(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		account.Status = domain.AccountPaused
		if err := store.SaveAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); !errors.Is(err, domain.ErrNoAccounts) || len(stub.accounts) != 1 {
		t.Fatalf("the chat changed its provider: %v %v", err, stub.accounts)
	}
	chat.ThreadID = "new-thread"
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil || stub.accounts[len(stub.accounts)-1] != "source-c" {
		t.Fatalf("a new chat: %v %v", err, stub.accounts)
	}
}

// Codex-Spark has a quota of its own, which decides where the chat goes on (R10).
func TestChatSwitchesToASeparatelyMeteredModel(t *testing.T) {
	proxy, store, stub := sparkFixture(t)
	ctx := context.Background()
	chat := application.ResponseOptions{KeyID: "key-test", SessionID: "session", ThreadID: "thread"}
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil || stub.accounts[0] != "account-a" {
		t.Fatalf("first turn: %v %v", err, stub.accounts)
	}
	sparkQuota(t, store, map[string]float64{"account-a": 100, "account-b": 0}, time.Now().UTC())
	for range 2 {
		if _, err := proxy.Respond(ctx, chat, sparkTurn, nil); err != nil {
			t.Fatalf("switch to the metered model: %v %v", err, stub.accounts)
		}
	}
	if stub.accounts[1] != "account-b" || stub.accounts[2] != "account-b" {
		t.Fatalf("accounts: %v", stub.accounts)
	}
}

// sparkQuota reports the separate quota of both accounts, which are on a plan
// that has one.
func sparkQuota(t *testing.T, store *sqlite.Store, used map[string]float64, at time.Time) {
	t.Helper()
	ctx, reset := context.Background(), at.Add(time.Hour)
	for id, percent := range used {
		account, err := store.GetAccount(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		account.PlanType, account.Status = "pro", domain.AccountActive
		if err := store.SaveAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveAccountUsageSnapshot(ctx, domain.AccountUsageSnapshot{AccountID: id, ObservedAt: at, AdditionalReported: true,
			AdditionalQuotas: []domain.AccountAdditionalQuota{{AccountID: id, QuotaKey: "codex_spark", Window: "primary", UsedPercent: percent, ResetAt: &reset, ObservedAt: at}}}); err != nil {
			t.Fatal(err)
		}
	}
}

func sparkFixture(t *testing.T) (*application.Proxy, *sqlite.Store, *responseStub) {
	proxy, store, stub := proxyFixture(t)
	proxy.ResolvePrice = func(context.Context, domain.Account, string) (pricing.Price, error) {
		return pricing.Price{Standard: pricing.Rates{Input: 1_000_000, Output: 1_000_000}}, nil
	}
	answers := 0
	stub.respond = func(_ context.Context, _ application.ResponseTarget, _ json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		answers++
		return complete(fmt.Sprintf("resp_%d", answers), emit)
	}
	return proxy, store, stub
}

var sparkTurn = json.RawMessage(strings.Replace(chatTurn, "gpt-6-sol", "gpt-5.3-codex-spark", 1))

// The former account keeps the chat while its separate quota allows, although
// new chats would go to the account that used less of it.
func TestChatStaysWhileItsAccountHasTheSeparateQuota(t *testing.T) {
	proxy, store, stub := sparkFixture(t)
	ctx := context.Background()
	chat := application.ResponseOptions{KeyID: "key-test", SessionID: "session", ThreadID: "thread"}
	sparkQuota(t, store, map[string]float64{"account-a": 10, "account-b": 0}, time.Now().UTC())
	for _, turn := range []json.RawMessage{json.RawMessage(chatTurn), sparkTurn, json.RawMessage(chatTurn)} {
		if _, err := proxy.Respond(ctx, chat, turn, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(stub.accounts, []string{"account-a", "account-a", "account-a"}) || !strings.Contains(string(stub.bodies[1]), "former-thought") {
		t.Fatalf("accounts: %v, body %s", stub.accounts, stub.bodies[1])
	}
}

// catalogOf loads a catalog that was read from the given accounts only; just
// the served ones list the model.
func catalogOf(t *testing.T, proxy *application.Proxy, store *sqlite.Store, read, served []string) {
	t.Helper()
	const model = "gpt-6-sol"
	snapshot := &domain.CatalogSnapshot{
		Models:                  map[string]domain.CatalogModel{model: {Slug: model, SupportedInAPI: true, SourceKind: domain.ModelCatalogSourceSubscription, AvailableInPlans: []string{"plus"}}},
		ModelPlans:              map[string][]string{model: {"plus"}},
		ModelAccounts:           map[string][]string{model: served},
		AccountPlans:            map[string]string{},
		AccountCatalogsComplete: true,
	}
	for _, id := range read {
		snapshot.AccountPlans[id] = "plus"
	}
	if len(served) == 0 {
		snapshot.Models, snapshot.ModelPlans, snapshot.ModelAccounts, snapshot.SuppressedModels = nil, nil, nil, []string{model}
	}
	if err := store.SaveModelCatalogSnapshot(t.Context(), domain.ModelCatalogRecord{SchemaVersion: application.ModelCatalogSchemaVersion,
		RefreshedAt: time.Now().UTC(), ContentHash: strings.Join(append(read, served...), ","), Snapshot: snapshot}); err != nil {
		t.Fatal(err)
	}
	catalog := application.NewModelCatalogService(store, nil, nil, application.ModelCatalogConfig{})
	if err := catalog.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	proxy.Catalog = catalog
}

// The catalog is read from active accounts only. An account that is missing
// there for its quota has not lost the model.
func TestExhaustedAccountMissingFromTheCatalogKeepsItsChat(t *testing.T) {
	for name, test := range map[string]struct {
		sticky bool
		served []string // by the accounts that the catalog was read from
	}{
		"sticky-only": {true, []string{"account-b"}}, "ordinary": {false, []string{"account-b"}},
		"sticky-only, the model is served nowhere else": {true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			proxy, store, stub := sparkFixture(t)
			ctx := context.Background()
			chat := application.ResponseOptions{KeyID: "key-test", SessionID: "session", ThreadID: "thread"}
			if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil {
				t.Fatal(err)
			}
			account, err := store.GetAccount(ctx, "account-a")
			if err != nil {
				t.Fatal(err)
			}
			account.Status, account.StickyOnly = domain.AccountQuotaExceeded, test.sticky
			if err := store.SaveAccount(ctx, account); err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateAccountStickyOnly(ctx, "account-a", test.sticky); err != nil {
				t.Fatal(err)
			}
			catalogOf(t, proxy, store, []string{"account-b"}, test.served)
			if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil || stub.accounts[1] != "account-a" {
				t.Fatalf("exhausted owner: %v %v", err, stub.accounts)
			}
		})
	}
}

// A third account without a catalog entry makes the catalog no authority for
// new work. The chat must not return to the account that lacks the model.
func TestChatDoesNotReturnToAnAccountWithoutItsModel(t *testing.T) {
	proxy, store, stub := sparkFixture(t)
	ctx := context.Background()
	chat := application.ResponseOptions{KeyID: "key-test", SessionID: "session", ThreadID: "thread"}
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil {
		t.Fatal(err)
	}
	third, err := store.GetAccount(ctx, "account-b")
	if err != nil {
		t.Fatal(err)
	}
	credential, err := store.GetAccountCredential(ctx, third.ID)
	if err != nil {
		t.Fatal(err)
	}
	third.ID, third.Email, third.Status = "account-c", "account-c@example.invalid", domain.AccountQuotaExceeded
	credential.AccountID = third.ID
	if err := store.SaveAccount(ctx, third); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveAccountCredential(ctx, credential); err != nil {
		t.Fatal(err)
	}
	catalogOf(t, proxy, store, []string{"account-a", "account-b"}, []string{"account-b"})
	for range 2 {
		if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(stub.accounts, []string{"account-a", "account-b", "account-b"}) {
		t.Fatalf("accounts: %v", stub.accounts)
	}
}

// The refusal was about the separate quota. A usage poll that finds the
// standard quota in order does not end it, else every retry would block the
// whole account again (R11).
func TestQuotaMarkOfAMeteredModelFollowsItsQuota(t *testing.T) {
	proxy, store, stub := sparkFixture(t)
	ctx, now := context.Background(), time.Now().UTC()
	chat := application.ResponseOptions{KeyID: "key-test", SessionID: "session", ThreadID: "thread"}
	sparkQuota(t, store, map[string]float64{"account-a": 0, "account-b": 100}, now)
	if _, err := proxy.Respond(ctx, chat, sparkTurn, nil); err != nil || stub.accounts[0] != "account-a" {
		t.Fatalf("first turn: %v %v", err, stub.accounts)
	}
	answer := stub.respond
	stub.respond = func(context.Context, application.ResponseTarget, json.RawMessage, func(application.ResponseEvent) error) (application.ResponseResult, error) {
		return application.ResponseResult{}, &application.ProviderFailure{Code: "usage_limit_reached", Status: 429, QuotaRefused: true, Dispatched: true}
	}
	_, _ = proxy.Respond(ctx, chat, sparkTurn, nil)
	for range 2 {
		sparkQuota(t, store, map[string]float64{"account-a": 100, "account-b": 100}, now.Add(time.Second))
		var refusal *application.ProxyError
		if _, err := proxy.Respond(ctx, chat, sparkTurn, nil); !errors.As(err, &refusal) || refusal.Code != "quota_exhausted" || len(stub.accounts) != 2 {
			t.Fatalf("exhausted model: %v %v", err, stub.accounts)
		}
	}
	stub.respond = answer
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil || stub.accounts[2] != "account-a" {
		t.Fatalf("back to the standard model: %v %v", err, stub.accounts)
	}
}

// A sticky-only account keeps its chats, whatever the model.
func TestStickyAccountKeepsAChatThatSwitchesItsModel(t *testing.T) {
	proxy, store, stub := sparkFixture(t)
	ctx := context.Background()
	chat := application.ResponseOptions{KeyID: "key-test", SessionID: "session", ThreadID: "thread"}
	if _, err := proxy.Respond(ctx, chat, json.RawMessage(chatTurn), nil); err != nil {
		t.Fatal(err)
	}
	sparkQuota(t, store, map[string]float64{"account-a": 90, "account-b": 0}, time.Now().UTC())
	if err := store.UpdateAccountStickyOnly(ctx, "account-a", true); err != nil {
		t.Fatal(err)
	}
	if _, err := proxy.Respond(ctx, chat, sparkTurn, nil); err != nil || stub.accounts[1] != "account-a" {
		t.Fatalf("sticky-only account: %v %v", err, stub.accounts)
	}
}
