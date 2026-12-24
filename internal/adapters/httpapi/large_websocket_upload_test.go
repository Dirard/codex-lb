package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/application"
	"github.com/coder/websocket"
)

// lateProvider is the real adapter, which needs the store of the fixture.
type lateProvider struct{ *provider.Adapter }

// largeChats stands in for ChatGPT with its announced message size.
type largeChats struct {
	server   *httptest.Server
	store    *sqlite.Store
	log      chan string
	announce string
	// interrupt ends a WebSocket turn instead of an answer.
	interrupt func(connection *websocket.Conn, message io.Reader) bool
	refuse    func(w http.ResponseWriter) // answers a WebSocket handshake
	unsigned  atomic.Int32                // HTTP requests to answer with 401
	deaf      atomic.Bool                 // the account does not accept audio

	mu    sync.Mutex
	turns []largeTurn
	hang  chan struct{} // closed to drop the connections
}

type largeTurn struct {
	transport, previous string
	size, connection    int
}

func newLargeChats(t *testing.T) *largeChats {
	t.Helper()
	f := &largeChats{log: make(chan string, 64), announce: "134217728", hang: make(chan struct{})}
	upstream := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(upstream.Close)
	adapter := &lateProvider{}
	f.server, f.store, _ = wireFixtureWithProxyConfig(t, adapter, application.ProxyConfig{MaxStreams: 4, MaxQueued: 4, QueueTimeout: time.Second})
	adapter.Adapter = provider.New(f.store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL, Logger: slog.New(slog.NewTextHandler(f, nil))})
	t.Cleanup(func() { adapter.Close() })
	return f
}

func (f *largeChats) Write(line []byte) (int, error) {
	f.log <- string(line)
	return len(line), nil
}

func (f *largeChats) waitLog(t *testing.T, want string) {
	t.Helper()
	for {
		select {
		case line := <-f.log:
			if strings.Contains(line, want) {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no log line with %q", want)
		}
	}
}

func (f *largeChats) answer(transport string, connection int, body []byte) string {
	var request struct {
		Previous string `json:"previous_response_id"`
	}
	_ = json.Unmarshal(body, &request)
	if f.deaf.Load() && bytes.Contains(body, []byte("input_audio")) {
		return fmt.Sprintf(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"invalid_value","param":"input","message":%q}}`, audioRefusalText)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turns = append(f.turns, largeTurn{transport, request.Previous, len(body), connection})
	return fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`, len(f.turns))
}

var largeConnections struct {
	sync.Mutex
	last int
}

func (f *largeChats) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") == "" {
		body, _ := io.ReadAll(r.Body)
		if f.unsigned.Add(-1) >= 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", f.answer("http", 0, body))
		return
	}
	if f.refuse != nil {
		f.refuse(w)
		return
	}
	largeConnections.Lock()
	largeConnections.last++
	number := largeConnections.last
	largeConnections.Unlock()
	w.Header().Set("X-Codex-Websocket-Max-Message-Bytes", f.announce)
	connection, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer connection.CloseNow()
	connection.SetReadLimit(-1)
	f.mu.Lock()
	hang := f.hang
	f.mu.Unlock()
	go func() {
		select {
		case <-hang:
			_ = connection.Close(websocket.StatusGoingAway, "")
		case <-r.Context().Done():
		}
	}()
	for {
		_, message, err := connection.Reader(context.Background())
		if err != nil {
			return
		}
		if f.interrupt != nil && f.interrupt(connection, message) {
			return
		}
		body, err := io.ReadAll(message)
		if err != nil {
			return
		}
		_ = connection.Write(context.Background(), websocket.MessageText, []byte(f.answer("websocket", number, body)))
	}
}

// dropConnections closes every connection as ChatGPT does between two turns.
func (f *largeChats) dropConnections() {
	f.mu.Lock()
	defer f.mu.Unlock()
	close(f.hang)
	f.hang = make(chan struct{})
}

func (f *largeChats) seen() []largeTurn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]largeTurn(nil), f.turns...)
}

func (f *largeChats) dial(t *testing.T, ctx context.Context) (*websocket.Conn, string) {
	t.Helper()
	conn, handshake, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.server.URL, "http")+"/backend-api/codex/responses", &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization": {"Bearer synthetic-key"}, "User-Agent": {"codex_cli_rs/0.177.3"}, "Thread-Id": {"large-thread"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn, handshake.Header.Get("X-Codex-WebSocket-Max-Message-Bytes")
}

func (f *largeChats) usage(t *testing.T) (requests, tokens int64, uncertain int) {
	t.Helper()
	totals, err := f.store.UsageTotals(context.Background(), "wire-key", "wire-account")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := f.store.ListReservationsNeedingReconciliation(context.Background(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	return totals.RequestCount, totals.Usage.InputTokens + totals.Usage.OutputTokens, len(pending)
}

func largeCreate(size int, previous string) string {
	if previous != "" {
		return fmt.Sprintf(`{"type":"response.create","model":"gpt-6-sol","previous_response_id":%q,"input":%q}`, previous, strings.Repeat("d", size))
	}
	return fmt.Sprintf(`{"type":"response.create","model":"gpt-6-sol","input":%q}`, strings.Repeat("h", size))
}

const largeHistory = 20 << 20

func TestLargeChatReturnsToDeltasAfterALostConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	f := newLargeChats(t)
	client, hint := f.dial(t, ctx)
	if hint != "67108864" { // The memory share of a key in this fixture is less than 128 MiB.
		t.Fatalf("advertised %q", hint)
	}
	interruptWrite(t, ctx, client, largeCreate(largeHistory, ""))
	interruptExpect(t, ctx, client, "response.completed")
	interruptWrite(t, ctx, client, largeCreate(10, "resp_1"))
	interruptExpect(t, ctx, client, "response.completed")

	f.dropConnections()
	f.waitLog(t, "close_code=1001")
	interruptWrite(t, ctx, client, largeCreate(10, "resp_2"))
	if failure := interruptExpect(t, ctx, client, "error"); !bytes.Contains(failure, []byte("previous_response_not_found")) || !bytes.Contains(failure, []byte(`"status":409`)) {
		t.Fatalf("lost connection: %s", failure)
	}
	if turns := f.seen(); len(turns) != 2 {
		t.Fatalf("the provider was asked about a lost response: %+v", turns)
	}
	interruptWrite(t, ctx, client, largeCreate(largeHistory, ""))
	interruptExpect(t, ctx, client, "response.completed")
	interruptWrite(t, ctx, client, largeCreate(10, "resp_3"))
	interruptExpect(t, ctx, client, "response.completed")

	turns := f.seen()
	if len(turns) != 4 {
		t.Fatalf("turns %+v", turns)
	}
	for i, turn := range turns {
		full := i%2 == 0
		if turn.transport != "websocket" || full != (turn.size > largeHistory) || full != (turn.previous == "") {
			t.Fatalf("turn %d: %+v", i+1, turn)
		}
	}
	if turns[0].connection != turns[1].connection || turns[1].connection == turns[2].connection || turns[2].connection != turns[3].connection {
		t.Fatalf("connections %+v", turns)
	}
	if requests, tokens, uncertain := f.usage(t); tokens != 20 || uncertain != 0 {
		t.Fatalf("requests=%d tokens=%d uncertain=%d", requests, tokens, uncertain)
	}
}

func TestLargeHistoryThatChatGPTDoesNotTakeUsesHTTPOnce(t *testing.T) {
	for _, test := range []struct {
		name, announce string
		interrupt      func(*websocket.Conn, io.Reader) bool
		uploads        int
		hint           string
	}{
		{"incomplete upload", "134217728", func(connection *websocket.Conn, message io.Reader) bool {
			_, _ = io.CopyN(io.Discard, message, 1<<20)
			connection.CloseNow()
			return true
		}, 1, "14680064"},
		{"refused by size", "134217728", func(connection *websocket.Conn, message io.Reader) bool {
			_, _ = io.Copy(io.Discard, message)
			_ = connection.Close(websocket.StatusMessageTooBig, "")
			return true
		}, 1, "14680064"},
		{"smaller size announced", "16777216", nil, 0, "16777216"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			f := newLargeChats(t)
			uploads := 0
			f.announce = test.announce
			f.interrupt = func(connection *websocket.Conn, message io.Reader) bool {
				if test.interrupt == nil {
					return false
				}
				uploads++
				return test.interrupt(connection, message)
			}
			client, _ := f.dial(t, ctx)
			for turn := 1; turn <= 2; turn++ {
				interruptWrite(t, ctx, client, largeCreate(largeHistory, ""))
				interruptExpect(t, ctx, client, "response.completed")
				turns := f.seen()
				if len(turns) != turn || turns[turn-1].transport != "http" || turns[turn-1].size < largeHistory || uploads != test.uploads {
					t.Fatalf("turn %d: uploads=%d %+v", turn, uploads, turns)
				}
			}
			// The answer over HTTP has no connection to continue on.
			interruptWrite(t, ctx, client, largeCreate(10, "resp_2"))
			if failure := interruptExpect(t, ctx, client, "error"); !bytes.Contains(failure, []byte("previous_response_not_found")) {
				t.Fatalf("continued an HTTP answer: %s", failure)
			}
			if _, hint := f.dial(t, ctx); hint != test.hint {
				t.Fatalf("advertised %q, want %q", hint, test.hint)
			}
			if requests, tokens, uncertain := f.usage(t); requests != 2 || tokens != 10 || uncertain != 0 {
				t.Fatalf("requests=%d tokens=%d uncertain=%d", requests, tokens, uncertain)
			}
		})
	}
}

func TestLargeHistoryUsesHTTPWhenNoWebSocketOpens(t *testing.T) {
	for name, refuse := range map[string]func(http.ResponseWriter){
		"unavailable": func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
		"dropped":     func(http.ResponseWriter) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			f := newLargeChats(t)
			var handshakes atomic.Int32
			f.refuse = func(w http.ResponseWriter) {
				handshakes.Add(1)
				refuse(w)
			}
			client, _ := f.dial(t, ctx)
			for range 2 {
				interruptWrite(t, ctx, client, largeCreate(largeHistory, ""))
				interruptExpect(t, ctx, client, "response.completed")
			}
			if turns := f.seen(); len(turns) != 2 || turns[0].transport != "http" || turns[1].transport != "http" || handshakes.Load() != 1 {
				t.Fatalf("handshakes=%d %+v", handshakes.Load(), turns)
			}
			if _, hint := f.dial(t, ctx); hint != "14680064" {
				t.Fatalf("advertised %q", hint)
			}
			if requests, tokens, uncertain := f.usage(t); requests != 2 || tokens != 10 || uncertain != 0 {
				t.Fatalf("requests=%d tokens=%d uncertain=%d", requests, tokens, uncertain)
			}
		})
	}
}

// Audio prefers a WebSocket also for clients over HTTP, which is where the
// lower hint sends Codex after a failure.
func TestLargeAudioHistoryOverHTTPSurvivesFailedUploads(t *testing.T) {
	f := newLargeChats(t)
	var uploads atomic.Int32
	f.interrupt = func(connection *websocket.Conn, message io.Reader) bool {
		if uploads.Add(1) == 1 {
			return false
		}
		_, _ = io.CopyN(io.Discard, message, 1<<20)
		connection.CloseNow()
		return true
	}
	body := fmt.Sprintf(`{"model":"gpt-6-sol","stream":true,"store":false,"input":[{"type":"message","role":"user","content":[{"type":"input_audio","input_audio":{"data":%q,"format":"wav"}}]}]}`, strings.Repeat("A", largeHistory))
	for turn, want := range []struct {
		transport string
		uploads   int32
	}{{"websocket", 1}, {"http", 2}, {"http", 2}} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.server.URL+"/backend-api/codex/responses", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header = http.Header{"Authorization": {"Bearer synthetic-key"}, "Content-Type": {"application/json"}, "User-Agent": {"codex_cli_rs/0.177.3"}, "Thread-Id": {"large-thread"}}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		answer, _ := io.ReadAll(response.Body)
		response.Body.Close()
		turns := f.seen()
		if response.StatusCode != http.StatusOK || !bytes.Contains(answer, []byte("response.completed")) || len(turns) != turn+1 || turns[turn].transport != want.transport || uploads.Load() != want.uploads {
			t.Fatalf("turn %d: status=%d uploads=%d %+v %.300s", turn+1, response.StatusCode, uploads.Load(), turns, answer)
		}
	}
	if requests, tokens, uncertain := f.usage(t); requests != 3 || tokens != 15 || uncertain != 0 {
		t.Fatalf("requests=%d tokens=%d uncertain=%d", requests, tokens, uncertain)
	}
}

// Codex sends a small warm-up first, so its first large message continues the
// answer to the warm-up.
func TestLargeHistoryAfterAWarmupSurvivesAFailedUpload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	f := newLargeChats(t)
	uploads := 0
	f.interrupt = func(connection *websocket.Conn, message io.Reader) bool {
		if uploads++; uploads != 2 {
			return false
		}
		_, _ = io.CopyN(io.Discard, message, 1<<20)
		connection.CloseNow()
		return true
	}
	client, _ := f.dial(t, ctx)
	interruptWrite(t, ctx, client, `{"type":"response.create","model":"gpt-6-sol","input":"warm","generate":false}`)
	interruptExpect(t, ctx, client, "response.completed")
	interruptWrite(t, ctx, client, largeCreate(largeHistory, "resp_1"))
	interruptExpect(t, ctx, client, "response.completed")
	turns := f.seen()
	if len(turns) != 2 || turns[1].transport != "http" || turns[1].previous != "" || turns[1].size < largeHistory || uploads != 2 {
		t.Fatalf("uploads=%d %+v", uploads, turns)
	}
	// A connection that still has the older hint is not used for a large message.
	interruptWrite(t, ctx, client, `{"type":"response.create","model":"gpt-6-sol","input":"warm","generate":false}`)
	interruptExpect(t, ctx, client, "response.completed")
	interruptWrite(t, ctx, client, largeCreate(largeHistory, "resp_3"))
	if failure := interruptExpect(t, ctx, client, "error"); !bytes.Contains(failure, []byte("previous_response_not_found")) || uploads != 3 {
		t.Fatalf("uploads=%d: %s", uploads, failure)
	}
	interruptWrite(t, ctx, client, largeCreate(largeHistory, ""))
	interruptExpect(t, ctx, client, "response.completed")
	if turns := f.seen(); len(turns) != 4 || turns[3].transport != "http" {
		t.Fatalf("turns %+v", turns)
	}
	if _, tokens, uncertain := f.usage(t); tokens != 20 || uncertain != 0 {
		t.Fatalf("tokens=%d uncertain=%d", tokens, uncertain)
	}
}

// The size counts without a recording that a note replaces, but it counts.
func TestLargeContinuationWithAnOmittedRecordingIsNotUploadedDuringThePause(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	f := newLargeChats(t)
	f.deaf.Store(true)
	var uploads atomic.Int32
	var broken atomic.Bool
	f.interrupt = func(connection *websocket.Conn, message io.Reader) bool {
		uploads.Add(1)
		if broken.Load() {
			_, _ = io.CopyN(io.Discard, message, 1<<20)
			connection.CloseNow()
		}
		return broken.Load()
	}
	create := func(previous, last string) string {
		return fmt.Sprintf(`{"type":"response.create","model":"gpt-6-sol"%s,"input":[{"type":"message","role":"user","content":[{"type":"input_audio","input_audio":{"data":"QUJD","format":"wav"}}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}]}`, previous, last)
	}
	client, _ := f.dial(t, ctx)
	interruptWrite(t, ctx, client, create("", "next"))
	interruptExpect(t, ctx, client, "response.completed")
	broken.Store(true)
	interruptWrite(t, ctx, client, largeCreate(largeHistory, ""))
	interruptExpect(t, ctx, client, "response.completed")
	broken.Store(false)
	interruptWrite(t, ctx, client, `{"type":"response.create","model":"gpt-6-sol","input":"warm","generate":false}`)
	interruptExpect(t, ctx, client, "response.completed")
	before := uploads.Load()
	interruptWrite(t, ctx, client, create(`,"previous_response_id":"resp_3"`, strings.Repeat("d", 15<<20)))
	if failure := interruptExpect(t, ctx, client, "error"); !bytes.Contains(failure, []byte("previous_response_not_found")) || uploads.Load() != before {
		t.Fatalf("messages to the provider: %d, before %d: %s", uploads.Load(), before, failure)
	}
}

func TestLargeHistoryOverHTTPAfterATokenRefreshIsNotContinued(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	f := newLargeChats(t)
	f.refuse = func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }
	f.unsigned.Store(1)
	client, _ := f.dial(t, ctx)
	interruptWrite(t, ctx, client, largeCreate(largeHistory, ""))
	interruptExpect(t, ctx, client, "response.completed")
	interruptWrite(t, ctx, client, largeCreate(10, "resp_1"))
	if failure := interruptExpect(t, ctx, client, "error"); !bytes.Contains(failure, []byte("previous_response_not_found")) {
		t.Fatalf("continued an HTTP answer: %s", failure)
	}
	if requests, tokens, uncertain := f.usage(t); requests != 1 || tokens != 5 || uncertain != 0 {
		t.Fatalf("requests=%d tokens=%d uncertain=%d", requests, tokens, uncertain)
	}
}

func TestUncertainLargeUploadIsNotRepeated(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	f := newLargeChats(t)
	f.interrupt = func(connection *websocket.Conn, message io.Reader) bool {
		_, _ = io.Copy(io.Discard, message)
		connection.CloseNow()
		return true
	}
	client, _ := f.dial(t, ctx)
	interruptWrite(t, ctx, client, largeCreate(largeHistory, ""))
	interruptExpect(t, ctx, client, "error")
	if turns := f.seen(); len(turns) != 0 {
		t.Fatalf("a request that may have run was repeated: %+v", turns)
	}
	if _, _, uncertain := f.usage(t); uncertain != 1 {
		t.Fatalf("uncertain reservations: %d", uncertain)
	}
	// The next try cannot fail the same way.
	next, hint := f.dial(t, ctx)
	if hint != "14680064" {
		t.Fatalf("advertised %q", hint)
	}
	interruptWrite(t, ctx, next, largeCreate(largeHistory, ""))
	interruptExpect(t, ctx, next, "response.completed")
	if turns := f.seen(); len(turns) != 1 || turns[0].transport != "http" {
		t.Fatalf("second try: %+v", turns)
	}
}
