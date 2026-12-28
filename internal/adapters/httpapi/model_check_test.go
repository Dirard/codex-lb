package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

// newSubstituteFixture has two accounts: "wire-account", which the routing
// policy prefers, gets a weaker model, and "backup-account" the real one.
func newSubstituteFixture(t *testing.T) *audioFixture {
	t.Helper()
	return newTimedSubstituteFixture(t, 0)
}

func newTimedSubstituteFixture(t *testing.T, timeout time.Duration) *audioFixture {
	t.Helper()
	f := newTimedAudioFixture(t, timeout)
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

func (f *audioFixture) limitStreams(t *testing.T, limit int) {
	t.Helper()
	settings, err := f.store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	settings.ProxyAccountStreamLimitOverride = &limit
	if err := f.store.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
}

// holdChats keeps new Astra chats running until the test ends.
func (f *audioFixture) holdChats(t *testing.T, chats int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	t.Cleanup(func() { close(f.hold) })
	for range chats {
		before := len(f.calls())
		interruptWrite(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"),
			`{"type":"response.create","model":"gpt-6.3-astra","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"HOLD ANYWHERE"}]}]}`)
		for deadline := time.Now().Add(5 * time.Second); len(f.calls()) == before; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the chat did not start")
			}
		}
	}
}

// use records how much of the account's 5-hour window is used.
func (f *audioFixture) use(t *testing.T, account string, percent float64) {
	t.Helper()
	reset, minutes := time.Now().Add(time.Hour), 300
	if err := f.store.SaveAccountQuota(t.Context(), domain.AccountQuota{AccountID: account, Window: "primary", UsedPercent: percent, ResetAt: &reset, WindowMinutes: &minutes, ObservedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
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

// ChatGPT serves audio by the real model, so a chat with audio in its history
// says nothing, not even when only the provider knows that history (R1).
func TestAudioInTheHistoryIsNoEvidence(t *testing.T) {
	for name, hidden := range map[string]bool{"stored history": false, "history only at the provider": true} {
		t.Run(name, func(t *testing.T) {
			f := newSubstituteFixture(t)
			f.observe(t, "backup-account", "gpt-6.3-astra", 1)
			f.observe(t, "wire-account", "gpt-6.3-astra", 0.98)
			if err := f.store.UpdateAccountStickyOnly(t.Context(), "wire-account", true); err != nil {
				t.Fatal(err) // Keeps the chat there.
			}
			f.set(func() { f.topP["wire-account"] = 1; f.refuse["backup-account"] = true })
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
			turn(`{"type":"response.create","model":"gpt-6.3-astra","input":[` + heardMessage + `]}`)
			calls := f.calls()
			response := fmt.Sprintf("resp_%d", len(calls))
			if calls[len(calls)-1] != "wire-account" {
				t.Fatalf("the recording went to %v", calls)
			}
			if hidden {
				f.evict(t, response)
			}
			next := turn(`{"type":"response.create","model":"gpt-6.3-astra","previous_response_id":"` + response + `","input":[` + goOnMessage + `]}`)
			if calls = f.calls(); calls[len(calls)-1] != "wire-account" || !strings.Contains(next, "response.completed") {
				t.Fatalf("the next turn went to %v: %s", calls, next)
			}
			if f.identity(t, "wire-account", "gpt-6.3-astra") != domain.ModelSubstituted {
				t.Fatal("an answer to a chat with audio cleared the verdict")
			}
		})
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
	// A better model is no reason for an outage: after a failed move the owner answers.
	t.Run("the other account fails", func(t *testing.T) {
		f := newSubstituteFixture(t)
		f.turn(t, "one", astra(audioRequest(plainMessage)))
		f.turn(t, "two", astra(audioRequest(plainMessage)))
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		f.set(func() { f.overloaded = "backup-account" })
		next := astra(audioRequest(plainMessage, answerMessage(1), goOnMessage))
		if status, body := f.post(t, "one", next); status == 200 {
			t.Fatalf("the overloaded account answered: %s", body)
		}
		for _, thread := range []string{"one", "two"} {
			if account := f.turn(t, thread, next); account != "wire-account" {
				t.Fatalf("%s was answered by %s", thread, account)
			}
		}
		f.wantCalls(t, "wire-account", "wire-account", "backup-account", "wire-account", "wire-account")
	})
	t.Run("the other account stays silent", func(t *testing.T) {
		f := newTimedSubstituteFixture(t, time.Second)
		t.Cleanup(func() { close(f.hold) })
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
		turn(`{"type":"response.create","model":"gpt-6.3-astra","input":[` + plainMessage + `]}`)
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		next := `{"type":"response.create","model":"gpt-6.3-astra","previous_response_id":"resp_1","input":[` + strings.Replace(goOnMessage, "go on", "HOLD", 1) + `]}`
		if got := turn(next); !strings.Contains(got, `"type":"error"`) {
			t.Fatalf("the silent account answered: %s", got)
		}
		if got := turn(next); !strings.Contains(got, "resp_3") {
			t.Fatalf("the retry: %s", got)
		}
		f.wantCalls(t, "wire-account", "backup-account", "wire-account")
	})
	t.Run("both other accounts fail", func(t *testing.T) {
		f := newSubstituteFixture(t)
		f.add(t, "third-account")
		f.turn(t, "one", astra(audioRequest(plainMessage)))
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		f.observe(t, "third-account", "gpt-6.3-astra", 1)
		f.exhaust("backup-account")
		f.set(func() { f.overloaded = "third-account" })
		next := astra(audioRequest(plainMessage, answerMessage(1), goOnMessage))
		if status, body := f.post(t, "one", next); status == 200 {
			t.Fatalf("the overloaded account answered: %s", body)
		}
		if account := f.turn(t, "one", next); account != "wire-account" {
			t.Fatalf("the retry was answered by %s", account)
		}
		f.wantCalls(t, "wire-account", "backup-account", "third-account", "wire-account")
	})
	t.Run("the retry does not try the next account", func(t *testing.T) {
		f := newSubstituteFixture(t)
		f.add(t, "third-account")
		f.turn(t, "one", astra(audioRequest(plainMessage)))
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		f.observe(t, "third-account", "gpt-6.3-astra", 1)
		f.set(func() { f.overloaded = "backup-account" })
		next := astra(audioRequest(plainMessage, answerMessage(1), goOnMessage))
		if status, body := f.post(t, "one", next); status == 200 {
			t.Fatalf("the overloaded account answered: %s", body)
		}
		if account := f.turn(t, "one", next); account != "wire-account" {
			t.Fatalf("the retry was answered by %s", account)
		}
	})
	t.Run("the value changes back and forth", func(t *testing.T) {
		f := newSubstituteFixture(t)
		current := f.turn(t, "one", astra(audioRequest(plainMessage)))
		moves := 0
		for range 5 {
			other := map[string]string{"wire-account": "backup-account", "backup-account": "wire-account"}[current]
			f.set(func() { f.topP[current], f.topP[other] = 0.98, 1 })
			f.observe(t, current, "gpt-6.3-astra", 0.98)
			f.observe(t, other, "gpt-6.3-astra", 1)
			account := f.turn(t, "one", astra(audioRequest(plainMessage, answerMessage(1), goOnMessage)))
			if account != current {
				current, moves = account, moves+1
			}
		}
		if moves != 1 {
			t.Fatalf("the chat moved %d times: %v", moves, f.calls())
		}
	})
	// The owner has only its recovery reserve free, which new work may not use.
	for _, refused := range []string{"quota", "audio"} {
		t.Run("a busy owner takes the turn back after a refusal of "+refused, func(t *testing.T) {
			f := newSubstituteFixture(t)
			f.limitStreams(t, 2)
			f.turn(t, "one", astra(audioRequest(heardMessage)))
			f.holdChats(t, 1)
			f.observe(t, "wire-account", "gpt-6.3-astra", 0.98)
			f.observe(t, "backup-account", "gpt-6.3-astra", 1)
			if refused == "quota" {
				f.exhaust("backup-account")
			} else {
				f.set(func() { f.refuse["backup-account"] = true })
			}
			if account := f.turn(t, "one", astra(audioRequest(heardMessage, answerMessage(1), goOnMessage))); account != "wire-account" {
				t.Fatalf("answered by %s", account)
			}
			f.wantCalls(t, "wire-account", "wire-account", "backup-account", "wire-account")
		})
	}
	// The owner accepts audio, the other account does not: the chat goes back
	// once and then continues as before.
	t.Run("the other account refuses audio", func(t *testing.T) {
		f := newSubstituteFixture(t)
		f.set(func() { f.refuse["backup-account"] = true })
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
		turn(`{"type":"response.create","model":"gpt-6.3-astra","input":[` + heardMessage + `]}`)
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		f.observe(t, "wire-account", "gpt-6.3-astra", 0.98)
		previous := "resp_1"
		for range 3 {
			turn(`{"type":"response.create","model":"gpt-6.3-astra","previous_response_id":"` + previous + `","input":[` + goOnMessage + `]}`)
			previous = fmt.Sprintf("resp_%d", len(f.calls()))
		}
		f.wantCalls(t, "wire-account", "backup-account", "wire-account", "wire-account", "wire-account")
		for i, body := range f.bodies[3:] {
			if !strings.Contains(body, "previous_response_id") || strings.Contains(body, "input_audio") {
				t.Fatalf("turn %d repeats the conversation: %s", i+3, body)
			}
		}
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
		"the other account is sticky-only": {next, func(t *testing.T, f *audioFixture) {
			if err := f.store.UpdateAccountStickyOnly(t.Context(), "backup-account", true); err != nil {
				t.Fatal(err)
			}
		}},
		// It would not get the chat back after a refusal of the other account.
		"the owner's quota seems used up": {next, func(t *testing.T, f *audioFixture) { f.use(t, "wire-account", 100) }},
		"stored item":                     {astra(audioRequest(plainMessage, `{"type":"item_reference","id":"msg_1"}`, goOnMessage)), nil},
		"no history":                      {named, func(t *testing.T, f *audioFixture) { f.evict(t, "resp_1") }},
		"unknown account": {next, func(t *testing.T, f *audioFixture) {
			saveAccount(t, f, "backup-account", func(a *domain.Account) { a.Status = domain.AccountPaused })
		}},
		"almost no quota": {next, func(t *testing.T, f *audioFixture) { f.use(t, "backup-account", 97) }},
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
		f.limitStreams(t, 1)
		f.turn(t, "one", astra(audioRequest(plainMessage)))
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		f.holdChats(t, 1)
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
	t.Run("every account is busy", func(t *testing.T) {
		f := newSubstituteFixture(t)
		f.limitStreams(t, 1)
		f.turn(t, "one", astra(audioRequest(plainMessage)))
		f.observe(t, "backup-account", "gpt-6.3-astra", 1)
		f.holdChats(t, 2)
		started := time.Now()
		status, body := f.post(t, "one", next)
		if waited := time.Since(started); status != 429 || waited >= 2*fixtureQueueTimeout {
			t.Fatalf("%d after %s: %s", status, waited, body)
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

// A paused account shows which models it gets although it has no traffic, and
// stays paused (R9).
func TestPausedAccountIsAskedAboutItsModels(t *testing.T) {
	f := newSubstituteFixture(t)
	models := []string{"gpt-6.2-sol", "gpt-6.3-astra"}
	answered := time.Now().Add(-25 * time.Hour)
	for account, topP := range map[string]float64{"wire-account": 0.98, "backup-account": 1} {
		for _, model := range models {
			if err := f.store.RecordModelObservation(t.Context(), domain.ModelObservation{AccountID: account, Model: model, TopP: topP, SentAt: answered}); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.change(t, "wire-account", func(a *domain.Account) { a.Status = domain.AccountPaused })
	warmups := application.NewWarmupService(f.store, f.adapter, f.store, f.proxy, nil, time.Now)
	warmups.ResolvePrice = f.proxy.ResolvePrice
	warmups.ConfigureAccountAdmission(f.proxy)
	warmups.Observe = f.store.RecordModelObservation
	// check runs the job once, as after a restart, when later has passed.
	check := func(later time.Duration, requests int, want domain.ModelIdentity) {
		t.Helper()
		before := len(f.calls())
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		application.NewModelRecheckService(f.store, warmups, func() time.Time { return time.Now().Add(later) }).Run(ctx,
			application.BackgroundSchedule{Report: func(_ string, _ time.Duration, err error) {
				if err != nil {
					t.Error(err)
				}
				cancel()
			}})
		if got := f.calls()[before:]; len(got) != requests || slices.Contains(got, "backup-account") {
			t.Fatalf("asked %v, want %d requests to the paused account", got, requests)
		}
		for _, model := range models {
			if got := f.identity(t, "wire-account", model); got != want {
				t.Errorf("%s: identity %d, want %d", model, got, want)
			}
		}
		if account, err := f.store.GetAccount(t.Context(), "wire-account"); err != nil || account.Status != domain.AccountPaused {
			t.Fatalf("status %s: %v", account.Status, err)
		}
	}
	if got := f.identity(t, "wire-account", models[0]); got != domain.ModelUnknown {
		t.Fatalf("identity %d after a day without an answer", got)
	}
	check(0, 2, domain.ModelSubstituted)
	for i, model := range models {
		if body := f.bodies[i]; !strings.Contains(body, `"model":"`+model+`"`) || !strings.Contains(body, `"effort":"low"`) {
			t.Errorf("request %d: %s", i, body)
		}
	}
	check(0, 0, domain.ModelSubstituted)
	f.set(func() { f.topP["wire-account"] = 1 })
	check(3*time.Hour, 2, domain.ModelGenuine)
	check(3*time.Hour, 2, domain.ModelGenuine)
	if account := f.turn(t, "one", astra(audioRequest(plainMessage))); account != "backup-account" {
		t.Fatalf("a chat went to %s", account)
	}
}
