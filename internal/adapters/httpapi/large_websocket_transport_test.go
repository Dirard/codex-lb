package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/application"
	"github.com/coder/websocket"
)

func TestLargeWebSocketCreateUsesHTTPOnSameOwner(t *testing.T) {
	const prefix = `{"type":"response.create","model":"gpt-6-sol","generate":true,"input":"`
	frame := bytes.Repeat([]byte{'x'}, (14<<20)+1)
	copy(frame, prefix+"history-start")
	copy(frame[len(frame)-len(`history-end"}`):], `history-end"}`)
	for _, disconnect := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "disconnect"}[disconnect], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var attempts, calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const completed = `{"type":"response.completed","response":{"id":"%s","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":2}}}`
				if calls.Add(1) == 1 {
					if r.Method != "POST" || r.Header.Get("Accept") != "text/event-stream" {
						t.Error("large create did not use HTTP/SSE")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					var body bytes.Buffer
					body.Grow(len(frame) + 1024)
					if _, err := body.ReadFrom(r.Body); err != nil || !bytes.Contains(body.Bytes(), frame[len(prefix)-1:len(frame)-1]) {
						t.Error("incomplete upstream history", err)
					}
					if bytes.Contains(body.Bytes(), []byte(`"generate"`)) || bytes.Contains(body.Bytes(), []byte(`"response.create"`)) {
						t.Error("WebSocket-only fields reached the HTTP provider")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: "+`{"type":"response.created","response":{"id":"large"}}`+"\n\n")
					if !disconnect {
						fmt.Fprint(w, "event: response.output_text.delta\ndata: "+`{"delta":"ok"}`+"\n\n")
						fmt.Fprint(w, "event: response.completed\ndata: "+`{"response":{"id":"large","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":2}}}`+"\n\n")
					}
					return
				}
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				_, raw, err := conn.Read(ctx)
				if err != nil || !bytes.Contains(raw, []byte(`"next"`)) || bytes.Contains(raw, []byte("previous_response_id")) {
					t.Error("unexpected second upstream submission", err)
					return
				}
				if err := conn.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(completed, "next"))); err != nil {
					t.Error(err)
				}
			}))
			defer upstream.Close()
			var adapter *provider.Adapter
			server, store, _ := wireFixtureWithProxy(t, func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
				attempts.Add(1)
				if target.Account.ID != "wire-account" {
					t.Error("changed owner")
				}
				return adapter.Respond(ctx, target, body, emit)
			})
			adapter = provider.New(store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL})
			defer adapter.Close()
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/backend-api/codex/responses", &websocket.DialOptions{HTTPHeader: http.Header{
				"Authorization": {"Bearer synthetic-key"}, "User-Agent": {"codex_cli_rs/0.177.3"}, "Thread-Id": {"large-thread"},
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
				t.Fatal(err)
			}
			if disconnect {
				interruptExpect(t, ctx, conn, "error")
				pending, err := store.ListReservationsNeedingReconciliation(ctx, "", 10)
				if err != nil || len(pending) != 1 || attempts.Load() != 1 || calls.Load() != 1 {
					t.Fatalf("ambiguous request: pending=%d attempts=%d calls=%d err=%v", len(pending), attempts.Load(), calls.Load(), err)
				}
				return
			}
			interruptExpect(t, ctx, conn, "response.created")
			interruptExpect(t, ctx, conn, "response.output_text.delta")
			interruptExpect(t, ctx, conn, "response.completed")
			owner, err := store.GetContinuation(ctx, "wire-key", "large", time.Now())
			if err != nil || owner.AccountID != "wire-account" || len(owner.ContextEncrypted) != 0 {
				t.Fatalf("large response owner=%s context bytes=%d err=%v", owner.AccountID, len(owner.ContextEncrypted), err)
			}
			interruptWrite(t, ctx, conn, `{"type":"response.create","model":"gpt-6-sol","previous_response_id":"large","input":"delta"}`)
			failure := interruptExpect(t, ctx, conn, "error")
			key, err := store.GetAPIKey(ctx, "wire-key")
			if !bytes.Contains(failure, []byte("previous_response_not_found")) || attempts.Load() != 1 || err != nil || len(key.Limits) != 1 || key.Limits[0].CurrentValue != 5 {
				t.Fatalf("delta was dispatched or reserved: %s attempts=%d err=%v", failure, attempts.Load(), err)
			}
			other := interruptConnection(t, ctx, server, "/v1/responses")
			interruptWrite(t, ctx, other, `{"type":"response.create","model":"gpt-6-sol","previous_response_id":"large","input":"after reconnect"}`)
			if msg := interruptExpect(t, ctx, other, "error"); !bytes.Contains(msg, []byte("previous_response_not_found")) || attempts.Load() != 1 {
				t.Fatal("an HTTP-only anchor was reused after reconnect")
			}
			interruptWrite(t, ctx, conn, `{"type":"response.create","model":"gpt-6-sol","input":"next"}`)
			interruptExpect(t, ctx, conn, "response.completed")
			totals, err := store.UsageTotals(ctx, "wire-key", "wire-account")
			if err != nil || attempts.Load() != 2 || calls.Load() != 2 || totals.RequestCount != 2 || totals.Usage.InputTokens != 6 || totals.Usage.OutputTokens != 4 {
				t.Fatalf("attempts=%d calls=%d totals=%+v err=%v", attempts.Load(), calls.Load(), totals, err)
			}
		})
	}
}
