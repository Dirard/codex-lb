package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

// newSubstituteFixture has two accounts: "wire-account", which the routing
// policy prefers, gets a weaker model, and "backup-account" the real one.
func newSubstituteFixture(t *testing.T) *audioFixture {
	t.Helper()
	f := newAudioFixture(t)
	f.set(func() {
		f.refuse = map[string]bool{}
		f.topP = map[string]float64{"wire-account": 0.98, "backup-account": 1}
	})
	// The built-in table does not price the model; operators do.
	_, price, err := pricing.LookupCodex("gpt-6-luna")
	if err != nil {
		t.Fatal(err)
	}
	f.proxy.ResolvePrice = func(context.Context, domain.Account, string) (pricing.Price, error) { return price, nil }
	f.operations.ConfigurePrice(f.proxy.ResolvePrice)
	return f
}

func astra(body string) string {
	return strings.Replace(body, `"model":"gpt-6-luna"`, `"model":"gpt-6.3-astra"`, 1)
}

// observe records what an earlier answer of the account showed.
func (f *audioFixture) observe(t *testing.T, account, model string, topP float64) {
	t.Helper()
	if err := f.store.RecordModelObservation(t.Context(), domain.ModelObservation{AccountID: account, Model: model, TopP: topP, SentAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func (f *audioFixture) identity(t *testing.T, account, model string) domain.ModelIdentity {
	t.Helper()
	checks, err := f.store.ModelChecks(t.Context(), model)
	if err != nil {
		t.Fatal(err)
	}
	return checks.Identity(account, 0, model, time.Now())
}

func (f *audioFixture) turn(t *testing.T, thread, body string) string {
	t.Helper()
	status, answer := f.post(t, thread, body)
	if status != 200 {
		t.Fatalf("%s: %d %s", thread, status, answer)
	}
	calls := f.calls()
	return calls[len(calls)-1]
}

// New Astra chats go to the account with the real model against the routing
// policy; other models and a disabled option are not steered (R1, R3, R4).
func TestNewAstraChatsAvoidASubstitutedModel(t *testing.T) {
	f := newSubstituteFixture(t)
	chat := astra(audioRequest(plainMessage))
	if account := f.turn(t, "first", chat); account != "wire-account" {
		t.Fatalf("a chat without any evidence went to %s", account)
	}
	if account := f.turn(t, "second", chat); account != "wire-account" || f.identity(t, "wire-account", "gpt-6.3-astra") != domain.ModelUnknown {
		t.Fatalf("a reduced value alone accused the account: %s", account)
	}
	f.observe(t, "backup-account", "gpt-6.3-astra", 1)
	if f.identity(t, "wire-account", "gpt-6.3-astra") != domain.ModelSubstituted {
		t.Fatal("the answers did not show the substitute")
	}
	if account := f.turn(t, "third", chat); account != "backup-account" {
		t.Fatalf("a new Astra chat went to %s", account)
	}
	if status, body := liteHTTPPost(t, f.compact.URL+"/backend-api/codex/responses/compact", astra(`{"model":"gpt-6-luna","input":[`+plainMessage+`]}`), http.Header{}); status != 200 {
		t.Fatalf("compaction: %d %s", status, body)
	}
	if calls := f.calls(); calls[len(calls)-1] != "backup-account" {
		t.Fatalf("a compaction of a new chat went to %v", calls)
	}
	f.observe(t, "backup-account", "gpt-6.2-sol", 1)
	for _, thread := range []string{"fourth", "fifth"} {
		if account := f.turn(t, thread, strings.Replace(chat, "gpt-6.3-astra", "gpt-6.2-sol", 1)); account != "wire-account" {
			t.Fatalf("a Sol chat was steered to %s", account)
		}
	}
	if f.identity(t, "wire-account", "gpt-6.2-sol") != domain.ModelSubstituted {
		t.Fatal("the substitute of another model is not reported")
	}
	settings, err := f.store.LoadSettings(t.Context())
	if err != nil || !settings.AvoidSubstitutedModels {
		t.Fatalf("the option is not on by default: %v", err)
	}
	settings.AvoidSubstitutedModels = false
	if err := f.store.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	if account := f.turn(t, "sixth", chat); account != "wire-account" {
		t.Fatalf("a chat was steered with the option off: %s", account)
	}
	if account := f.turn(t, "sixth", astra(audioRequest(plainMessage, answerMessage(8), goOnMessage))); account != "wire-account" {
		t.Fatalf("a chat was moved with the option off: %s", account)
	}
	settings, _ = f.store.LoadSettings(t.Context())
	settings.AvoidSubstitutedModels = true
	if err := f.store.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	// Nobody has the real model any more: the usual choice serves the chat.
	f.observe(t, "backup-account", "gpt-6.3-astra", 0.98)
	if account := f.turn(t, "seventh", chat); account != "wire-account" {
		t.Fatalf("with only substitutes the chat went to %s", account)
	}
	// OpenAI restores the model.
	f.observe(t, "backup-account", "gpt-6.3-astra", 1)
	f.observe(t, "wire-account", "gpt-6.3-astra", 1)
	if account := f.turn(t, "eighth", chat); account != "wire-account" {
		t.Fatalf("a restored account is still avoided: %s", account)
	}
}

// The value is read from either event, over every transport, and only from
// answers that speak for text (R1).
func TestAnswersShowWhichModelTheyCameFrom(t *testing.T) {
	value := func(t *testing.T, f *audioFixture) float64 {
		t.Helper()
		checks, err := f.store.ModelChecks(t.Context(), "gpt-6.3-astra")
		if err != nil || len(checks) > 1 {
			t.Fatalf("%+v %v", checks, err)
		}
		if len(checks) == 0 {
			return 0
		}
		return checks[0].TopP
	}
	chat := astra(audioRequest(plainMessage))
	for _, late := range []bool{false, true} {
		f := newSubstituteFixture(t)
		f.set(func() { f.lateTopP = late })
		f.turn(t, "one", chat)
		if got := value(t, f); got != 0.98 {
			t.Fatalf("SSE, late %t: %g", late, got)
		}
		f = newSubstituteFixture(t)
		f.set(func() { f.lateTopP = late })
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))(
			`{"type":"response.create","model":"gpt-6.3-astra","input":[` + plainMessage + `]}`)
		if got := value(t, f); got != 0.98 || f.uplinks[0] != "websocket" {
			t.Fatalf("WebSocket, late %t: %g over %v", late, got, f.uplinks)
		}
	}
	f := newSubstituteFixture(t)
	f.turn(t, "one", strings.Replace(chat, `"stream":true`, `"stream":false`, 1))
	if got := value(t, f); got != 0.98 {
		t.Fatalf("without streaming: %g", got)
	}
	for name, body := range map[string]string{
		"audio":                 astra(audioTurn),
		"the client's sampling": strings.Replace(chat, `{`, `{"top_p":0.98,`, 1),
	} {
		f := newSubstituteFixture(t)
		f.turn(t, "one", body)
		if got := value(t, f); got != 0 {
			t.Fatalf("%s counted: %g", name, got)
		}
	}
	f = newSubstituteFixture(t)
	f.set(func() { f.breaking = true })
	f.post(t, "one", chat)
	if got := value(t, f); got != 0 {
		t.Fatalf("a failed answer counted: %g", got)
	}
}

// A chat on an account with a substitute goes on where the real model is, with
// its whole history and without the former reasoning, and stays there (R5).
func TestAstraChatLeavesASubstitutedModel(t *testing.T) {
	t.Run("complete requests", func(t *testing.T) {
		f := newSubstituteFixture(t)
		if account := f.turn(t, "one", astra(audioRequest(codexChat...))); account != "wire-account" {
			t.Fatalf("first turn: %s", account)
		}
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		chat := append(append([]string{}, codexChat...), answerMessage(1), goOnMessage)
		status, body := f.post(t, "one", astra(audioRequest(chat...)))
		f.wantPortable(t, status, body)
		f.turn(t, "one", astra(audioRequest(append(chat, answerMessage(2), goOnMessage)...)))
		f.wantCalls(t, "wire-account", "backup-account", "backup-account")
		f.refusalsRecorded(t, 0)
	})
	t.Run("continuations", func(t *testing.T) {
		f := newSubstituteFixture(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
		turn(`{"type":"response.create","model":"gpt-6.3-astra","input":[` + strings.Join(codexChat, ",") + `]}`)
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		got := turn(`{"type":"response.create","model":"gpt-6.3-astra","previous_response_id":"resp_1","input":[` + goOnMessage + `]}`)
		if !strings.Contains(got, "resp_2") {
			t.Fatalf("moved turn: %s", got)
		}
		f.wantPortable(t, 200, got)
		if input := f.lastInput(); strings.Count(input, "answer 1") != 1 || strings.Contains(f.bodies[1], "previous_response_id") {
			t.Fatalf("moved turn upstream: %s", f.bodies[1])
		}
		if got := turn(`{"type":"response.create","model":"gpt-6.3-astra","previous_response_id":"resp_2","input":[` + goOnMessage + `]}`); !strings.Contains(got, "resp_3") {
			t.Fatalf("next turn: %s", got)
		}
		if !strings.Contains(f.bodies[2], `"previous_response_id":"resp_2"`) || strings.Contains(f.bodies[2], "ask an agent") {
			t.Fatalf("the moved chat is not continued: %s", f.bodies[2])
		}
		f.wantCalls(t, "wire-account", "backup-account", "backup-account")
	})
	t.Run("the other account is out of quota", func(t *testing.T) {
		f := newSubstituteFixture(t)
		f.turn(t, "one", astra(audioRequest(plainMessage)))
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		f.exhaust("backup-account")
		if account := f.turn(t, "one", astra(audioRequest(plainMessage, answerMessage(1), goOnMessage))); account != "wire-account" {
			t.Fatalf("answered by %s", account)
		}
		f.wantCalls(t, "wire-account", "backup-account", "wire-account")
	})
}

// Whatever keeps a chat on its account, the turn is answered there at once (R6).
func TestAstraChatThatCannotMoveStays(t *testing.T) {
	next := astra(audioRequest(plainMessage, answerMessage(1), goOnMessage))
	named := `{"model":"gpt-6.3-astra","stream":true,"previous_response_id":"resp_1","input":[` + goOnMessage + `]}`
	saveAccount := func(t *testing.T, f *audioFixture, id string, change func(*domain.Account)) {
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
	for name, tc := range map[string]struct {
		body    string
		prepare func(*testing.T, *audioFixture)
	}{
		"sticky-only account": {next, func(t *testing.T, f *audioFixture) {
			if err := f.store.UpdateAccountStickyOnly(t.Context(), "wire-account", true); err != nil {
				t.Fatal(err)
			}
		}},
		"stored item": {astra(audioRequest(plainMessage, `{"type":"item_reference","id":"msg_1"}`, goOnMessage)), nil},
		"no history":  {named, func(t *testing.T, f *audioFixture) { f.evict(t, "resp_1") }},
		"unknown account": {next, func(t *testing.T, f *audioFixture) {
			saveAccount(t, f, "backup-account", func(a *domain.Account) { a.Status = domain.AccountPaused })
		}},
		"almost no quota": {next, func(t *testing.T, f *audioFixture) {
			reset, minutes := time.Now().Add(time.Hour), 300
			if err := f.store.SaveAccountQuota(t.Context(), domain.AccountQuota{AccountID: "backup-account", Window: "primary", UsedPercent: 97, ResetAt: &reset, WindowMinutes: &minutes, ObservedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSubstituteFixture(t)
			f.turn(t, "one", astra(audioRequest(plainMessage)))
			f.observe(t, "backup-account", "gpt-6.3-astra", 1)
			if tc.prepare != nil {
				tc.prepare(t, f)
			}
			if account := f.turn(t, "one", tc.body); account != "wire-account" {
				t.Fatalf("the chat moved to %s", account)
			}
			f.wantCalls(t, "wire-account", "wire-account")
		})
	}
	t.Run("never seen account", func(t *testing.T) {
		f := newSubstituteFixture(t)
		f.add(t, "real-account")
		f.turn(t, "one", astra(audioRequest(plainMessage)))
		f.observe(t, "real-account", "gpt-6.3-astra", 1)
		saveAccount(t, f, "real-account", func(a *domain.Account) { a.Status = domain.AccountPaused })
		if account := f.turn(t, "one", next); account != "wire-account" {
			t.Fatalf("the chat moved to %s without evidence", account)
		}
		if account := f.turn(t, "two", next); account != "backup-account" {
			t.Fatalf("a new chat went to %s", account)
		}
	})
	t.Run("busy account", func(t *testing.T) {
		f := newSubstituteFixture(t)
		settings, err := f.store.LoadSettings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		one := 1
		settings.ProxyAccountStreamLimitOverride = &one
		if err := f.store.SaveSettings(t.Context(), settings); err != nil {
			t.Fatal(err)
		}
		f.turn(t, "one", astra(audioRequest(plainMessage)))
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		held := interruptConnection(t, ctx, f.server, "/backend-api/codex/responses")
		interruptWrite(t, ctx, held, `{"type":"response.create","model":"gpt-6.3-astra","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"HOLD"}]}]}`)
		for deadline := time.Now().Add(5 * time.Second); len(f.calls()) < 2 && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		defer close(f.hold)
		started := time.Now()
		if account := f.turn(t, "one", next); account != "wire-account" {
			t.Fatalf("the chat went to %s", account)
		}
		if waited := time.Since(started); waited > 250*time.Millisecond {
			t.Fatalf("the turn waited %s for the busy account", waited)
		}
		if calls := f.calls(); !slices.Equal(calls, []string{"wire-account", "backup-account", "wire-account"}) {
			t.Fatalf("calls %v", calls)
		}
	})
	t.Run("compaction", func(t *testing.T) {
		f := newSubstituteFixture(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
		turn(`{"type":"response.create","model":"gpt-6.3-astra","input":[` + plainMessage + `]}`)
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		if got := turn(`{"type":"response.create","model":"gpt-6.3-astra","previous_response_id":"resp_1","input":[{"type":"compaction_trigger"}]}`); !strings.Contains(got, "resp_2") {
			t.Fatalf("compaction: %s", got)
		}
		f.wantCalls(t, "wire-account", "wire-account")
	})
}
