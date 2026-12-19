package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

func openAILiveAdapter(t *testing.T, server *httptest.Server) (*Adapter, *sourceStore, application.CodexOperationTarget) {
	t.Helper()
	source := domain.ModelSource{
		ID: "src-openai", Name: "OpenAI", Kind: domain.ModelSourceOpenAICompatible,
		BaseURL: server.URL + "/v1/", Enabled: true, Responses: true, SupportsLive: true,
		Models: []domain.ModelSourceModel{{SourceID: "src-openai", Model: "gpt-live-1.2", Enabled: true}},
	}
	store := &sourceStore{source: source, credential: domain.AccountCredential{AccountID: source.ID, ExternalKeyEncrypted: []byte("enc:openai-project-key")}}
	adapter := New(store, tokenSource{}, testCipher{}, Config{HTTPClient: server.Client(), ChatGPTBaseURL: server.URL + "/codex"})
	account := source.Account()
	return adapter, store, application.CodexOperationTarget{Account: account, KeyID: "key"}
}

func TestCreateOpenAILiveSessionUsesExternalCredentialAndNormalizedURL(t *testing.T) {
	var requestBody map[string]json.RawMessage
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/live/sessions" || r.Header.Get("Authorization") != "Bearer openai-project-key" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected OpenAI Live request: %s %s %+v", r.Method, r.URL, r.Header)
		}
		if err := json.NewDecoder(r.Body).Decode(&requestBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/v1/live/sessions/sess_123")
		w.Header().Set("Set-Cookie", "secret=do-not-forward")
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"session":{"id":"sess_123"},"transport":{"type":"webrtc","sdp":"answer"}}`))
	}))
	defer server.Close()
	adapter, _, target := openAILiveAdapter(t, server)

	result, sessionID, err := adapter.CreateOpenAILiveSession(context.Background(), target, []byte(`{"session":{"model":"gpt-live-1.2"},"transport":{"type":"webrtc","sdp":"offer"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if sessionID != "sess_123" || result.Status != http.StatusCreated || string(result.Body) != `{"session":{"id":"sess_123"},"transport":{"type":"webrtc","sdp":"answer"}}` || result.Headers["Location"][0] != "/v1/live/sessions/sess_123" {
		t.Fatalf("unexpected OpenAI Live result: id=%q result=%+v", sessionID, result)
	}
	if result.Headers["Set-Cookie"] != nil || result.Headers["Connection"] != nil {
		t.Fatalf("sensitive response headers were forwarded: %+v", result.Headers)
	}
	if requestBody["transport"] == nil {
		t.Fatalf("request body was not forwarded: %v", requestBody)
	}
}

func TestCreateOpenAILiveSessionRejectsChatGPTTargetBeforeDispatch(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { requests++ }))
	defer server.Close()
	adapter, _, _ := openAILiveAdapter(t, server)
	target := application.CodexOperationTarget{Account: domain.Account{ID: "chatgpt", Kind: domain.AccountChatGPT}, KeyID: "key"}
	_, _, err := adapter.CreateOpenAILiveSession(context.Background(), target, []byte(`{"session":{},"transport":{"type":"webrtc","sdp":"offer"}}`))
	var failure *application.ProviderFailure
	if !errors.As(err, &failure) || failure.Code != "live_source_unavailable" || requests != 0 {
		t.Fatalf("ChatGPT target reached OpenAI Live: requests=%d error=%v", requests, err)
	}
}

func TestObserveOpenAILiveSessionDeliversBoundedLifecycleEvents(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/live/sessions/sess_123/attach" || r.Header.Get("Authorization") != "Bearer openai-project-key" {
			t.Errorf("unexpected OpenAI Live attach request: %s %+v", r.URL.Path, r.Header)
		}
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept sideband: %v", err)
			return
		}
		defer connection.Close(websocket.StatusNormalClosure, "done")
		for _, event := range []string{
			`{"type":"response.output_audio.delta","delta":"ignored"}`,
			`{"type":"session.usage.updated","usage":{"audio_duration_ms":1200}}`,
			`{"type":"session.closed","usage":{"audio_duration_ms":2400}}`,
		} {
			if err := connection.Write(context.Background(), websocket.MessageText, []byte(event)); err != nil {
				t.Errorf("write event: %v", err)
				return
			}
		}
	}))
	defer server.Close()
	adapter, _, target := openAILiveAdapter(t, server)
	var mu sync.Mutex
	var events []string
	err := adapter.ObserveOpenAILiveSession(context.Background(), target, "sess_123", func(data []byte) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, string(data))
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || !strings.Contains(events[0], `"session.usage.updated"`) || !strings.Contains(events[1], `"session.closed"`) {
		t.Fatalf("unexpected observed events: %v", events)
	}
}

func TestObserveOpenAILiveSessionReportsIncompleteClose(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = connection.Close(websocket.StatusNormalClosure, "done")
	}))
	defer server.Close()
	adapter, _, target := openAILiveAdapter(t, server)
	err := adapter.ObserveOpenAILiveSession(context.Background(), target, "sess_123", nil)
	var failure *application.ProviderFailure
	if !errors.As(err, &failure) || failure.Code != "live_sideband_incomplete" {
		t.Fatalf("expected incomplete sideband error, got %v", err)
	}
}

func TestCreateOpenAILiveSessionBoundsJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("oversized body reached upstream")
	}))
	defer server.Close()
	adapter, _, target := openAILiveAdapter(t, server)
	_, _, err := adapter.CreateOpenAILiveSession(context.Background(), target, []byte(`{"session":{"model":"gpt-live-1.2"},"transport":{"type":"webrtc","sdp":"`+strings.Repeat("x", maxOpenAILiveJSONBytes)+`"}}`))
	var failure *application.ProviderFailure
	if !errors.As(err, &failure) || failure.Code != "invalid_request" || failure.Status != http.StatusBadRequest {
		t.Fatalf("expected bounded JSON rejection, got %v", err)
	}
}
