package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

func TestAudioRefusalsAreScopedAndNeverEmptyTheChoice(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	first, second := domain.Account{ID: "a"}, domain.Account{ID: "b"}
	var refusals accountRefusals
	choices := []accountCandidate{{account: first}, {account: second}}
	ids := func(model string, at time.Time) string {
		out := ""
		for _, choice := range refusals.accepting(choices, model, at, false) {
			out += choice.account.ID
		}
		return out
	}
	refusals.remember(first, "gpt-6.3-astra", now, audioRefusalTTL)
	if got := ids("gpt-6.3-astra", now); got != "b" {
		t.Fatalf("the refusing account stayed: %q", got)
	}
	if got := ids("gpt-6.2-sol", now); got != "ab" {
		t.Fatalf("another model was affected: %q", got)
	}
	if got := ids("gpt-6.3-astra", now.Add(audioRefusalTTL)); got != "ab" {
		t.Fatalf("an expired refusal still counts: %q", got)
	}
	renewed := first
	renewed.Generation++
	if got := refusals.accepting([]accountCandidate{{account: renewed}, {account: second}}, "gpt-6.3-astra", now, false); len(got) != 2 {
		t.Fatalf("a re-authorized account inherited the refusal: %+v", got)
	}
	refusals.remember(second, "gpt-6.3-astra", now, audioRefusalTTL)
	if got := ids("gpt-6.3-astra", now); got != "ab" {
		t.Fatalf("no account left to ask: %q", got)
	}
	if got := refusals.accepting(choices, "gpt-6.3-astra", now, true); len(got) != 0 {
		t.Fatalf("a strict choice kept refusing accounts: %+v", got)
	}
	refusals.forget(first, "gpt-6.3-astra")
	if got := ids("gpt-6.3-astra", now); got != "a" {
		t.Fatalf("an accepting account was not preferred: %q", got)
	}
}

func TestNewAudioIsOnlyInTheUnansweredLastUserMessage(t *testing.T) {
	const audio = `{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}`
	const heard, text = `{"role":"user","content":[` + audio + `]}`, `{"role":"user","content":"text"}`
	const skill, environment = `{"role":"user","content":[{"type":"input_text","text":"<skill>\nname\n</skill>"}]}`, `{"role":"user","content":[{"type":"input_text","text":"<environment_context>x</environment_context>"}]}`
	const compacted = `{"type":"compaction","encrypted_content":"x"}`
	const call, output = `{"type":"function_call","call_id":"c"}`, `{"type":"function_call_output","call_id":"c","output":[` + audio + `]}`
	for input, want := range map[string]bool{
		heard:                            true,
		text + "," + heard:               true,
		heard + "," + text:               false,
		heard + "," + call:               false,
		text + "," + call + "," + output: false,
		output:                           false,
		heard + `,{"role":"developer","content":"note"}`:   true,
		heard + `,{"role":"assistant","content":"answer"}`: false,
		heard + "," + skill:                     true,
		heard + "," + environment + "," + skill: true,
		heard + "," + text + "," + skill:        false,
		heard + `,{"role":"user","content":[]}`: false,
		heard + "," + compacted:                 false,
		compacted + "," + heard:                 true,
	} {
		var items []json.RawMessage
		if err := json.Unmarshal([]byte("["+input+"]"), &items); err != nil {
			t.Fatal(err)
		}
		if got := hasNewAudio(items); got != want {
			t.Fatalf("%s: %v", input, got)
		}
	}
}

func TestReplaceAudioChangesOnlyAudioParts(t *testing.T) {
	body := json.RawMessage(`{"model":"m","n":12345678901234567890,"input":[{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="},{"type":"input_text","text":"a <b> input_audio"}]},{"type":"function_call_output","call_id":"c","output":[{"type":"input_audio","file_id":"file_1"}]}]}`)
	noted, ok := replaceAudio(body)
	wire, items := noted.Wire, noted.Input
	if !ok || len(items) != 2 || containsAudioInput(items) || strings.Count(string(wire), audioOmittedNote) != 2 || !strings.Contains(string(wire), "12345678901234567890") {
		t.Fatalf("%v %s", ok, wire)
	}
	var decoded struct {
		Input []struct{ Content []struct{ Text string } }
	}
	if json.Unmarshal(wire, &decoded) != nil || decoded.Input[0].Content[1].Text != "a <b> input_audio" {
		t.Fatalf("text changed: %s", wire)
	}
	if _, ok := replaceAudio(json.RawMessage(`{"input":"input_audio"}`)); ok {
		t.Fatal("a text was taken for audio")
	}
}

// A busy accepting account must not become a permanent audio error (R4).
func TestOnlyAMissingAccountEndsTheSearch(t *testing.T) {
	for err, want := range map[error]bool{
		domain.ErrNoAccounts:   true,
		modelNotAvailable():    true,
		pricing.ErrUnpriced:    true,
		context.Canceled:       false,
		errors.New("database"): false,
		&ProxyError{Code: "account_stream_cap", Status: 429}:                   false,
		&ProxyError{Code: "account_response_create_cap", Status: 429}:          false,
		&ProxyError{Code: "api_key_stream_fair_share", Status: 429}:            false,
		&ProxyError{Code: "capability_lineage_unavailable", Status: 503}:       false,
		&ProxyError{Code: "no_security_work_authorized_accounts", Status: 503}: true,
		&ProxyError{Code: "quota_exhausted", Status: 429}:                      true,
	} {
		if got := noOtherAccount(err); got != want {
			t.Fatalf("%v: %v", err, got)
		}
	}
}

// Telemetry never fails a turn: past the limit everything is delivered in
// order; too many lifecycle events alone still fail it (R5).
func TestTelemetryBeyondThePreludeLimitIsDelivered(t *testing.T) {
	var got []string
	output := newResponseOutput(func(event ResponseEvent) error { got = append(got, event.Type); return nil }, nil)
	for range MaxResponsePreludeEvents {
		if err := output.send(ResponseEvent{Type: "codex.rate_limits"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 0 || output.visible {
		t.Fatalf("telemetry became visible: %v", got)
	}
	if err := output.send(ResponseEvent{Type: "codex.rate_limits"}); err != nil || len(got) != MaxResponsePreludeEvents+1 || !output.visible {
		t.Fatalf("overflow: %v %v", err, got)
	}
	plain := newResponseOutput(func(ResponseEvent) error { return nil }, nil)
	var err error
	for range MaxResponsePreludeEvents + 1 {
		err = plain.send(ResponseEvent{Type: "response.in_progress"})
	}
	if err == nil {
		t.Fatal("the lifecycle limit is gone")
	}
}

// Codex can steer a turn only when it knows the response ID, so a response
// that started after telemetry is delivered before its first output (R5).
func TestStartedResponseIsDeliveredWithTelemetry(t *testing.T) {
	for _, kinds := range [][]string{
		{"codex.rate_limits", "codex.response.metadata", "response.created"},
		{"response.created", "response.in_progress", "codex.rate_limits"},
	} {
		var got []string
		output := newResponseOutput(func(event ResponseEvent) error { got = append(got, event.Type); return nil }, nil)
		for i, kind := range kinds {
			if err := output.send(ResponseEvent{Type: kind}); err != nil {
				t.Fatal(err)
			}
			if last := i == len(kinds)-1; output.visible != last {
				t.Fatalf("after %s: visible %v", kind, output.visible)
			}
		}
		if !slices.Equal(got, kinds) {
			t.Fatalf("delivered %v, want %v", got, kinds)
		}
	}
}

// The stored turn has a note where the client still sends its recording, but
// two different recordings stay different.
func TestStoredNotesMatchTheClientsRecording(t *testing.T) {
	item := func(audio string) []json.RawMessage {
		return []json.RawMessage{json.RawMessage(`{"role":"user","content":[` + audio + `,{"type":"input_text","text":"listen"}]}`)}
	}
	note, _ := json.Marshal(map[string]string{"type": "input_text", "text": audioOmittedNote})
	one, two := item(`{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}`), item(`{"type":"input_audio","audio_url":"data:audio/wav;base64,BB=="}`)
	if !compactItemsEqual(one, item(string(note))) || !compactItemsEqual(item(string(note)), two) || !compactItemsEqual(one, one) {
		t.Fatal("a stored note does not match its recording")
	}
	if compactItemsEqual(one, two) || compactItemsEqual(one, item(`{"type":"input_text","text":"other"}`)) {
		t.Fatal("different items match")
	}
}

func TestOmittedRecordingsAreBoundedAndExpire(t *testing.T) {
	now := time.Now()
	chatOf := func(session, thread, model string) recordingChat {
		return conversationIdentity{SessionID: session, ThreadID: thread}.recordings("key", model)
	}
	chat, other := chatOf("session", "session", "model"), chatOf("session", "session", "other")
	items := []json.RawMessage{json.RawMessage(`{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}]}`)}
	_, sums, err := noteAudio(items, nil)
	if err != nil || len(sums) != 1 {
		t.Fatalf("%v %v", sums, err)
	}
	var memory omittedRecordings
	notes := func(chat recordingChat, now time.Time) bool {
		request := responseRequest{Object: map[string]json.RawMessage{}, Input: items, RequiresAudio: true, CompactionTrigger: true}
		noted, err := memory.apply(chat, &request, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(request.Omitted) != 0 {
			t.Fatal("an applied note would be remembered again, also when the chat got the recording accepted meanwhile")
		}
		if request.RequiresAudio == noted {
			t.Fatalf("audio %v noted %v", request.RequiresAudio, noted)
		}
		return !request.RequiresAudio
	}
	if notes(chat, now) {
		t.Fatal("an empty memory omits audio")
	}
	memory.remember(chat, sums, now)
	if !notes(chat, now) || notes(other, now) || notes(chatOf("fork", "fork", "model"), now) || !notes(chatOf("session", "", "model"), now) {
		t.Fatal("the memory is not limited to its chat")
	}
	if !notes(chatOf("session", "sub-agent", "model"), now) {
		t.Fatal("a sub-agent is asked about what its main chat went on without")
	}
	memory.remember(chatOf("main", "sub-agent", "model"), sums, now)
	if notes(chatOf("main", "main", "model"), now) || notes(chatOf("main", "another", "model"), now) || !notes(chatOf("main", "sub-agent", "model"), now) {
		t.Fatal("what a sub-agent went on without is not its own")
	}
	later := now.Add(omittedRecordingTTL - time.Hour)
	if !notes(chat, later) || !notes(chat, later.Add(omittedRecordingTTL-time.Hour)) { // Each use starts the time again.
		t.Fatal("a used chat was forgotten")
	}
	memory.remember(chat, sums, later)
	if notes(chat, later.Add(omittedRecordingTTL+time.Second)) {
		t.Fatal("wrong lifetime")
	}
	memory.forget(chat, items, later)
	if notes(chat, later) {
		t.Fatal("a heard recording is still omitted")
	}
	for i := range maxOmittedChats + 10 {
		memory.remember(chatOf(fmt.Sprint(i), "", "model"), sums, later.Add(time.Duration(i)*time.Second))
	}
	if len(memory.chats) > maxOmittedChats || notes(chatOf("0", "", "model"), later) || !notes(chatOf(fmt.Sprint(maxOmittedChats+9), "", "model"), later) {
		t.Fatalf("%d chats, or the wrong one was dropped", len(memory.chats))
	}
}
