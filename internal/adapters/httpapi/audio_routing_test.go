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
	textQuota         string
	proxy             *application.Proxy
	operations        *application.CodexOperations
	adapter           *provider.Adapter
	forgets           bool // named responses are unknown upstream
	bodies            []string
	hold              chan struct{}
	httpStatus        int
	accounts, inputs  []string
	heard             map[string]bool    // responses whose conversation has audio
	breaking          bool               // answers fail after their first item
	uplinks           []string           // transport of every upstream call
	topP              map[string]float64 // by account; absent accounts do not report it
	lateTopP          bool               // only the terminal event reports it
	overloaded        string             // account that answers 503
}

const fixtureQueueTimeout = 300 * time.Millisecond

func newAudioFixture(t *testing.T) *audioFixture { t.Helper(); return newTimedAudioFixture(t, 0) }

// newTimedAudioFixture ends every answer after timeout, 0 for the default.
func newTimedAudioFixture(t *testing.T, timeout time.Duration) *audioFixture {
	t.Helper()
	f := &audioFixture{refuse: map[string]bool{"wire-account": true}, exhausted: map[string]bool{}, message: audioRefusalText, heard: map[string]bool{}, hold: make(chan struct{})}
	upstream := httptest.NewServer(http.HandlerFunc(f.upstream))
	t.Cleanup(upstream.Close)
	var adapter *provider.Adapter
	var proxy *application.Proxy
	f.server, f.store, proxy = wireFixtureWithProxyConfig(t, wireProvider(func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		return adapter.Respond(ctx, target, body, emit)
	}), application.ProxyConfig{MaxStreams: 4, MaxQueued: 4, QueueTimeout: fixtureQueueTimeout, ResponseTimeout: timeout})
	f.proxy = proxy
	adapter = provider.New(f.store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL})
	t.Cleanup(func() { adapter.Close() })
	f.adapter = adapter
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
	f.operations = operations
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
		f.bodies = append(f.bodies, string(body))
		f.uplinks = append(f.uplinks, map[bool]string{true: "websocket", false: "http"}[r.Header.Get("Upgrade") != ""])
		n := len(f.accounts)
		telemetry := []string{`{"type":"codex.rate_limits","account":"` + account + `"}`, `{"type":"codex.response.metadata","account":"` + account + `"}`}
		if f.exhausted[account] {
			return []string{`{"type":"error","status":429,"error":{"type":"usage_limit_reached","code":"usage_limit_reached","message":"Synthetic quota refusal"}}`}
		}
		if f.overloaded == account {
			return []string{`{"type":"error","status":503,"error":{"type":"server_error","code":"server_is_overloaded","message":"Synthetic overload"}}`}
		}
		if f.forgets && request.Previous != "" {
			return []string{`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"previous_response_not_found","param":"previous_response_id","message":"Previous response not found."}}`}
		}
		audio := strings.Contains(string(request.Input), "input_audio") || f.heard[request.Previous]
		if f.refuse[account] && audio {
			return append(telemetry, fmt.Sprintf(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"invalid_value","param":"input","message":%q}}`, f.message))
		}
		if f.textQuota == account && !audio {
			return []string{`{"type":"error","status":429,"error":{"type":"usage_limit_reached","code":"usage_limit_reached","message":"Synthetic quota refusal"}}`}
		}
		f.heard[fmt.Sprintf("resp_%d", n)] = audio
		item := fmt.Sprintf(`{"type":"message","id":"msg_%d","role":"assistant","content":[{"type":"output_text","text":"answer %d"}]}`, n, n)
		early, late := "", ""
		if value, ok := f.topP[account]; ok {
			late = fmt.Sprintf(`"top_p":%g,`, value)
			if !f.lateTopP {
				early = late
			}
		}
		if f.breaking {
			usage := ""
			if late != "" {
				usage = `,"usage":{"input_tokens":10,"output_tokens":10,"total_tokens":20}`
			}
			return append(telemetry, fmt.Sprintf(`{"type":"response.created","response":{%s"id":"resp_%d","status":"in_progress"}}`, early, n),
				`{"type":"response.output_item.done","output_index":0,"item":`+item+`}`,
				fmt.Sprintf(`{"type":"response.failed","response":{"id":"resp_%d","status":"failed","error":{"code":"server_error","message":"synthetic"}%s}}`, n, usage))
		}
		return append(telemetry, fmt.Sprintf(`{"type":"response.created","response":{%s"id":"resp_%d","status":"in_progress"}}`, early, n),
			`{"type":"response.output_item.done","output_index":0,"item":`+item+`}`,
			fmt.Sprintf(`{"type":"response.completed","response":{`+late+`"id":"resp_%d","status":"completed","output":[%s],"usage":{"input_tokens":10,"output_tokens":10,"total_tokens":20}}}`, n, item))
	}
	if r.Header.Get("Upgrade") == "" {
		body, _ := io.ReadAll(r.Body)
		if f.httpStatus != 0 && strings.Contains(string(body), "input_audio") {
			_ = answer(body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(f.httpStatus)
			_, _ = fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","code":"invalid_value","param":"input","message":%q}}`, f.message)
			return
		}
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
	connection.SetReadLimit(-1)
	for {
		_, frame, err := connection.Read(r.Context())
		if err != nil {
			return
		}
		events := answer(frame)
		if strings.Contains(string(frame), "HOLD ANYWHERE") || strings.Contains(string(frame), "HOLD") && account == "backup-account" {
			<-f.hold
		}
		for _, event := range events {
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

// post sends a turn of a Codex session named after its main thread "one"; other
// threads are its sub-agents.
func (f *audioFixture) post(t *testing.T, thread, body string) (int, string) {
	t.Helper()
	return liteHTTPPost(t, f.server.URL+"/backend-api/codex/responses", body, http.Header{"Session_id": {"one"}, "Thread-Id": {thread}})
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
	t.Run("recording before a compaction item", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.refuse["backup-account"] = true })
		status, body := f.post(t, "one", audioRequest(heardMessage, `{"type":"compaction","encrypted_content":"opaque"}`))
		f.wantNote(t, status, body)
		f.wantCalls(t, "wire-account", "backup-account", "wire-account")
	})
	t.Run("provider-bound conversation", func(t *testing.T) {
		f := newAudioFixture(t)
		status, body := f.post(t, "one", strings.Replace(audioThenText, `"input":[`, `"input":[{"type":"item_reference","id":"opaque"},`, 1))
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
		`{"model":"gpt-6-luna","input":[{"type":"item_reference","id":"opaque"},{"role":"user","content":[`+audioPart+`]}]}`, http.Header{})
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
	headers := http.Header{"Session_id": {"one"}, "Thread-Id": {"one"}}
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

const (
	heardMessage  = `{"type":"message","role":"user","content":[` + audioPart + `,{"type":"input_text","text":"listen"}]}`
	plainMessage  = `{"type":"message","role":"user","content":[{"type":"input_text","text":"plain"}]}`
	goOnMessage   = `{"type":"message","role":"user","content":[{"type":"input_text","text":"go on"}]}`
	secretThought = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"secret-reasoning"}`
)

func answerMessage(n int) string {
	return fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer %d"}]}`, n)
}

func audioRequest(items ...string) string {
	return `{"model":"gpt-6-luna","stream":true,"input":[` + strings.Join(items, ",") + `]}`
}

func (f *audioFixture) compaction(t *testing.T, thread, extra string, items ...string) (int, string) {
	t.Helper()
	headers := http.Header{}
	if thread != "" {
		headers = http.Header{"Session_id": {"one"}, "Thread-Id": {thread}}
	}
	return liteHTTPPost(t, f.compact.URL+"/backend-api/codex/responses/compact", `{"model":"gpt-6-luna",`+extra+`"input":[`+strings.Join(items, ",")+`]}`, headers)
}

// ownedAudio starts a chat with a recording that wire-account accepts; after
// that nobody accepts audio.
func ownedAudio(t *testing.T, items ...string) *audioFixture {
	t.Helper()
	f := newAudioFixture(t)
	f.set(func() { f.refuse = map[string]bool{} })
	if status, body := f.post(t, "one", audioRequest(append(items, heardMessage)...)); status != 200 {
		t.Fatalf("first turn: %d %s", status, body)
	}
	f.set(func() { f.refuse = map[string]bool{"wire-account": true, "backup-account": true} })
	return f
}

// Codex records skill texts and environment updates behind the prompt; the
// recording in front of them is still the user's current message (R4, R9).
func TestRecordingBeforeCodexContextIsStillNew(t *testing.T) {
	f := newAudioFixture(t)
	f.set(func() { f.refuse["backup-account"] = true })
	status, body := f.post(t, "one", audioRequest(heardMessage, `{"type":"message","role":"user","content":[{"type":"input_text","text":"<skill>\n<name>review</name>\nBODY\n</skill>"}]}`))
	if status != 400 || !strings.Contains(body, audioRefusalText) {
		t.Fatalf("recording with a skill: %d %s", status, body)
	}
	f.wantCalls(t, "wire-account", "backup-account")
}

// The only other account is out of quota: the account that refused just the
// audio answers the text, and a new recording gets the audio error (R4, R9).
func TestQuotaRefusalAfterAnAudioRefusal(t *testing.T) {
	setup := func(t *testing.T) *audioFixture {
		f := newAudioFixture(t)
		f.set(func() { f.exhausted["backup-account"] = true })
		return f
	}
	t.Run("old audio", func(t *testing.T) {
		f := setup(t)
		status, body := f.post(t, "one", audioThenText)
		f.wantNote(t, status, body)
		f.wantCalls(t, "wire-account", "backup-account", "wire-account")
	})
	t.Run("new audio", func(t *testing.T) {
		f := setup(t)
		if status, body := f.post(t, "one", audioTurn); status != 400 || !strings.Contains(body, audioRefusalText) {
			t.Fatalf("new audio: %d %s", status, body)
		}
		f.wantCalls(t, "wire-account", "backup-account")
	})
	t.Run("continuation", func(t *testing.T) {
		f := setup(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
		turn(`{"type":"response.create","model":"gpt-6-luna","input":[` + plainMessage + `]}`)
		got := turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[` + heardMessage + `,` + goOnMessage + `]}`)
		if !strings.Contains(got, "resp_4") {
			t.Fatalf("continuation: %s", got)
		}
		f.wantNote(t, 200, got)
		f.wantCalls(t, "wire-account", "wire-account", "backup-account", "wire-account")
	})
	// A connector call cannot be replayed elsewhere. That shows only after a
	// third account was selected, which must not keep its slot.
	t.Run("third account cannot take the conversation", func(t *testing.T) {
		const connector = `{"type":"mcp_call","id":"mcp_1","name":"read","arguments":"{}"}`
		f := setup(t)
		f.add(t, "third-account")
		ctx := context.Background()
		settings, err := f.store.LoadSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		one := 1
		settings.ProxyAccountStreamLimitOverride = &one
		if err := f.store.SaveSettings(ctx, settings); err != nil {
			t.Fatal(err)
		}
		status, body := f.post(t, "one", audioRequest(heardMessage, connector, answerMessage(1), goOnMessage))
		f.wantNote(t, status, body)
		f.wantCalls(t, "wire-account", "backup-account", "wire-account")
		f = setup(t)
		f.add(t, "third-account")
		if err := f.store.SaveSettings(ctx, settings); err != nil {
			t.Fatal(err)
		}
		if status, body := f.post(t, "one", audioRequest(plainMessage, connector, answerMessage(1), heardMessage)); status != 400 || !strings.Contains(body, audioRefusalText) {
			t.Fatalf("new audio: %d %s", status, body)
		}
		f.wantCalls(t, "wire-account", "backup-account")
		if status, body := f.post(t, "two", audioTurn); status != 200 {
			t.Fatalf("the third account kept its slot: %d %s", status, body)
		}
		if calls := f.calls(); calls[len(calls)-1] != "third-account" {
			t.Fatalf("calls: %v", calls)
		}
	})
	t.Run("compaction", func(t *testing.T) {
		f := setup(t)
		status, body := f.compaction(t, "", "", heardMessage)
		f.wantNote(t, status, body)
		f.wantCalls(t, "wire-account", "backup-account", "wire-account")
	})
}

// With notes the turn returns to the account that refused first, with its own
// encrypted reasoning; the chat keeps its owner (R9).
func TestNotesKeepTheOwnerAndItsState(t *testing.T) {
	t.Run("complete request", func(t *testing.T) {
		f := ownedAudio(t)
		status, body := f.post(t, "one", audioRequest(heardMessage, secretThought, answerMessage(1), goOnMessage))
		f.wantNote(t, status, body)
		f.wantCalls(t, "wire-account", "wire-account", "backup-account", "wire-account")
		if !strings.Contains(f.lastInput(), "secret-reasoning") {
			t.Fatal("the owner lost its reasoning")
		}
		if owner, err := f.store.GetContinuation(context.Background(), "wire-key", "resp_4", time.Now()); err != nil || owner.AccountID != "wire-account" {
			t.Fatalf("owner: %+v %v", owner.AccountID, err)
		}
	})
	for name, item := range map[string]string{
		"reasoning":  secretThought,
		"compaction": `{"type":"compaction","encrypted_content":"opaque"}`,
		"web search": `{"type":"web_search_call","id":"ws_1","status":"completed"}`,
	} {
		t.Run("continuation with "+name, func(t *testing.T) {
			f := ownedAudio(t, item)
			status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"previous_response_id":"resp_1","input":[`+goOnMessage+`]}`)
			f.wantNote(t, status, body)
			want := map[string]string{"reasoning": "secret-reasoning", "compaction": "opaque", "web search": "web_search_call"}[name]
			if calls := f.calls(); calls[len(calls)-1] != "wire-account" || strings.Count(f.lastInput(), want) != 1 {
				t.Fatalf("state changed: %v %s", calls, f.lastInput())
			}
		})
	}
	t.Run("bound state stays on a later quota refusal", func(t *testing.T) {
		f := ownedAudio(t, `{"type":"item_reference","id":"opaque"}`)
		f.textQuota = "wire-account"
		status, body := f.post(t, "one", `{"model":"gpt-6-luna","stream":true,"previous_response_id":"resp_1","input":[`+goOnMessage+`]}`)
		if status == 200 || slices.Contains(f.calls(), "backup-account") {
			t.Fatalf("bound state crossed accounts: %d %s %v", status, body, f.calls())
		}
	})
}

// Only the provider holds a `conversation`. What is stored here is a tail and
// must neither replace it nor move to another account (R3, R9).
func TestProviderConversationIsNotRebuilt(t *testing.T) {
	setup := func(t *testing.T) (*audioFixture, func(string) string) {
		f := newAudioFixture(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
		turn(`{"type":"response.create","model":"gpt-6-luna","conversation":"conv_1","input":[` + plainMessage + `]}`)
		return f, turn
	}
	next := `{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[` + heardMessage + `,` + goOnMessage + `]}`
	t.Run("refusal", func(t *testing.T) {
		f, turn := setup(t)
		if got := turn(next); !strings.Contains(got, "previous_response_not_found") {
			t.Fatalf("rebuilt from a tail: %s", got)
		}
		f.wantCalls(t, "wire-account", "wire-account")
	})
	t.Run("known refusal, then quota", func(t *testing.T) {
		f, turn := setup(t)
		if status, body := f.post(t, "other", audioTurn); status != 200 {
			t.Fatalf("teach the refusal: %d %s", status, body)
		}
		f.set(func() { f.exhausted["wire-account"] = true })
		if got := turn(next); !strings.Contains(got, "previous_response_not_found") {
			t.Fatalf("answer: %s", got)
		}
		f.wantCalls(t, "wire-account", "wire-account", "backup-account")
	})
}

// Compaction follows the rules of a turn: known refusers are not asked, the
// stored history is rewritten too, and notes do not block a later quota move.
func TestCompactionWithNotes(t *testing.T) {
	previous := `"previous_response_id":"resp_1",`
	t.Run("known refusers are not asked again", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.refuse["backup-account"] = true })
		for i, want := range []int{3, 4, 5} {
			status, body := f.compaction(t, "", "", heardMessage)
			f.wantNote(t, status, body)
			if got := len(f.calls()); got != want {
				t.Fatalf("compaction %d: %d calls, want %d", i, got, want)
			}
		}
	})
	t.Run("known owner, accepting account", func(t *testing.T) {
		f := newAudioFixture(t)
		if status, body := f.post(t, "one", audioRequest(plainMessage)); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
		if status, body := f.post(t, "two", audioTurn); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
		if status, body := f.compaction(t, "one", "", plainMessage, answerMessage(1), heardMessage); status != 200 || !strings.Contains(f.lastInput(), "input_audio") {
			t.Fatalf("%d %s", status, body)
		}
		f.wantCalls(t, "wire-account", "wire-account", "backup-account", "backup-account")
	})
	t.Run("audio in the stored history", func(t *testing.T) {
		f := ownedAudio(t)
		if err := f.store.UpdateAccountStickyOnly(context.Background(), "wire-account", true); err != nil {
			t.Fatal(err)
		}
		status, body := f.compaction(t, "one", previous, goOnMessage)
		f.wantNote(t, status, body)
		f.wantCalls(t, "wire-account", "wire-account", "wire-account")
	})
	t.Run("known refusers of stored audio are not asked again", func(t *testing.T) {
		f := ownedAudio(t)
		for i, want := range []int{4, 5, 6} {
			status, body := f.compaction(t, "one", previous, goOnMessage)
			f.wantNote(t, status, body)
			if got := len(f.calls()); got != want {
				t.Fatalf("compaction %d: %d calls, want %d", i, got, want)
			}
		}
	})
	t.Run("bound stored history", func(t *testing.T) {
		f := ownedAudio(t, `{"type":"item_reference","id":"opaque"}`)
		status, body := f.compaction(t, "one", previous, goOnMessage)
		f.wantNote(t, status, body)
		if !strings.Contains(f.lastInput(), "opaque") || slices.Contains(f.calls(), "backup-account") {
			t.Fatalf("bound state: %v %s", f.calls(), f.lastInput())
		}
	})
	t.Run("quota after a turn with notes", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.refuse["backup-account"] = true })
		status, body := f.post(t, "one", audioRequest(heardMessage, goOnMessage))
		f.wantNote(t, status, body)
		f.set(func() { f.exhausted["wire-account"] = true })
		status, body = f.compaction(t, "one", "", heardMessage, goOnMessage, answerMessage(3), goOnMessage)
		f.wantNote(t, status, body)
		if calls := f.calls(); calls[len(calls)-1] != "backup-account" {
			t.Fatalf("calls: %v", calls)
		}
	})
	for name, extra := range map[string]string{"complete": "", "continuation": previous} {
		t.Run("quota of the text, "+name, func(t *testing.T) {
			f := ownedAudio(t)
			f.textQuota = "wire-account"
			items := []string{goOnMessage}
			if extra == "" {
				items = []string{heardMessage, answerMessage(1), goOnMessage}
			}
			status, body := f.compaction(t, "one", extra, items...)
			f.wantNote(t, status, body)
			if calls := f.calls(); calls[len(calls)-1] != "backup-account" {
				t.Fatalf("calls: %v", calls)
			}
		})
	}
}

// A server error is not a refusal, even with the refusal's text (R1).
func TestCompactionServerErrorDoesNotMove(t *testing.T) {
	f := newAudioFixture(t)
	f.httpStatus = 500
	if status, body := f.compaction(t, "", "", heardMessage); status < 500 {
		t.Fatalf("%d %s", status, body)
	}
	f.wantCalls(t, "wire-account")
}

// A finished compaction's trigger must not travel inside a moved history.
func TestFinishedCompactionTriggerIsNotReplayed(t *testing.T) {
	f := newAudioFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
	turn(`{"type":"response.create","model":"gpt-6-luna","input":[` + plainMessage + `]}`)
	turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_1","input":[{"type":"compaction_trigger"}]}`)
	f.set(func() { f.exhausted["wire-account"] = true })
	if got := turn(`{"type":"response.create","model":"gpt-6-luna","previous_response_id":"resp_2","input":[` + goOnMessage + `]}`); !strings.Contains(got, "previous_response_not_found") {
		t.Fatalf("answer: %s", got)
	}
	f.wantCalls(t, "wire-account", "wire-account", "wire-account")
}

type tierCatalog struct{}

func (tierCatalog) FilterAccounts(s application.ModelCatalogSelection) application.ModelCatalogSelectionResult {
	result := application.ModelCatalogSelectionResult{EffectiveTier: s.ServiceTier, Candidates: s.Candidates}
	if len(s.Candidates) == 1 && s.Candidates[0].ID == "backup-account" {
		result.EffectiveTier = "" // This account does not serve the tier.
	}
	return result
}

// Each account gets the service tier it serves, also when the turn returns.
func TestMovedAudioTurnUsesTheTierOfItsAccount(t *testing.T) {
	tier := func(body string) bool { return strings.Contains(body, `"service_tier":"priority"`) }
	for name, owned := range map[string]bool{"new chat": false, "owned chat": true} {
		t.Run(name, func(t *testing.T) {
			f := newAudioFixture(t)
			f.proxy.Catalog = tierCatalog{}
			if owned {
				if status, body := f.post(t, "one", audioRequest(plainMessage)); status != 200 {
					t.Fatalf("%d %s", status, body)
				}
			}
			if status, body := f.post(t, "one", strings.Replace(audioTurn, `"stream":true`, `"stream":true,"service_tier":"priority"`, 1)); status != 200 {
				t.Fatalf("%d %s", status, body)
			}
			if n := len(f.bodies); !tier(f.bodies[n-2]) || strings.Contains(f.bodies[n-1], "service_tier") {
				t.Fatalf("tiers: %s\nmoved: %s", f.bodies[n-2], f.bodies[n-1])
			}
		})
	}
	t.Run("returned", func(t *testing.T) {
		f := newAudioFixture(t)
		f.proxy.Catalog = tierCatalog{}
		f.set(func() { f.exhausted["backup-account"] = true })
		status, body := f.post(t, "one", strings.Replace(audioThenText, `"stream":true`, `"stream":true,"service_tier":"priority"`, 1))
		f.wantNote(t, status, body)
		if !tier(f.bodies[len(f.bodies)-1]) {
			t.Fatalf("the first account lost its tier: %s", f.bodies[len(f.bodies)-1])
		}
	})
}

// An accepting account that is only busy is worth a retry, not a 400 (R4).
func TestBusyAcceptingAccountIsNotAnAudioRefusal(t *testing.T) {
	f := newAudioFixture(t)
	ctx := context.Background()
	settings, err := f.store.LoadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	one := 1
	settings.ProxyAccountStreamLimitOverride = &one
	if err := f.store.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if status, body := f.post(t, "one", audioRequest(plainMessage)); status != 200 {
		t.Fatalf("%d %s", status, body)
	}
	done := make(chan int, 1)
	go func() {
		status, _ := f.post(t, "two", strings.Replace(audioTurn, "listen", "HOLD", 1))
		done <- status
	}()
	for deadline := time.Now().Add(5 * time.Second); len(f.calls()) < 3 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	status, body := f.post(t, "one", audioTurn)
	close(f.hold)
	if held := <-done; held != 200 {
		t.Fatalf("held turn: %d", held)
	}
	if status != 429 || !strings.Contains(body, "account_stream_cap") {
		t.Fatalf("busy account: %d %s", status, body)
	}
}

// A moved chat stores what the new account got: the former owner's encrypted
// reasoning must not reach it later, its own must stay (R3, R11).
func TestMovedChatForgetsTheReasoningOfItsFormerAccount(t *testing.T) {
	next := func(id string, items ...string) string {
		return `{"model":"gpt-6-luna","stream":true,"previous_response_id":"` + id + `","input":[` + strings.Join(items, ",") + `]}`
	}
	send := func(t *testing.T, f *audioFixture, body string) {
		t.Helper()
		if status, answer := f.post(t, "one", body); status != 200 {
			t.Fatalf("%d %s", status, answer)
		}
	}
	check := func(t *testing.T, f *audioFixture, status int, body string) {
		t.Helper()
		f.wantNote(t, status, body)
		if calls := f.calls(); calls[len(calls)-1] != "backup-account" {
			t.Fatalf("calls: %v", calls)
		}
		for i, account := range f.accounts {
			if account == "backup-account" && strings.Contains(f.inputs[i], "secret-reasoning") {
				t.Fatalf("call %d has the former account's reasoning: %s", i+1, f.inputs[i])
			}
		}
	}
	audioMove := func(t *testing.T) *audioFixture {
		f := ownedAudio(t, secretThought)
		f.set(func() { delete(f.refuse, "backup-account") })
		send(t, f, next("resp_1", goOnMessage))
		return f
	}
	refuse := func(f *audioFixture) { f.set(func() { f.refuse["backup-account"] = true }) }
	t.Run("audio move", func(t *testing.T) {
		f := audioMove(t)
		refuse(f)
		status, body := f.post(t, "one", next("resp_3", goOnMessage))
		check(t, f, status, body)
	})
	t.Run("quota move", func(t *testing.T) {
		f := ownedAudio(t, secretThought)
		f.set(func() { f.refuse = map[string]bool{}; f.exhausted["wire-account"] = true })
		send(t, f, next("resp_1", goOnMessage))
		refuse(f)
		status, body := f.post(t, "one", next("resp_3", goOnMessage))
		check(t, f, status, body)
	})
	t.Run("quota move without an owner", func(t *testing.T) {
		f := newAudioFixture(t)
		f.set(func() { f.refuse = map[string]bool{}; f.exhausted["wire-account"] = true })
		send(t, f, audioRequest(secretThought, heardMessage))
		refuse(f)
		status, body := f.post(t, "one", next("resp_2", goOnMessage))
		check(t, f, status, body)
	})
	t.Run("compaction", func(t *testing.T) {
		f := audioMove(t)
		refuse(f)
		status, body := f.compaction(t, "one", `"previous_response_id":"resp_3",`, goOnMessage)
		check(t, f, status, body)
	})
	t.Run("own reasoning stays", func(t *testing.T) {
		f := audioMove(t)
		send(t, f, next("resp_3", strings.ReplaceAll(secretThought, "secret-reasoning", "own-thought"), goOnMessage))
		refuse(f)
		status, body := f.post(t, "one", next("resp_4", goOnMessage))
		check(t, f, status, body)
		if !strings.Contains(f.lastInput(), "own-thought") {
			t.Fatal("the account lost its own reasoning")
		}
	})
}

// Only one account may do security work: the chat stays there without the old
// audio, and a new recording gets the audio error instead of 503 (R4, R9).
func TestSecurityWorkTurnContinuesWithoutOldAudio(t *testing.T) {
	f := newAudioFixture(t)
	f.set(func() { f.refuse["backup-account"] = true })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, err := f.store.GetAccount(ctx, "wire-account")
	if err != nil {
		t.Fatal(err)
	}
	account.SecurityWorkAuthorized = true
	if err := f.store.SaveAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.server.URL, "http")+"/backend-api/codex/responses", &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization": {"Bearer synthetic-key"}, "User-Agent": {"codex_cli_rs/0.156.0"}, domain.RequiredCapabilityHeader: {domain.TrustedCyberCapability}}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseNow()
	turn := wsTurn(t, ctx, client)
	frame := func(body string) string {
		return strings.Replace(body, `{"model"`, `{"type":"response.create","model"`, 1)
	}
	got := turn(frame(audioThenText))
	if !strings.Contains(got, "response.completed") {
		t.Fatalf("old audio: %s", got)
	}
	f.wantNote(t, 200, got)
	if got := turn(frame(audioTurn)); !strings.Contains(got, audioRefusalText) {
		t.Fatalf("new audio: %s", got)
	}
	f.wantCalls(t, "wire-account", "wire-account", "wire-account")
}

const otherAudioPart = `{"type":"input_audio","audio_url":"data:audio/wav;base64,BBBB"}`

var otherHeardMessage = strings.Replace(heardMessage, audioPart, otherAudioPart, 1)

// accepts lets every account take audio and ends the hour in which
// wire-account counts as refusing, through a chat of another session.
func (f *audioFixture) accepts(t *testing.T) {
	t.Helper()
	f.set(func() { f.refuse = map[string]bool{} })
	status, body := liteHTTPPost(t, f.server.URL+"/backend-api/codex/responses", audioRequest(otherHeardMessage), http.Header{"Session_id": {"other"}, "Thread-Id": {"other"}})
	if calls := f.calls(); status != 200 || calls[len(calls)-1] != "wire-account" || !strings.Contains(f.lastInput(), otherAudioPart) {
		t.Fatalf("accepted recording: %d %s %v", status, body, calls)
	}
}

func (f *audioFixture) refuses() {
	f.set(func() { f.refuse = map[string]bool{"wire-account": true, "backup-account": true} })
}

// once checks that the request was answered with a note by one attempt.
func (f *audioFixture) once(t *testing.T, account string, send func() (int, string)) {
	t.Helper()
	before := len(f.calls())
	status, body := send()
	f.wantNote(t, status, body)
	if calls := f.calls()[before:]; !slices.Equal(calls, []string{account}) {
		t.Fatalf("attempts: %v, want one on %s", calls, account)
	}
}

// Codex sends the raw recording in every request. A chat that went on without
// it is not asked about it again, whatever the accounts take by then (R12).
func TestChatIsNotAskedAgainAboutOmittedAudio(t *testing.T) {
	const firstTurn = 3 // Both accounts refuse, then the note.
	noted := func(t *testing.T) *audioFixture {
		f := newAudioFixture(t)
		f.refuses()
		status, body := f.post(t, "one", audioRequest(heardMessage, goOnMessage))
		f.wantNote(t, status, body)
		if calls := f.calls(); len(calls) != firstTurn {
			t.Fatalf("first turn: %v", calls)
		}
		return f
	}
	next := func(f *audioFixture, t *testing.T, items ...string) func() (int, string) {
		return func() (int, string) {
			return f.post(t, "one", audioRequest(append([]string{heardMessage, goOnMessage, answerMessage(firstTurn), goOnMessage}, items...)...))
		}
	}
	t.Run("after the hour, still refused", func(t *testing.T) {
		f := noted(t)
		f.accepts(t)
		f.refuses()
		f.once(t, "wire-account", next(f, t))
		f.once(t, "wire-account", next(f, t))
	})
	t.Run("after the hour, accepted again", func(t *testing.T) {
		f := noted(t)
		f.accepts(t)
		f.once(t, "wire-account", next(f, t))
	})
	t.Run("a sub-agent of the chat", func(t *testing.T) {
		f := noted(t)
		f.accepts(t)
		f.refuses()
		f.once(t, "wire-account", func() (int, string) {
			return f.post(t, "sub-agent", audioRequest(heardMessage, goOnMessage))
		})
	})
	t.Run("compaction", func(t *testing.T) {
		f := noted(t)
		f.accepts(t)
		f.refuses()
		f.once(t, "wire-account", func() (int, string) {
			return f.compaction(t, "one", "", heardMessage, goOnMessage, answerMessage(firstTurn), goOnMessage)
		})
	})
	t.Run("learned by a compaction", func(t *testing.T) {
		f := newAudioFixture(t)
		f.refuses()
		status, body := liteHTTPPost(t, f.server.URL+"/backend-api/codex/responses", audioRequest(plainMessage), http.Header{"Session_id": {"one"}, "Thread-Id": {"one"}})
		if status != 200 {
			t.Fatalf("first turn: %d %s", status, body)
		}
		status, body = f.compaction(t, "one", "", plainMessage, answerMessage(1), heardMessage)
		f.wantNote(t, status, body)
		f.accepts(t)
		f.refuses()
		f.once(t, "wire-account", func() (int, string) { return f.post(t, "one", audioRequest(plainMessage, heardMessage, goOnMessage)) })
	})
	t.Run("a new recording is offered", func(t *testing.T) {
		f := noted(t)
		f.accepts(t)
		status, body := next(f, t, answerMessage(4), otherHeardMessage)()
		if input := f.lastInput(); status != 200 || strings.Count(input, "Audio omitted") != 1 || strings.Contains(input, audioPart) || !strings.Contains(input, otherAudioPart) {
			t.Fatalf("new recording: %d %s, upstream %s", status, body, input)
		}
		f.refuses()
		if status, body := next(f, t, answerMessage(4), otherHeardMessage)(); status != 400 || !strings.Contains(body, audioRefusalText) {
			t.Fatalf("new recording nobody takes: %d %s", status, body)
		}
	})
	t.Run("the same recording sent again", func(t *testing.T) {
		f := noted(t)
		f.accepts(t)
		again := []string{answerMessage(4), heardMessage}
		if status, body := next(f, t, again...)(); status != 200 || strings.Count(f.lastInput(), audioPart) != 1 || strings.Count(f.lastInput(), "Audio omitted") != 1 {
			t.Fatalf("repeated recording: %d %s, upstream %s", status, body, f.lastInput())
		}
		// The model heard it, so the chat keeps it from now on.
		if status, body := next(f, t, append(again, answerMessage(5), goOnMessage)...)(); status != 200 || strings.Contains(f.lastInput(), "Audio omitted") || strings.Count(f.lastInput(), audioPart) != 2 {
			t.Fatalf("heard recording: %d %s, upstream %s", status, body, f.lastInput())
		}
	})
	t.Run("the same recording, then a broken answer", func(t *testing.T) {
		f := noted(t)
		f.accepts(t)
		again := []string{answerMessage(4), heardMessage}
		f.set(func() { f.breaking = true })
		if _, body := next(f, t, again...)(); !strings.Contains(body, "response.output_item.done") {
			t.Fatalf("broken answer: %s", body)
		}
		f.set(func() { f.breaking = false })
		if status, body := next(f, t, append(again, goOnMessage)...)(); status != 200 || strings.Contains(f.lastInput(), "Audio omitted") || strings.Count(f.lastInput(), audioPart) != 2 {
			t.Fatalf("heard recording: %d %s, upstream %s", status, body, f.lastInput())
		}
	})
	t.Run("a tool reads the recording again", func(t *testing.T) {
		tool := func(id string) []string {
			return []string{`{"type":"function_call","call_id":"` + id + `","name":"view","arguments":"{}"}`, `{"type":"function_call_output","call_id":"` + id + `","output":[{"type":"input_text","text":"frame"},` + audioPart + `]}`}
		}
		f := newAudioFixture(t)
		f.refuses()
		chat := append([]string{plainMessage}, tool("c1")...)
		status, body := f.post(t, "one", audioRequest(chat...))
		f.wantNote(t, status, body)
		f.accepts(t)
		chat = append(append(chat, answerMessage(firstTurn), goOnMessage), tool("c2")...)
		if status, body := f.post(t, "one", audioRequest(chat...)); status != 200 || strings.Count(f.lastInput(), audioPart) != 1 || strings.Count(f.lastInput(), "Audio omitted") != 1 {
			t.Fatalf("new tool result: %d %s, upstream %s", status, body, f.lastInput())
		}
	})
	t.Run("clients without a session", func(t *testing.T) {
		for _, header := range []string{"", "X-Session-Affinity"} {
			post := func(f *audioFixture, chat, body string) (int, string) {
				headers := http.Header{}
				if header != "" {
					headers.Set(header, chat)
				}
				return liteHTTPPost(t, f.server.URL+"/v1/responses", body, headers)
			}
			f := newAudioFixture(t)
			f.refuses()
			status, body := post(f, "A", audioRequest(heardMessage, goOnMessage))
			f.wantNote(t, status, body)
			f.accepts(t)
			if status, body := post(f, "B", audioRequest(plainMessage, answerMessage(1), heardMessage, answerMessage(2), goOnMessage)); status != 200 || !strings.Contains(f.lastInput(), audioPart) || strings.Contains(f.lastInput(), "Audio omitted") {
				t.Fatalf("%q: another chat lost its recording: %d %s, upstream %s", header, status, body, f.lastInput())
			}
		}
	})
	t.Run("another session", func(t *testing.T) {
		f := noted(t)
		f.accepts(t)
		status, body := liteHTTPPost(t, f.server.URL+"/backend-api/codex/responses", audioRequest(heardMessage, goOnMessage), http.Header{"Session_id": {"third"}, "Thread-Id": {"third"}})
		if status != 200 || !strings.Contains(f.lastInput(), audioPart) {
			t.Fatalf("a chat that heard nothing yet: %d %s, upstream %s", status, body, f.lastInput())
		}
	})
}

// The owner record of a chat can be evicted. The chat then stays with its
// prompt cache: recordings it already lives without must not steer it away.
func TestOmittedAudioDoesNotChangeTheAccount(t *testing.T) {
	f := newAudioFixture(t)
	bound := func(items ...string) string {
		return strings.Replace(audioRequest(append([]string{`{"type":"item_reference","id":"opaque"}`, heardMessage, goOnMessage}, items...)...), `"stream":true`, `"stream":true,"prompt_cache_key":"one"`, 1)
	}
	status, body := f.post(t, "one", bound())
	f.wantNote(t, status, body)
	f.wantCalls(t, "wire-account", "wire-account")
	ctx := context.Background()
	owner, err := f.store.GetContinuation(ctx, "wire-key", "resp_2", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	owner.ResponseID = "resp_unrelated"
	if err := f.store.SaveContinuation(ctx, owner, domain.ContinuationBounds{MaxRecords: 1, MaxContextBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.GetContinuation(ctx, "wire-key", "resp_2", time.Now()); err == nil {
		t.Fatal("the owner record is still there")
	}
	f.once(t, "wire-account", func() (int, string) { return f.post(t, "one", bound(answerMessage(2), goOnMessage)) })
}

// A recording that is not sent takes no room in a compaction and does not
// choose the transport (R12).
func TestOmittedAudioDoesNotCount(t *testing.T) {
	recording := func(size int) string {
		return strings.Replace(heardMessage, "AA==", strings.Repeat("A", size), 1)
	}
	t.Run("compaction keeps the whole chat", func(t *testing.T) {
		f := newAudioFixture(t)
		f.refuses()
		big := recording(600_000)
		status, body := f.post(t, "one", audioRequest(big, goOnMessage))
		f.wantNote(t, status, body)
		var chat []string
		for i := range 40 {
			chat = append(chat, strings.Replace(plainMessage, "plain", fmt.Sprintf("turn-%d %s", i, strings.Repeat("x", 5000)), 1), answerMessage(i))
		}
		for name, items := range map[string][]string{
			"in the middle": slices.Concat(chat[:60], []string{big, answerMessage(100)}, chat[60:]),
			"at the end":    append(slices.Clone(chat), big),
		} {
			f.once(t, "wire-account", func() (int, string) { return f.compaction(t, "one", "", items...) })
			if turns := strings.Count(f.lastInput(), "turn-"); turns != 40 || strings.Contains(f.lastInput(), "[compact trim]") {
				t.Fatalf("%s: %d of 40 turns", name, turns)
			}
		}
	})
	t.Run("WebSocket chat keeps its connection", func(t *testing.T) {
		f := newAudioFixture(t)
		f.refuses()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		turn := wsTurn(t, ctx, interruptConnection(t, ctx, f.server, "/backend-api/codex/responses"))
		send := func(previous string, items ...string) {
			t.Helper()
			before := len(f.calls())
			got := turn(`{"type":"response.create","model":"gpt-6-luna",` + previous + `"input":[` + strings.Join(items, ",") + `]}`)
			if !strings.Contains(got, "response.completed") {
				t.Fatalf("turn: %.300s", got)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if used := f.uplinks[len(f.uplinks)-1]; used != "websocket" || len(f.inputs[len(f.inputs)-1]) > 10_000 {
				t.Fatalf("call %d went over %s with %d bytes", before, used, len(f.inputs[len(f.inputs)-1]))
			}
		}
		big := recording(15 << 20)
		send("", big, goOnMessage)
		send(fmt.Sprintf(`"previous_response_id":"resp_%d",`, len(f.calls())), goOnMessage)
		send("", big, goOnMessage, answerMessage(3), goOnMessage)
		send(fmt.Sprintf(`"previous_response_id":"resp_%d",`, len(f.calls())), goOnMessage)
	})
}

// A sub-agent may land on an account that refuses what the main chat's account
// accepted. Going on without the recording concerns only the sub-agent (R12).
func TestSubAgentDoesNotTakeARecordingFromItsMainChat(t *testing.T) {
	const bound = `{"type":"item_reference","id":"opaque"}`
	for name, tc := range map[string]struct {
		history []string
		steer   func(*testing.T, *audioFixture)
	}{
		"bound chat": {[]string{bound, heardMessage}, func(t *testing.T, f *audioFixture) {
			for id, policy := range map[string]string{"wire-account": "normal", "backup-account": "burn_first"} {
				account, err := f.store.GetAccount(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				account.RoutingPolicy = policy
				if err := f.store.SaveAccount(t.Context(), account); err != nil {
					t.Fatal(err)
				}
			}
		}},
		"account full for new threads": {[]string{heardMessage}, func(t *testing.T, f *audioFixture) {
			reset := time.Now().Add(time.Hour)
			if err := f.store.SaveAccountQuota(t.Context(), domain.AccountQuota{AccountID: "wire-account", Window: "primary", UsedPercent: 100, ResetAt: &reset, ObservedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAudioFixture(t)
			f.set(func() { f.refuse = map[string]bool{"backup-account": true} })
			if status, body := f.post(t, "one", audioRequest(tc.history...)); status != 200 || !strings.Contains(f.lastInput(), audioPart) {
				t.Fatalf("main chat: %d %s", status, body)
			}
			tc.steer(t, f)
			status, body := f.post(t, "sub-agent", audioRequest(append(slices.Clone(tc.history), goOnMessage)...))
			f.wantNote(t, status, body)
			f.once(t, "backup-account", func() (int, string) {
				return f.post(t, "sub-agent", audioRequest(append(slices.Clone(tc.history), goOnMessage, answerMessage(9), goOnMessage)...))
			})
			status, body = f.post(t, "one", audioRequest(append(slices.Clone(tc.history), answerMessage(1), goOnMessage)...))
			if calls := f.calls(); status != 200 || calls[len(calls)-1] != "wire-account" || !strings.Contains(f.lastInput(), audioPart) || strings.Contains(f.lastInput(), "Audio omitted") {
				t.Fatalf("the main chat lost its recording: %d %s, %v, upstream %s", status, body, calls, f.lastInput())
			}
		})
	}
}
