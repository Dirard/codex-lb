package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"codex-lb/internal/adapters/httpapi"
	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
	"github.com/coder/websocket"
)

const (
	audioRefusalText = "Audio input is not supported by this model."
	audioPart        = `{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}`
)

// audioFixture runs Responses and compaction through the real provider adapter
// and SQLite with two ChatGPT accounts; "wire-account" is preferred for new
// work. Accounts in refuse answer input_audio as chatgpt.com does: two
// telemetry events, then the refusal. Accounts in exhausted refuse for quota.
type audioFixture struct {
	server, compact   *httptest.Server
	store             *sqlite.Store
	mu                sync.Mutex
	refuse, exhausted map[string]bool
	message           string
	accounts, inputs  []string
	heard             map[string]bool // responses whose conversation has audio
}

func newAudioFixture(t *testing.T) *audioFixture {
	t.Helper()
	f := &audioFixture{refuse: map[string]bool{"wire-account": true}, exhausted: map[string]bool{}, message: audioRefusalText, heard: map[string]bool{}}
	upstream := httptest.NewServer(http.HandlerFunc(f.upstream))
	t.Cleanup(upstream.Close)
	var adapter *provider.Adapter
	var proxy *application.Proxy
	f.server, f.store, proxy = wireFixtureWithProxy(t, wireProvider(func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		return adapter.Respond(ctx, target, body, emit)
	}))
	adapter = provider.New(f.store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL})
	t.Cleanup(func() { adapter.Close() })
	ctx := context.Background()
	account, err := f.store.GetAccount(ctx, "wire-account")
	if err != nil {
		t.Fatal(err)
	}
	account.ChatGPTAccountID, account.RoutingPolicy = account.ID, "burn_first"
	if err := f.store.SaveAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	credential, err := f.store.GetAccountCredential(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	account.ID, account.ChatGPTAccountID, account.RoutingPolicy = "backup-account", "backup-account", "normal"
	if err := f.store.SaveAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	credential.AccountID = account.ID
	if err := f.store.SaveAccountCredential(ctx, credential); err != nil {
		t.Fatal(err)
	}
	operations := application.NewCodexOperations(f.store, f.store, adapter, time.Hour)
	operations.ConfigureAdmission(proxy)
	operations.ConfigureAccountSelection(proxy)
	mux := http.NewServeMux()
	httpapi.RegisterCodexOperationRoutes(mux, f.store, operations, nil)
	f.compact = httptest.NewServer(mux)
	t.Cleanup(f.compact.Close)
	return f
}

func (f *audioFixture) upstream(w http.ResponseWriter, r *http.Request) {
	account := r.Header.Get("ChatGPT-Account-ID")
	answer := func(body []byte) []string {
		var request struct {
			Input    json.RawMessage
			Previous string `json:"previous_response_id"`
		}
		_ = json.Unmarshal(body, &request)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.accounts = append(f.accounts, account)
		f.inputs = append(f.inputs, string(request.Input))
		n := len(f.accounts)
		telemetry := []string{`{"type":"codex.rate_limits","account":"` + account + `"}`, `{"type":"codex.response.metadata","account":"` + account + `"}`}
		if f.exhausted[account] {
			return []string{`{"type":"error","status":429,"error":{"type":"usage_limit_reached","code":"usage_limit_reached","message":"Synthetic quota refusal"}}`}
		}
		audio := strings.Contains(string(request.Input), "input_audio") || f.heard[request.Previous]
		if f.refuse[account] && audio {
			return append(telemetry, fmt.Sprintf(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"invalid_value","param":"input","message":%q}}`, f.message))
		}
		f.heard[fmt.Sprintf("resp_%d", n)] = audio
		item := fmt.Sprintf(`{"type":"message","id":"msg_%d","role":"assistant","content":[{"type":"output_text","text":"answer %d"}]}`, n, n)
		return append(telemetry, fmt.Sprintf(`{"type":"response.created","response":{"id":"resp_%d","status":"in_progress"}}`, n),
			`{"type":"response.output_item.done","output_index":0,"item":`+item+`}`,
			fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","status":"completed","output":[%s],"usage":{"input_tokens":10,"output_tokens":10,"total_tokens":20}}}`, n, item))
	}
	if r.Header.Get("Upgrade") == "" {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range answer(body) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
		return
	}
	connection, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer connection.CloseNow()
	for {
		_, frame, err := connection.Read(r.Context())
		if err != nil {
			return
		}
		for _, event := range answer(frame) {
			if connection.Write(r.Context(), websocket.MessageText, []byte(event)) != nil {
				return
			}
		}
	}
}

func (f *audioFixture) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.accounts)
}

func (f *audioFixture) lastInput() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inputs[len(f.inputs)-1]
}

func (f *audioFixture) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *audioFixture) post(t *testing.T, thread, body string) (int, string) {
	t.Helper()
	return liteHTTPPost(t, f.server.URL+"/backend-api/codex/responses", body, http.Header{"Session_id": {"desktop"}, "Thread-Id": {thread}})
}

func (f *audioFixture) wantCalls(t *testing.T, want ...string) {
	t.Helper()
	if got := f.calls(); !slices.Equal(got, want) {
		t.Fatalf("upstream accounts %v, want %v", got, want)
	}
}

// refusalsRecorded checks R2: every refusal is one uncharged error, nothing
// waits for reconciliation and no account changed its state.
func (f *audioFixture) refusalsRecorded(t *testing.T, refusals int) {
	t.Helper()
	ctx := context.Background()
	pending, err := f.store.ListReservationsNeedingReconciliation(ctx, "", 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("a refusal waits for reconciliation: %d %v", len(pending), err)
	}
	logs, err := f.store.ListRequestLogs(ctx, domain.RequestLogFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, entry := range logs.Requests {
		if entry.ErrorCode != nil && *entry.ErrorCode == application.AudioUnsupportedCode {
			found++
			if entry.Status != "error" || entry.CostUSD != nil && *entry.CostUSD != 0 {
				t.Fatalf("a refusal was charged: %+v", entry)
			}
		}
	}
	if found != refusals {
		t.Fatalf("recorded refusals %d, want %d", found, refusals)
	}
	for _, id := range []string{"wire-account", "backup-account"} {
		if account, err := f.store.GetAccount(ctx, id); err != nil || account.Status != domain.AccountActive {
			t.Fatalf("%s changed its state: %+v %v", id, account.Status, err)
		}
	}
}

const audioTurn = `{"model":"gpt-6-luna","stream":true,"input":[{"type":"message","role":"user","content":[` + audioPart + `,{"type":"input_text","text":"listen"}]}]}`

const audioThenText = `{"model":"gpt-6-luna","stream":true,"input":[{"type":"message","role":"user","content":[` + audioPart + `,{"type":"input_text","text":"listen"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"go on"}]}]}`

// wantNote checks that the turn was answered and that the provider got the
// note instead of the audio, with nothing else lost.
func (f *audioFixture) wantNote(t *testing.T, status int, body string) {
	t.Helper()
	if input := f.lastInput(); status != 200 || strings.Contains(input, "input_audio") || strings.Count(input, "Audio omitted") != 1 {
		t.Fatalf("turn without audio: %d %s\nupstream input: %s", status, body, input)
	}
}

// wsTurn sends one turn and returns its last frame.
func wsTurn(t *testing.T, ctx context.Context, client *websocket.Conn) func(string) string {
	return func(body string) string {
		t.Helper()
		interruptWrite(t, ctx, client, body)
		for {
			kind, frame := interruptRead(t, ctx, client)
			if kind == "response.completed" || kind == "error" {
				return string(frame)
			}
		}
	}
}

// add gives the key one more account, chosen after the first two.
func (f *audioFixture) add(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	account, err := f.store.GetAccount(ctx, "backup-account")
	if err != nil {
		t.Fatal(err)
	}
	account.ID, account.ChatGPTAccountID, account.RoutingPolicy = id, id, "preserve"
	if err := f.store.SaveAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	credential, err := f.store.GetAccountCredential(ctx, "backup-account")
	if err != nil {
		t.Fatal(err)
	}
	credential.AccountID = id
	if err := f.store.SaveAccountCredential(ctx, credential); err != nil {
		t.Fatal(err)
	}
}

// No account accepts audio: a new recording is refused, but the chat goes on
// as text, and nobody is asked about its audio again (R4, R9-R11).
func TestOldAudioIsReplacedWhenNoAccountAcceptsIt(t *testing.T) {
	t.Run("complete requests", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.refuse["backup-account"] = true })
		if status, body := f.post(t, "one", audioTurn); status != 400 {
			t.Fatalf("new audio: %d %s", status, body)
		}
		status, body := f.post(t, "one", audioThenText)
		f.wantNote(t, status, body)
		if input := f.lastInput(); strings.Count(input, "listen") != 1 || strings.Count(input, "go on") != 1 {
			t.Fatalf("the conversation changed: %s", input)
		}
		if calls := f.calls(); len(calls) != 3 {
			t.Fatalf("known refusals were asked again: %v", calls)
		}
		f.refusalsRecorded(t, 2)
	})
	t.Run("continuation", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.refuse["backup-account"] = true })
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
		turn(`{"type":"response.create","model":"gpt-6-luna","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"original"}]}]}`)
		recording := `{"type":"message","role":"user","content":[` + audioPart + `]}`
		if got := turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[` + recording + `]}`); !strings.Contains(got, audioRefusalText) {
			t.Fatalf("new audio: %s", got)
		}
		got := turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[` + recording + `,{"type":"message","role":"user","content":[{"type":"input_text","text":"go on"}]}]}`)
		if !strings.Contains(got, "resp_4") {
			t.Fatalf("text after audio: %s", got)
		}
		f.wantNote(t, 200, got)
		if input := f.lastInput(); strings.Count(input, "original") != 1 || strings.Count(input, "answer 1") != 1 {
			t.Fatalf("the conversation lost its history: %s", input)
		}
		if got := turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_4","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"more"}]}]}`); !strings.Contains(got, "resp_5") {
			t.Fatalf("next turn: %s", got)
		}
		f.wantCalls(t, "wire-account", "wire-account", "backup-account", "wire-account", "wire-account")
	})
	t.Run("tool output", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.refuse["backup-account"] = true })
		status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"watch"}]},`+
			`{"type":"function_call","call_id":"c1","name":"view","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"frame"},`+audioPart+`]}]}`)
		f.wantNote(t, status, body)
		if input := f.lastInput(); strings.Count(input, "frame") != 1 || strings.Count(input, `"function_call"`) != 1 {
			t.Fatalf("the tool result changed: %s", input)
		}
		f.refusalsRecorded(t, 2)
	})
	t.Run("provider-bound conversation", func(t *testing.T) {
		f := newAudioFixture(t)
		status, body := f.post(t, "one", strings.Replace(audioThenText, `"input":[`, `"input":[{"type":"compaction","encrypted_content":"opaque"},`, 1))
		f.wantNote(t, status, body)
		f.wantCalls(t, "wire-account", "wire-account")
		if !strings.Contains(f.lastInput(), "opaque") {
			t.Fatal("the bound state was dropped")
		}
	})
}

// Audio known only from the stored history still steers the move, and an
// account that accepts audio again is used again (R7).
func TestStoredAudioSteersTheMove(t *testing.T) {
	f := newAudioFixture(t)
	f.add(t, "third-account")
	f.set(func() { f.refuse["backup-account"] = true })
	if status, body := f.post(t, "zero", audioTurn); status != 200 {
		t.Fatalf("teach the refusals: %d %s", status, body)
	}
	f.set(func() { delete(f.refuse, "wire-account") })
	if status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]}]}`); status != 200 {
		t.Fatalf("text turn: %d %s", status, body)
	}
	if status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"previous_response_id":"resp_4","input":[{"type":"message","role":"user","content":[`+audioPart+`]}]}`); status != 200 {
		t.Fatalf("accepted again: %d %s", status, body)
	}
	f.set(func() { f.refuse["wire-account"] = true })
	if status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"previous_response_id":"resp_5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"text only"}]}]}`); status != 200 {
		t.Fatalf("moved text turn: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "backup-account", "third-account", "wire-account", "wire-account", "wire-account", "third-account")
}

// A complete request needs no stored context to move, for quota as for audio (R8).
func TestCompleteRequestMovesWithoutStoredContext(t *testing.T) {
	f := newAudioFixture(t)
	f.add(t, "third-account")
	ctx := context.Background()
	if status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"input":"start"}`); status != 200 {
		t.Fatalf("first turn: %d %s", status, body)
	}
	owner, err := f.store.GetContinuation(ctx, "wire-key", "resp_1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	owner.ContextEncrypted = nil
	if err := f.store.SaveContinuation(ctx, owner, domain.ContinuationBounds{MaxRecords: 10, MaxContextBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	f.set(func() { f.exhausted["backup-account"] = true })
	if status, body := f.post(t, "one", audioTurn); status != 200 {
		t.Fatalf("audio, then quota: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "wire-account", "backup-account", "third-account")
}

// The production failure: telemetry first, then the refusal. The turn moves
// before the client sees anything of the refusing account (R1-R3, R5), and
// the next chat with audio skips that account (R7).
func TestAudioRefusalMovesTheTurnAndIsRemembered(t *testing.T) {
	f := newAudioFixture(t)
	status, body := f.post(t, "one", audioTurn)
	if status != 200 || !strings.Contains(body, "answer 2") || strings.Contains(body, audioRefusalText) || strings.Contains(body, "wire-account") ||
		strings.Count(body, "event: codex.rate_limits") != 1 {
		t.Fatalf("moved turn: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "backup-account")
	if input := f.lastInput(); strings.Count(input, "input_audio") != 1 || strings.Count(input, "listen") != 1 {
		t.Fatalf("moved input: %s", input)
	}
	f.refusalsRecorded(t, 1)
	if status, body := f.post(t, "two", audioTurn); status != 200 {
		t.Fatalf("second chat: %d %s", status, body)
	}
	if status, body := f.post(t, "text", `{"model":"gpt-6-luna","stream":true,"input":"no audio"}`); status != 200 {
		t.Fatalf("text chat: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "backup-account", "backup-account", "wire-account")
	f.refusalsRecorded(t, 1)
}

// A chat that starts as text on the refusing account continues elsewhere once
// audio appears, with its history exactly once (R3).
func TestAudioContinuationMovesWithItsHistory(t *testing.T) {
	f := newAudioFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := interruptConnection(t, ctx, f.server, "/backend-api/codex/responses")
	turn := wsTurn(t, ctx, client)
	if got := turn(`{"type":"response.create","model":"gpt-6-luna","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"original"}]}]}`); !strings.Contains(got, "resp_1") {
		t.Fatalf("first turn: %s", got)
	}
	if got := turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[{"type":"message","role":"user","content":[` + audioPart + `]}]}`); !strings.Contains(got, "resp_3") {
		t.Fatalf("audio turn: %s", got)
	}
	f.wantCalls(t, "wire-account", "wire-account", "backup-account")
	if input := f.lastInput(); strings.Count(input, "original") != 1 || strings.Count(input, "answer 1") != 1 || strings.Count(input, "input_audio") != 1 {
		t.Fatalf("moved history: %s", input)
	}
	if got := turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_3","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`); !strings.Contains(got, "resp_4") {
		t.Fatalf("turn after the move: %s", got)
	}
	f.wantCalls(t, "wire-account", "wire-account", "backup-account", "backup-account")
	f.refusalsRecorded(t, 1)
}

// Nowhere to go: the client gets the provider's own error once every permitted
// account was asked, and a sticky-only owner keeps its chat (R3, R4).
func TestAudioRefusalReachesTheClientWhenTheTurnCannotMove(t *testing.T) {
	refused := func(t *testing.T, status int, body string) {
		t.Helper()
		if status != 400 || !strings.Contains(body, audioRefusalText) || !strings.Contains(body, `"code":"invalid_value"`) || !strings.Contains(body, `"param":"input"`) {
			t.Fatalf("client error: %d %s", status, body)
		}
	}
	t.Run("no accepting account", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.refuse["backup-account"] = true })
		status, body := f.post(t, "one", audioTurn)
		refused(t, status, body)
		f.wantCalls(t, "wire-account", "backup-account")
		f.refusalsRecorded(t, 2)
	})
	t.Run("sticky-only owner", func(t *testing.T) {
		f := newAudioFixture(t)
		if err := f.store.UpdateAccountStickyOnly(context.Background(), "wire-account", true); err != nil {
			t.Fatal(err)
		}
		if status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"input":"hello"}`); status != 200 {
			t.Fatalf("first turn: %d %s", status, body)
		}
		status, body := f.post(t, "one", audioTurn)
		refused(t, status, body)
		f.wantCalls(t, "wire-account", "wire-account")
		f.refusalsRecorded(t, 1)
		status, body = f.post(t, "one", audioThenText)
		f.wantNote(t, status, body)
		f.wantCalls(t, "wire-account", "wire-account", "wire-account")
	})
	t.Run("provider-bound request", func(t *testing.T) {
		f := newAudioFixture(t)
		status, body := f.post(t, "one", strings.Replace(audioTurn, `"stream":true`, `"stream":true,"conversation":"conv_1"`, 1))
		refused(t, status, body)
		f.wantCalls(t, "wire-account")
	})
	t.Run("another message", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.message = audioRefusalText + " private details" })
		status, body := f.post(t, "one", audioTurn)
		if status == 200 && strings.Contains(body, "answer") || strings.Contains(body, "private details") {
			t.Fatalf("unrecognized text moved the turn or leaked: %d %s", status, body)
		}
		f.wantCalls(t, "wire-account")
	})
}

// Without the stored history Codex is asked for the whole conversation, which
// then moves (R4).
func TestAudioRefusalWithoutHistoryAsksForTheWholeConversation(t *testing.T) {
	f := newAudioFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := interruptConnection(t, ctx, f.server, "/backend-api/codex/responses")
	complete := func() {
		t.Helper()
		for kind := ""; kind != "response.completed"; {
			var frame []byte
			if kind, frame = interruptRead(t, ctx, client); kind == "error" {
				t.Fatalf("turn refused: %s", frame)
			}
		}
	}
	interruptWrite(t, ctx, client, `{"type":"response.create","model":"gpt-6-luna","input":"start"}`)
	complete()
	owner, err := f.store.GetContinuation(ctx, "wire-key", "resp_1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	owner.ContextEncrypted = nil // Evicted by the retention bounds.
	if err := f.store.SaveContinuation(ctx, owner, domain.ContinuationBounds{MaxRecords: 10, MaxContextBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	interruptWrite(t, ctx, client, `{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[{"type":"message","role":"user","content":[`+audioPart+`]}]}`)
	if frame := interruptExpect(t, ctx, client, "error"); !strings.Contains(string(frame), "previous_response_not_found") {
		t.Fatalf("client was not asked to resend: %s", frame)
	}
	interruptWrite(t, ctx, client, strings.Replace(audioTurn, `{"model"`, `{"type":"response.create","model"`, 1))
	complete()
	// The connection still belongs to its first account, which is asked once more.
	f.wantCalls(t, "wire-account", "wire-account", "wire-account", "backup-account")
}

func TestCompactionMovesAfterAnAudioRefusal(t *testing.T) {
	f := newAudioFixture(t)
	status, body := liteHTTPPost(t, f.compact.URL+"/backend-api/codex/responses/compact", `{"model":"gpt-6-luna","input":[{"role":"user","content":[`+audioPart+`]}]}`, http.Header{})
	if status != 200 {
		t.Fatalf("compaction: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "backup-account")
	f.refusalsRecorded(t, 1)
	f.set(func() { f.refuse["backup-account"] = true })
	status, body = liteHTTPPost(t, f.compact.URL+"/backend-api/codex/responses/compact", `{"model":"gpt-6-luna","input":[{"role":"user","content":[`+audioPart+`]}]}`, http.Header{})
	f.wantNote(t, status, body)
	f.refusalsRecorded(t, 2)
}

// A compaction with provider-bound state stays on its account and goes on
// without the audio (R3, R6, R9).
func TestBoundCompactionStaysAndDropsTheAudio(t *testing.T) {
	f := newAudioFixture(t)
	status, body := liteHTTPPost(t, f.compact.URL+"/backend-api/codex/responses/compact",
		`{"model":"gpt-6-luna","input":[{"type":"compaction","encrypted_content":"opaque"},{"role":"user","content":[`+audioPart+`]}]}`, http.Header{})
	f.wantNote(t, status, body)
	f.wantCalls(t, "wire-account", "wire-account")
}

// Codex over WebSocket compacts through the Responses route (R6).
func TestOwnedWebSocketCompactionMovesAfterAnAudioRefusal(t *testing.T) {
	f := newAudioFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := interruptConnection(t, ctx, f.server, "/backend-api/codex/responses")
	turn := wsTurn(t, ctx, client)
	turn(`{"type":"response.create","model":"gpt-6-luna","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"original"}]}]}`)
	got := turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[{"type":"message","role":"user","content":[` + audioPart + `]},{"type":"compaction_trigger"}]}`)
	if !strings.Contains(got, "resp_3") {
		t.Fatalf("compaction: %s", got)
	}
	f.wantCalls(t, "wire-account", "wire-account", "backup-account")
	if input := f.lastInput(); strings.Count(input, "original") != 1 || strings.Count(input, "input_audio") != 1 || strings.Count(input, "compaction_trigger") != 1 {
		t.Fatalf("moved compaction: %s", input)
	}
}

func TestOwnedCompactionMovesWithItsHistoryAfterAnAudioRefusal(t *testing.T) {
	f := newAudioFixture(t)
	if status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"original"}]}]}`); status != 200 {
		t.Fatalf("first turn: %d %s", status, body)
	}
	headers := http.Header{"Session_id": {"desktop"}, "Thread-Id": {"one"}}
	request := `{"model":"gpt-6-luna","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"original"}]},` +
		`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer 1"}]},{"type":"message","role":"user","content":[` + audioPart + `]}]}`
	if status, body := liteHTTPPost(t, f.compact.URL+"/backend-api/codex/responses/compact", request, headers); status != 200 {
		t.Fatalf("owned compaction: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "wire-account", "backup-account")
	if input := f.lastInput(); strings.Count(input, "original") != 1 || strings.Count(input, "input_audio") != 1 {
		t.Fatalf("moved compaction: %s", input)
	}
	f.refusalsRecorded(t, 1)
}

// Codex over HTTP sends the whole conversation on every turn. Its stored copy
// must not double, or a later quota refusal cannot move the chat (R8).
func TestCompleteRequestsKeepOneCopyOfTheirHistory(t *testing.T) {
	for _, next := range []string{"complete request", "continuation"} {
		t.Run(next, func(t *testing.T) {
			f := newAudioFixture(t)
			items := []string{`{"type":"message","role":"user","content":[{"type":"input_text","text":"turn-0"}]}`}
			send := func(anchor string, input []string) (int, string) {
				return f.post(t, "long", `{"model":"gpt-6-luna","stream":true,`+anchor+`"input":[`+strings.Join(input, ",")+`]}`)
			}
			for turn := 1; turn <= 3; turn++ {
				if status, body := send("", items); status != 200 {
					t.Fatalf("turn %d: %d %s", turn, status, body)
				}
				items = append(items, fmt.Sprintf(`{"type":"function_call","call_id":"call-%d","name":"run","arguments":"{}"}`, turn),
					fmt.Sprintf(`{"type":"function_call_output","call_id":"call-%d","output":"turn-%d"}`, turn, turn))
			}
			f.set(func() { f.exhausted["wire-account"] = true })
			anchor, input := "", items
			if next == "continuation" {
				anchor, input = `"previous_response_id":"resp_3",`, items[len(items)-2:]
			}
			if status, body := send(anchor, input); status != 200 || !strings.Contains(body, "answer") {
				t.Fatalf("a quota refusal could not move the chat: %d %s", status, body)
			}
			f.wantCalls(t, "wire-account", "wire-account", "wire-account", "wire-account", "backup-account")
			if moved := f.lastInput(); strings.Count(moved, "turn-0") != 1 || strings.Count(moved, `"function_call"`) != 3 {
				t.Fatalf("the moved conversation is not a single copy: %s", moved)
			}
		})
	}
}
