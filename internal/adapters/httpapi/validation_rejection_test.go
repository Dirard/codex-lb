package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

func TestDefinitiveValidationRejectionReleasesOnlyUnusedReserve(t *testing.T) {
	for _, tc := range []struct {
		name, billing string
		stream, known bool
	}{
		{"HTTP validation", "", false, true},
		{"partial billing", `,"usage":{"input_tokens":4}`, false, false},
		{"reported output", `,"output":[{"type":"message","text":"already generated"}]`, false, false},
		{"reported duration", `,"duration":4`, false, false},
		{"in-stream refusal", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					body := `{"error":{"type":"invalid_request_error","code":"unknown_parameter"}` + tc.billing + `}`
					if tc.stream {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprintf(w, "data: {\"type\":\"error\",\"status\":400,%s\n\n", strings.TrimPrefix(body, "{"))
					} else {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(400)
						fmt.Fprint(w, body)
					}
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"next","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1}}}`+"\n\n")
			}))
			defer upstream.Close()
			var adapter *provider.Adapter
			server, store, _ := wireFixtureWithProxy(t, wireProvider(func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
				return adapter.Respond(ctx, target, body, emit)
			}))
			adapter = provider.New(store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL})
			defer adapter.Close()
			status, _ := liteHTTPPost(t, server.URL+"/backend-api/codex/responses", `{"model":"gpt-6-luna","input":"hi","stream":true}`)
			if status != 400 || calls.Load() != 1 {
				t.Fatalf("refusal hidden or repeated: status=%d calls=%d", status, calls.Load())
			}
			ctx := context.Background()
			pending, err := store.ListReservationsNeedingReconciliation(ctx, "", 10)
			wantPending := 1
			if tc.known {
				wantPending = 0
			}
			if err != nil || len(pending) != wantPending {
				t.Fatalf("rejection reserve: pending=%d want=%d err=%v", len(pending), wantPending, err)
			}
			account, err := store.GetAccount(ctx, "wire-account")
			if err != nil || account.Status != domain.AccountActive {
				t.Fatal("validation error changed account health")
			}
			if tc.known {
				key, err := store.GetAPIKey(ctx, "wire-key")
				if err != nil || key.Limits[0].CurrentValue != 0 {
					t.Fatal("unused reserve not released")
				}
				if status, body := liteHTTPPost(t, server.URL+"/backend-api/codex/responses", `{"model":"gpt-6-luna","input":"hi","stream":true}`); status != 200 {
					t.Fatalf("next request failed: %d %s", status, body)
				}
				totals, err := store.UsageTotals(ctx, "wire-key", "")
				if err != nil || totals.RequestCount != 2 || totals.Usage.InputTokens != 2 || totals.Usage.OutputTokens != 1 {
					t.Fatalf("incorrect settlement: %+v %v", totals, err)
				}
			}
		})
	}
}

func TestResponsesAudioLimitMessages(t *testing.T) {
	const combined = "The combined audio input is too large."
	const generic = "Upstream request failed"
	for _, tc := range []struct {
		name, code, message, want string
		httpStatus                int
		afterOutput               bool
	}{
		{"combined HTTP", "audio_too_large", combined, combined, 400, false},
		{"combined HTTP 422", "audio_too_large", combined, combined, 422, false},
		{"single recording", "audio_too_large", "The audio input is too large.", "The audio input is too large.", 400, false},
		{"long recording", "audio_too_large", "The audio input is too long.", "The audio input is too long.", 400, false},
		{"SSE before output", "audio_too_large", combined, combined, 0, false},
		{"SSE after output", "audio_too_large", combined, combined, 0, true},
		{"unrecognized suffix", "audio_too_large", combined + " private details", generic, 400, false},
		{"different code", "invalid_audio", combined, generic, 400, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				rejection := fmt.Sprintf(`{"error":{"code":%q,"type":"invalid_request_error","param":"input","message":%q,"debug":"private details"}}`, tc.code, tc.message)
				if tc.httpStatus == 0 {
					w.Header().Set("Content-Type", "text/event-stream")
					if tc.afterOutput {
						fmt.Fprint(w, "data: "+`{"type":"response.output_text.delta","delta":"hi"}`+"\n\n")
					}
					fmt.Fprintf(w, "data: {\"type\":\"error\",%s\n\n", rejection[1:])
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.httpStatus)
				fmt.Fprint(w, rejection)
			}))
			defer upstream.Close()
			var adapter *provider.Adapter
			server, store := wireFixture(t, func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
				return adapter.Respond(ctx, target, body, emit)
			})
			adapter = provider.New(store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL})
			defer adapter.Close()
			status, body := liteHTTPPost(t, server.URL+"/v1/responses", fmt.Sprintf(`{"model":"gpt-6-luna","input":"test","stream":%t}`, tc.httpStatus == 0))
			if calls.Load() != 1 || strings.Contains(body, "private details") {
				t.Fatalf("replayed request or exposed private data: calls=%d", calls.Load())
			}
			if tc.afterOutput {
				_, frame, found := strings.Cut(body, "event: error\ndata: ")
				if !found || status != 200 || strings.Contains(body, "[DONE]") {
					t.Fatalf("expected one terminal stream error, status=%d", status)
				}
				body = frame
			} else if status != 400 {
				t.Fatalf("status = %d, want 400", status)
			}
			var envelope struct {
				Error struct{ Code, Message, Type, Param string }
			}
			if err := json.Unmarshal([]byte(body), &envelope); err != nil || envelope.Error.Code != tc.code || envelope.Error.Message != tc.want {
				t.Fatalf("unexpected error: %+v %v", envelope.Error, err)
			}
			if !tc.afterOutput && tc.want != generic && (envelope.Error.Type != "invalid_request_error" || envelope.Error.Param != "input") {
				t.Fatal("lost input validation details")
			}
			pending, err := store.ListReservationsNeedingReconciliation(t.Context(), "", 10)
			wantPending := 0
			if tc.httpStatus == 0 {
				wantPending = 1
			}
			if err != nil || len(pending) != wantPending {
				t.Fatalf("pending reservations: %d %v", len(pending), err)
			}
		})
	}
}
