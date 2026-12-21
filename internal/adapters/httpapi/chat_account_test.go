package httpapi_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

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
