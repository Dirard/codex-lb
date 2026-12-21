package httpapi_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/domain"
)

// codexChat is a conversation as Codex 0.177.3 sends it: tools in namespaces, a
// compacted past, messages between agents and settings inside the history.
var codexChat = []string{
	`{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"collaboration","description":"Agents","tools":[{"type":"function","name":"spawn_agent","description":"Spawn","strict":false,"defer_loading":true,"parameters":{"type":"object","properties":{"message":{"type":"string","encrypted":true}}}},{"type":"custom","name":"exec","description":"Run","format":{"type":"text"}}]}]}`,
	`{"type":"compaction","id":"cmp_1","encrypted_content":"compacted-past"}`,
	`{"type":"configuration_update","reasoning":{"effort":"high"}}`,
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"ask an agent"}],"internal_chat_message_metadata_passthrough":{"turn_id":"t1","create_time":1.5}}`,
	secretThought,
	`{"type":"function_call","id":"fc_1","call_id":"c1","namespace":"collaboration","name":"spawn_agent","arguments":"{\"message\":\"encrypted-task\"}","encrypted_function_args":["message"],"status":"completed","metadata":{"turn_id":"t1"}}`,
	`{"type":"function_call_output","id":"fco_1","call_id":"c1","output":[{"type":"input_text","text":"spawned"}]}`,
	`{"type":"agent_message","id":"amsg_1","author":"/root/helper","recipient":"/root","content":[{"type":"input_text","text":"Payload:"},{"type":"encrypted_content","encrypted_content":"encrypted-report"}]}`,
	`{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"weather"}}`,
}

var portableParts = []string{"defer_loading", "compacted-past", "configuration_update", "ask an agent", "encrypted-task", "encrypted_function_args", "spawned", "/root/helper", "encrypted-report", "weather"}

func (f *audioFixture) wantPortable(t *testing.T, status int, body string) {
	t.Helper()
	input := f.lastInput()
	if status != 200 || strings.Contains(input, "secret-reasoning") || strings.Contains(input, "amsg_1") {
		t.Fatalf("moved chat: %d %s\nupstream input: %s", status, body, input)
	}
	for _, part := range portableParts {
		if strings.Count(input, part) != 1 {
			t.Fatalf("the moved chat has %q %d times: %s", part, strings.Count(input, part), input)
		}
	}
}

func (f *audioFixture) exhaust(account string) { f.set(func() { f.exhausted[account] = true }) }

// evict drops the stored history of a response, as the retention bounds do for
// a history that is too large to store.
func (f *audioFixture) evict(t *testing.T, responseID string) {
	t.Helper()
	ctx := context.Background()
	owner, err := f.store.GetContinuation(ctx, "wire-key", responseID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	owner.ContextEncrypted = nil
	if err := f.store.SaveContinuation(ctx, owner, domain.ContinuationBounds{MaxRecords: 10, MaxContextBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
}

// On 2026-12-17 every current Codex chat of an exhausted account stopped with
// quota_failover_requires_context (specs/chat-account-continuity.md R1, R2).
func TestCodexChatMovesWhenItsAccountIsOutOfQuota(t *testing.T) {
	t.Run("complete request", func(t *testing.T) {
		f := newAudioFixture(t)
		if status, body := f.post(t, "one", audioRequest(codexChat...)); status != 200 {
			t.Fatalf("first turn: %d %s", status, body)
		}
		f.exhaust("wire-account")
		chat := append(append([]string{}, codexChat...), answerMessage(1), goOnMessage)
		status, body := f.post(t, "one", audioRequest(chat...))
		f.wantPortable(t, status, body)
		if status, body := f.post(t, "one", audioRequest(append(chat, answerMessage(3), goOnMessage)...)); status != 200 {
			t.Fatalf("next turn: %d %s", status, body)
		}
		f.wantCalls(t, "wire-account", "wire-account", "backup-account", "backup-account")
	})
	t.Run("continuation", func(t *testing.T) {
		f := newAudioFixture(t)
		if status, body := f.post(t, "one", audioRequest(codexChat...)); status != 200 {
			t.Fatalf("first turn: %d %s", status, body)
		}
		f.exhaust("wire-account")
		status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"previous_response_id":"resp_1","input":[`+goOnMessage+`]}`)
		f.wantPortable(t, status, body)
		f.wantCalls(t, "wire-account", "wire-account", "backup-account")
	})
	t.Run("compaction in the middle of a turn", func(t *testing.T) {
		f := newAudioFixture(t)
		if status, body := f.post(t, "one", audioRequest(codexChat...)); status != 200 {
			t.Fatalf("first turn: %d %s", status, body)
		}
		f.exhaust("wire-account")
		status, body := f.compaction(t, "one", "", append(append([]string{}, codexChat...),
			`{"type":"custom_tool_call","call_id":"c2","name":"exec","input":"ls"}`, `{"type":"custom_tool_call_output","call_id":"c2","output":"files"}`)...)
		f.wantPortable(t, status, body)
		f.wantCalls(t, "wire-account", "wire-account", "backup-account")
	})
}

// A WebSocket turn sends only its tail. Without the stored history nobody but
// the client can complete it (R4).
func TestCodexResendsTheChatWhenItsHistoryIsGone(t *testing.T) {
	f := newAudioFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
	chat := strings.Join(codexChat, ",")
	turn(`{"type":"response.create","model":"gpt-6-luna","input":[` + chat + `]}`)
	f.evict(t, "resp_1")
	f.exhaust("wire-account")
	tail := `{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[` + goOnMessage + `]}`
	for range 2 { // Before and after the record is marked.
		if got := turn(tail); !strings.Contains(got, "previous_response_not_found") {
			t.Fatalf("the client was not asked for the chat: %s", got)
		}
	}
	got := turn(`{"type":"response.create","model":"gpt-6-luna","input":[` + chat + `,` + answerMessage(1) + `,` + goOnMessage + `]}`)
	if !strings.Contains(got, "resp_4") {
		t.Fatalf("complete chat: %s", got)
	}
	f.wantPortable(t, 200, got)
	f.wantCalls(t, "wire-account", "wire-account", "wire-account", "backup-account")
}

// An answer once bound to its account does not bind a later complete request
// that no longer refers to it (R3).
func TestABoundAnswerDoesNotBindTheWholeChat(t *testing.T) {
	const bound = `{"type":"item_reference","id":"opaque"}`
	f := newAudioFixture(t)
	next := func(previous string) (int, string) {
		return f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"previous_response_id":"`+previous+`","input":[`+goOnMessage+`]}`)
	}
	if status, body := f.post(t, "one", audioRequest(bound, plainMessage)); status != 200 {
		t.Fatalf("bound turn: %d %s", status, body)
	}
	if status, body := f.post(t, "one", audioRequest(plainMessage, answerMessage(1), goOnMessage)); status != 200 {
		t.Fatalf("complete turn: %d %s", status, body)
	}
	f.exhaust("wire-account")
	if status, body := next("resp_1"); status != 409 || !strings.Contains(body, "quota_failover_requires_context") {
		t.Fatalf("bound answer: %d %s", status, body)
	}
	if status, body := next("resp_2"); status != 200 {
		t.Fatalf("free answer: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "wire-account", "wire-account", "wire-account", "backup-account")
}
