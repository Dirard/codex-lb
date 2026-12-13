package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
	"github.com/coder/websocket"
)

func TestCombinedAudioLimitOnCodexWebSocket(t *testing.T) {
	for _, rejection := range []struct{ kind, frame string }{
		{"error", `{"type":"error","status":400,"error":{"code":"audio_too_large","type":"invalid_request_error","param":"input","message":"The combined audio input is too large."}}`},
		{"response.failed", `{"type":"response.failed","response":{"id":"rejected","status":"failed","error":{"code":"audio_too_large","message":"The combined audio input is too large.","debug":"private details"}}}`},
	} {
		t.Run(rejection.kind, func(t *testing.T) {
			checkAudioRejection(t, rejection.frame)
		})
	}
}

func checkAudioRejection(t *testing.T, rejection string) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		if _, _, err := conn.Read(ctx); err != nil {
			t.Error(err)
			return
		}
		events := []string{`{"type":"response.completed","response":{"id":"next","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1}}}`}
		if calls.Add(1) == 1 {
			events = []string{
				`{"type":"response.created","response":{"id":"rejected","status":"in_progress"}}`,
				`{"type":"response.in_progress","response":{"id":"rejected","status":"in_progress"}}`,
				rejection,
			}
		}
		for _, event := range events {
			if err := conn.Write(ctx, websocket.MessageText, []byte(event)); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	defer upstream.Close()
	var adapter *provider.Adapter
	server, store, proxy := wireFixtureWithProxy(t, wireProvider(func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		return adapter.Respond(ctx, target, body, emit)
	}))
	adapter = provider.New(store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL})
	defer adapter.Close()
	proxy.ResolvePrice = func(context.Context, domain.Account, string) (pricing.Price, error) { return pricing.Price{}, nil }
	client := interruptConnection(t, ctx, server, "/backend-api/codex/responses")
	interruptWrite(t, ctx, client, `{"type":"response.create","model":"gpt-6.3-astra","input":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}}]}]}`)
	frame := interruptExpect(t, ctx, client, "error")
	var got struct {
		Status int
		Error  struct{ Code, Type, Param, Message string }
	}
	if bytes.Contains(frame, []byte("private details")) || json.Unmarshal(frame, &got) != nil || got.Status != 400 || got.Error.Code != "audio_too_large" ||
		got.Error.Type != "invalid_request_error" || got.Error.Param != "input" || got.Error.Message != "The combined audio input is too large." {
		t.Error("Codex did not receive a sanitized combined audio input error")
	}
	pending, err := store.ListReservationsNeedingReconciliation(ctx, "", 10)
	if err != nil || len(pending) != 1 || calls.Load() != 1 {
		t.Fatalf("unexpected replay or settlement: calls=%d pending=%d err=%v", calls.Load(), len(pending), err)
	}
	account, err := store.GetAccount(ctx, "wire-account")
	if err != nil || account.Status != domain.AccountActive {
		t.Fatalf("account status=%s err=%v", account.Status, err)
	}
	if _, err := store.GetContinuation(ctx, "wire-key", "rejected", time.Now()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("rejected turn established ownership: %v", err)
	}
	interruptWrite(t, ctx, client, `{"type":"response.create","model":"gpt-6.3-astra","input":"next"}`)
	interruptExpect(t, ctx, client, "response.completed")
	if calls.Load() != 2 {
		t.Fatalf("expected one submission per turn, got %d", calls.Load())
	}
}
