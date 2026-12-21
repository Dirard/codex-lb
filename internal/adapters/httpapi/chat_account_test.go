package httpapi_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

// prefer makes an account the first choice for chats without an owner.
func (f *audioFixture) prefer(t *testing.T, preferred string) {
	t.Helper()
	for _, id := range []string{"wire-account", "backup-account"} {
		f.change(t, id, func(account *domain.Account) {
			account.RoutingPolicy = map[bool]string{true: "burn_first", false: "normal"}[id == preferred]
		})
	}
}

func (f *audioFixture) change(t *testing.T, id string, change func(*domain.Account)) {
	t.Helper()
	account, err := f.store.GetAccount(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	change(&account)
	if err := f.store.SaveAccount(t.Context(), account); err != nil {
		t.Fatal(err)
	}
}

func codexChatTurn(turns int) string {
	chat := append([]string{}, codexChat...)
	for n := range turns {
		chat = append(chat, answerMessage(n+1), goOnMessage)
	}
	return audioRequest(chat...)
}

// Other chats fill the space of stored histories within minutes. A chat must
// still know its account (specs/chat-account-continuity.md R6).
func TestChatKeepsItsAccountWhenHistoriesAreEvicted(t *testing.T) {
	f := newAudioFixture(t)
	turn := func(turns int) {
		t.Helper()
		// Without a prompt cache key and sticky threads only the record binds.
		if status, body := f.post(t, "one", codexChatTurn(turns)); status != 200 {
			t.Fatalf("turn %d: %d %s", turns+1, status, body)
		}
	}
	settings, err := f.store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	settings.StickyThreadsEnabled = false
	if err := f.store.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	turn(0)
	f.prefer(t, "backup-account")
	raw := make([]byte, 3000)
	raw[0] = 0x80
	history := []byte(base64.URLEncoding.EncodeToString(raw))
	now := time.Now().UTC()
	for n := range 6 {
		other := domain.Continuation{ResponseID: fmt.Sprintf("other_%d", n), KeyID: "wire-key", AccountID: "backup-account", ProviderID: "openai", Model: "gpt-6-luna",
			CreatedAt: now.Add(time.Duration(n+1) * time.Millisecond), ExpiresAt: now.Add(time.Hour), ContextEncrypted: history}
		if err := f.store.SaveContinuation(t.Context(), other, domain.ContinuationBounds{MaxRecords: 100, MaxContextBytes: int64(2 * len(history))}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.GetContinuation(t.Context(), "wire-key", "resp_1", time.Now()); err == nil {
		t.Fatal("the history was not evicted")
	}
	turn(1)
	f.wantCalls(t, "wire-account", "wire-account")
}

// A record that lives for a day must not trap the chat on an account that the
// key can no longer use (R8, R9).
func TestChatLeavesAnAccountThatIsGone(t *testing.T) {
	for name, lose := range map[string]func(*testing.T, *audioFixture){
		"paused": func(t *testing.T, f *audioFixture) {
			f.change(t, "wire-account", func(account *domain.Account) { account.Status = domain.AccountPaused })
		},
		"removed from the key": func(t *testing.T, f *audioFixture) {
			key, err := f.store.GetAPIKey(t.Context(), "wire-key")
			if err != nil {
				t.Fatal(err)
			}
			key.AccountAssignmentScopeEnabled, key.AssignedAccountIDs = true, []string{"backup-account"}
			if err := f.store.SaveAPIKey(t.Context(), key, time.Now()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		start := func(t *testing.T) *audioFixture {
			t.Helper()
			f := newAudioFixture(t)
			if status, body := f.post(t, "one", codexChatTurn(0)); status != 200 {
				t.Fatalf("first turn: %d %s", status, body)
			}
			lose(t, f)
			return f
		}
		t.Run(name+", turn", func(t *testing.T) {
			f := start(t)
			status, body := f.post(t, "one", codexChatTurn(1))
			f.wantPortable(t, status, body)
			f.change(t, "wire-account", func(account *domain.Account) { account.Status = domain.AccountActive })
			if status, body := f.post(t, "one", codexChatTurn(2)); status != 200 {
				t.Fatalf("next turn: %d %s", status, body)
			}
			f.wantCalls(t, "wire-account", "backup-account", "backup-account")
		})
		t.Run(name+", compaction", func(t *testing.T) {
			f := start(t)
			status, body := f.compaction(t, "one", "", codexChat...)
			f.wantPortable(t, status, body)
			f.wantCalls(t, "wire-account", "backup-account")
		})
		t.Run(name+", state of the account", func(t *testing.T) {
			f := start(t)
			bound := `{"type":"item_reference","id":"opaque"}`
			status, body := f.post(t, "one", audioRequest(bound, goOnMessage))
			if status != 409 || !strings.Contains(body, "previous_response_owner_unavailable") {
				t.Fatalf("bound turn: %d %s", status, body)
			}
			if status, body := f.compaction(t, "one", "", bound, goOnMessage); status != 409 || !strings.Contains(body, "previous_response_owner_unavailable") {
				t.Fatalf("bound compaction: %d %s", status, body)
			}
			f.wantCalls(t, "wire-account")
		})
		t.Run(name+", WebSocket", func(t *testing.T) {
			f := newAudioFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
			create := func(body string) string {
				return strings.Replace(body, `{"model"`, `{"type":"response.create","model"`, 1)
			}
			turn(create(codexChatTurn(0)))
			lose(t, f)
			if got := turn(create(`{"model":"gpt-6-luna","previous_response_id":"resp_1","input":[` + goOnMessage + `]}`)); !strings.Contains(got, "previous_response_not_found") {
				t.Fatalf("the client was not asked for the chat: %s", got)
			}
			got := turn(create(codexChatTurn(1)))
			if !strings.Contains(got, "resp_2") {
				t.Fatalf("complete chat: %s", got)
			}
			f.wantPortable(t, 200, got)
			f.wantCalls(t, "wire-account", "backup-account")
		})
	}
}

// With a single account the quota refusal has nowhere to go. Once the account
// recovers, the chat goes on there (R11).
func TestChatReturnsAfterItsAccountRecovers(t *testing.T) {
	f := newAudioFixture(t)
	f.change(t, "backup-account", func(account *domain.Account) { account.Status = domain.AccountPaused })
	if status, body := f.post(t, "one", codexChatTurn(0)); status != 200 {
		t.Fatalf("first turn: %d %s", status, body)
	}
	f.exhaust("wire-account")
	for range 2 { // The blocked account is asked only once.
		if status, body := f.post(t, "one", codexChatTurn(1)); status == 200 {
			t.Fatalf("exhausted account: %d %s", status, body)
		}
	}
	f.set(func() { delete(f.exhausted, "wire-account") })
	f.change(t, "wire-account", func(account *domain.Account) { account.Status = domain.AccountActive })
	for _, send := range []func() (int, string){
		func() (int, string) { return f.compaction(t, "one", "", codexChat...) },
		func() (int, string) { return f.post(t, "one", codexChatTurn(1)) },
	} {
		if status, body := send(); status != 200 {
			t.Fatalf("recovered account: %d %s", status, body)
		}
	}
	f.wantCalls(t, "wire-account", "wire-account", "wire-account", "wire-account")
}

// Nothing in the chat belongs to the gone account, so nothing may hold it
// there, also not an item that this version does not know (R8).
func TestChatOfAGoneAccountMovesWithUnknownItems(t *testing.T) {
	const settings = `"tools":[],"parallel_tool_calls":true,"text":{"verbosity":"low"},`
	chat := append([]string{`{"type":"future_item","payload":"kept"}`, `{"type":"local_shell_call","call_id":"s1","status":"completed","action":{"type":"exec","command":["ls"]}}`}, codexChat...)
	for name, send := range map[string]func(*audioFixture) (int, string){
		"turn":       func(f *audioFixture) (int, string) { return f.post(t, "one", audioRequest(chat...)) },
		"compaction": func(f *audioFixture) (int, string) { return f.compaction(t, "one", settings, chat...) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAudioFixture(t)
			if status, body := f.post(t, "one", codexChatTurn(0)); status != 200 {
				t.Fatalf("first turn: %d %s", status, body)
			}
			f.change(t, "wire-account", func(account *domain.Account) { account.Status = domain.AccountPaused })
			status, body := send(f)
			f.wantPortable(t, status, body)
			if input := f.lastInput(); !strings.Contains(input, "future_item") || !strings.Contains(input, "local_shell_call") {
				t.Fatalf("items were lost: %s", input)
			}
			f.wantCalls(t, "wire-account", "backup-account")
		})
	}
}

// The new account may refuse as well. The chat has no owner to return to, so
// its unknown items do not stop the search for a third account either.
func TestChatOfAGoneAccountTriesTheNextOne(t *testing.T) {
	for name, send := range map[string]func(*audioFixture, ...string) (int, string){
		"turn":       func(f *audioFixture, items ...string) (int, string) { return f.post(t, "one", audioRequest(items...)) },
		"compaction": func(f *audioFixture, items ...string) (int, string) { return f.compaction(t, "one", "", items...) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAudioFixture(t)
			f.add(t, "third-account")
			if status, body := f.post(t, "one", codexChatTurn(0)); status != 200 {
				t.Fatalf("first turn: %d %s", status, body)
			}
			f.change(t, "wire-account", func(account *domain.Account) { account.Status = domain.AccountPaused })
			f.exhaust("backup-account")
			status, body := send(f, append([]string{`{"type":"future_item","payload":"kept"}`}, codexChat...)...)
			f.wantPortable(t, status, body)
			f.wantCalls(t, "wire-account", "backup-account", "third-account")
		})
	}
}

// A file that the user adds after the move belongs to the new account.
func TestChatOfAGoneAccountTakesNewFiles(t *testing.T) {
	file := `{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file-%s"}]}`
	for name, send := range map[string]func(*audioFixture, string) (int, string){
		"turn": func(f *audioFixture, id string) (int, string) {
			return f.post(t, "one", audioRequest(plainMessage, fmt.Sprintf(file, id)))
		},
		"compaction": func(f *audioFixture, id string) (int, string) {
			return f.compaction(t, "one", "", plainMessage, fmt.Sprintf(file, id))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAudioFixture(t)
			if status, body := f.post(t, "one", audioRequest(plainMessage)); status != 200 {
				t.Fatalf("first turn: %d %s", status, body)
			}
			for id, account := range map[string]string{"old": "wire-account", "new": "backup-account"} {
				if err := f.store.SaveCodexResourceOwner(t.Context(), application.CodexResourceOwner{ResourceType: application.CodexResourceFile, ResourceID: "file-" + id,
					KeyID: "wire-key", AccountID: account, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
			}
			f.change(t, "wire-account", func(account *domain.Account) { account.Status = domain.AccountPaused })
			if status, body := send(f, "old"); status != 409 || !strings.Contains(body, "previous_response_owner_unavailable") {
				t.Fatalf("file of the gone account: %d %s", status, body)
			}
			if status, body := send(f, "new"); status != 200 {
				t.Fatalf("file of the new account: %d %s", status, body)
			}
			f.wantCalls(t, "wire-account", "backup-account")
		})
	}
}

// planCatalog serves a model and a tier only on some accounts.
type planCatalog struct{ model, tier, account string }

func (c planCatalog) FilterAccounts(s application.ModelCatalogSelection) application.ModelCatalogSelectionResult {
	result := application.ModelCatalogSelectionResult{EffectiveTier: s.ServiceTier}
	for _, candidate := range s.Candidates {
		if candidate.ID == c.account || s.Model != c.model && (c.tier == "" || s.ServiceTier != c.tier) {
			result.Candidates = append(result.Candidates, candidate)
		}
	}
	return result
}

// The plan of the account ends, or the user picks what it does not include:
// the chat goes on where the model is served (R10).
func TestChatMovesToAnAccountThatServesItsModel(t *testing.T) {
	const model = "gpt-6-luna"
	for name, test := range map[string]struct {
		catalog planCatalog
		change  func(string) string
	}{
		"downgraded plan": {planCatalog{model: model, account: "backup-account"}, func(body string) string { return body }},
		"another model": {planCatalog{model: "gpt-6-sol", account: "backup-account"}, func(body string) string {
			return strings.Replace(body, model, "gpt-6-sol", 1)
		}},
		"fast tier": {planCatalog{tier: "priority", account: "backup-account"}, func(body string) string {
			return strings.Replace(body, `"model"`, `"service_tier":"priority","model"`, 1)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			start := func() *audioFixture {
				f := newAudioFixture(t)
				if status, body := f.post(t, "one", codexChatTurn(0)); status != 200 {
					t.Fatalf("first turn: %d %s", status, body)
				}
				f.proxy.Catalog, f.operations.Catalog = test.catalog, test.catalog
				return f
			}
			f := start()
			if status, body := f.post(t, "one", test.change(`{"model":"gpt-6-luna","stream":true,"previous_response_id":"resp_1","input":[`+goOnMessage+`]}`)); status != 409 || !strings.Contains(body, "previous_response_not_found") {
				t.Fatalf("named response: %d %s", status, body)
			}
			status, body := f.post(t, "one", test.change(codexChatTurn(1)))
			f.wantPortable(t, status, body)
			if status, body := f.post(t, "one", test.change(codexChatTurn(2))); status != 200 {
				t.Fatalf("next turn: %d %s", status, body)
			}
			f.wantCalls(t, "wire-account", "backup-account", "backup-account")
			f = start()
			status, body = liteHTTPPost(t, f.compact.URL+"/backend-api/codex/responses/compact", strings.Replace(test.change(codexChatTurn(1)), `"stream":true,`, "", 1), map[string][]string{"Session_id": {"one"}, "Thread-Id": {"one"}})
			f.wantPortable(t, status, body)
			f.wantCalls(t, "wire-account", "backup-account")
		})
	}
}

// Credits end the block before the window does (R11).
func TestQuotaMarkEndsWithPurchasedCredits(t *testing.T) {
	f := newAudioFixture(t)
	f.change(t, "backup-account", func(account *domain.Account) { account.Status = domain.AccountPaused })
	if status, body := f.post(t, "one", codexChatTurn(0)); status != 200 {
		t.Fatalf("first turn: %d %s", status, body)
	}
	f.exhaust("wire-account")
	if status, body := f.post(t, "one", codexChatTurn(1)); status == 200 {
		t.Fatalf("exhausted account: %d %s", status, body)
	}
	f.set(func() { delete(f.exhausted, "wire-account") })
	has, balance, now := true, 50.0, time.Now().Add(time.Second)
	reset := now.Add(time.Hour)
	if err := f.store.SaveAccountUsageSnapshot(t.Context(), domain.AccountUsageSnapshot{AccountID: "wire-account", ObservedAt: now,
		Quotas:  []domain.AccountQuota{{AccountID: "wire-account", Window: "primary", UsedPercent: 100, ResetAt: &reset, ObservedAt: now}},
		Credits: &domain.AccountCreditStatus{AccountID: "wire-account", Has: &has, Balance: &balance, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if status, body := f.post(t, "one", codexChatTurn(1)); status != 200 {
		t.Fatalf("account with credits: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "wire-account", "wire-account")
}

// Two sockets of one chat get different turn states from the proxy. A move on
// one of them must not refuse the other (R8, R9).
func TestSecondSocketFollowsAMovedChat(t *testing.T) {
	for name, lose := range map[string]func(*audioFixture){
		"gone account": func(f *audioFixture) {
			f.change(t, "wire-account", func(account *domain.Account) { account.Status = domain.AccountPaused })
		},
		"exhausted account": func(f *audioFixture) { f.exhaust("wire-account") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAudioFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			headers := map[string][]string{"Authorization": {"Bearer synthetic-key"}, "Session_id": {"one"}, "Thread-Id": {"one"}, "User-Agent": {"another-client"}}
			first := wsTurn(t, ctx, capabilitySocket(t, f.server.URL, headers))
			second := wsTurn(t, ctx, capabilitySocket(t, f.server.URL, headers))
			create := func(turns int) string {
				return strings.Replace(codexChatTurn(turns), `{"model"`, `{"type":"response.create","model"`, 1)
			}
			first(create(0))
			second(create(1))
			lose(f)
			for turns, turn := range []func(string) string{second, first} {
				if got := turn(create(turns + 2)); !strings.Contains(got, "response.completed") {
					t.Fatalf("turn after the move: %s", got)
				}
			}
			if calls := f.calls(); calls[len(calls)-1] != "backup-account" || calls[len(calls)-2] != "backup-account" {
				t.Fatalf("calls: %v", calls)
			}
		})
	}
}
