package application

import (
	"encoding/json"
	"testing"

	"codex-lb/internal/domain"
)

func TestLargeSubscriptionWebSocketTransport(t *testing.T) {
	const limit = 14 << 20
	large := make([]byte, limit+1)
	for _, tc := range []struct {
		name                                string
		mode, previous, generate            string
		required, hydrated, atLimit, wantWS bool
	}{
		{name: "at threshold", atLimit: true, wantWS: true},
		{name: "full history"},
		{name: "explicit generation", generate: "true"},
		{name: "incremental", previous: "live", wantWS: true},
		{name: "reconstructed full history", previous: "old", hydrated: true},
		{name: "warmup", generate: "false", wantWS: true},
		{name: "required", required: true, wantWS: true},
		{name: "explicit socket", mode: "websocket", wantWS: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := large
			if tc.atLimit {
				wire = wire[:limit]
			}
			opts := ResponseOptions{Transport: CapabilityTransportWebSocket, CapabilityRoute: &CapabilityRoute{RequireSecurityWorkAuthorized: tc.required}}
			req := responseRequest{Previous: tc.previous, Object: map[string]json.RawMessage{}}
			if tc.generate != "" {
				req.Object["generate"] = json.RawMessage(tc.generate)
			}
			settings := domain.RuntimeSettings{UpstreamStreamTransport: tc.mode}
			ws, fallback := responseTransport(opts, req, settings, domain.APIKey{}, domain.Account{Kind: domain.AccountChatGPT}, wire, tc.hydrated, webSocketHistoryThreshold)
			if ws != tc.wantWS || fallback {
				t.Fatalf("ws=%v fallback=%v, want ws=%v with no retry", ws, fallback, tc.wantWS)
			}
		})
	}
}

func TestNativeWebSocketKeepsExternalProtocolDefaults(t *testing.T) {
	options := ResponseOptions{Transport: CapabilityTransportWebSocket}
	settings := domain.RuntimeSettings{HTTPTransportPolicy: "always_websocket"}
	account := domain.Account{Kind: domain.AccountExternal}
	if ws, fallback := responseTransport(options, responseRequest{}, settings, domain.APIKey{}, account, nil, false, webSocketHistoryThreshold); ws || fallback {
		t.Fatal("HTTP policy forced an external Responses source to support WebSocket")
	}
	settings.UpstreamStreamTransport = "websocket"
	if ws, fallback := responseTransport(options, responseRequest{}, settings, domain.APIKey{}, account, nil, false, webSocketHistoryThreshold); !ws || fallback {
		t.Fatal("explicit source WS configuration was lost or made auto")
	}
}

func TestAudioContinuationPrefersWebSocketAfterHistoryHydration(t *testing.T) {
	body := json.RawMessage(`{"model":"gpt-6.3-astra","previous_response_id":"resp_previous","input":[{"type":"function_call_output","call_id":"call_audio","output":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}]}]}`)
	request, err := parseResponse(body, domain.APIKey{}, domain.RuntimeSettings{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !request.RequiresAudio {
		t.Fatal("nested tool audio was not detected")
	}
	request.PreferWebsockets = true
	settings := domain.RuntimeSettings{HTTPTransportPolicy: "smart"}
	ws, fallback := responseTransport(ResponseOptions{}, request, settings, domain.APIKey{}, domain.Account{Kind: domain.AccountChatGPT}, body, true, webSocketHistoryThreshold)
	if !ws || fallback {
		t.Fatalf("audio continuation transport ws=%v fallback=%v", ws, fallback)
	}
}

func TestExplicitHTTPRemainsAuthoritativeForAudio(t *testing.T) {
	body := json.RawMessage(`{"model":"gpt-6.3-astra","input":[{"type":"message","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}]}]}`)
	request, err := parseResponse(body, domain.APIKey{}, domain.RuntimeSettings{}, true)
	if err != nil {
		t.Fatal(err)
	}
	request.PreferWebsockets = true
	settings := domain.RuntimeSettings{UpstreamStreamTransport: "http", HTTPTransportPolicy: "smart"}
	ws, fallback := responseTransport(ResponseOptions{}, request, settings, domain.APIKey{}, domain.Account{Kind: domain.AccountChatGPT}, body, false, webSocketHistoryThreshold)
	if ws || fallback {
		t.Fatalf("explicit HTTP was overridden ws=%v fallback=%v", ws, fallback)
	}
}

func TestNativeAudioContinuationUsesWebSocket(t *testing.T) {
	body := json.RawMessage(`{"model":"gpt-6.3-astra","previous_response_id":"resp_previous","input":[{"type":"function_call_output","output":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}]}]}`)
	request, err := parseResponse(body, domain.APIKey{}, domain.RuntimeSettings{}, true)
	if err != nil {
		t.Fatal(err)
	}
	request.PreferWebsockets = true
	options := ResponseOptions{NativeCodexClient: true}
	ws, fallback := responseTransport(options, request, domain.RuntimeSettings{HTTPTransportPolicy: "smart"}, domain.APIKey{}, domain.Account{Kind: domain.AccountChatGPT}, body, true, webSocketHistoryThreshold)
	if !ws || fallback {
		t.Fatalf("native audio transport ws=%v fallback=%v", ws, fallback)
	}
}

func TestAudioInStoredContinuationHistoryPrefersWebSocket(t *testing.T) {
	request, err := parseResponse(json.RawMessage(`{"model":"gpt-6.3-astra","previous_response_id":"resp_previous","input":"continue"}`), domain.APIKey{}, domain.RuntimeSettings{}, true)
	if err != nil {
		t.Fatal(err)
	}
	request.PreferWebsockets = true
	request.includeHistoryAudio(responseContext{Items: []json.RawMessage{
		json.RawMessage(`{"type":"function_call_output","output":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}]}`),
	}})
	if !request.RequiresAudio {
		t.Fatal("stored history audio was not detected")
	}
	ws, fallback := responseTransport(ResponseOptions{NativeCodexClient: true}, request, domain.RuntimeSettings{HTTPTransportPolicy: "smart"}, domain.APIKey{}, domain.Account{Kind: domain.AccountChatGPT}, request.Wire, true, webSocketHistoryThreshold)
	if !ws || fallback {
		t.Fatalf("stored audio continuation transport ws=%v fallback=%v", ws, fallback)
	}
}

func TestAudioPrefersWebSocketWithoutCatalogTransportHint(t *testing.T) {
	request, err := parseResponse(json.RawMessage(`{"model":"gpt-6.3-astra","input":[{"type":"message","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}]}]}`), domain.APIKey{}, domain.RuntimeSettings{}, true)
	if err != nil {
		t.Fatal(err)
	}
	settings := domain.RuntimeSettings{HTTPTransportPolicy: "smart"}
	ws, fallback := responseTransport(ResponseOptions{}, request, settings, domain.APIKey{}, domain.Account{Kind: domain.AccountChatGPT}, request.Wire, false, webSocketHistoryThreshold)
	if !ws || fallback {
		t.Fatalf("audio transport ignored stale catalog hint ws=%v fallback=%v", ws, fallback)
	}
}

func TestLargeWebSocketKeepsProviderReferences(t *testing.T) {
	opt := ResponseOptions{Transport: CapabilityTransportWebSocket, WebSocketMessageBytes: (14 << 20) + 1}
	for _, input := range []string{
		`[{"type":"item_reference","id":"item_1"}]`,
		`[{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file-owned"}]}]`,
	} {
		body := json.RawMessage(`{"model":"gpt-6-sol","input":` + input + `}`)
		req, err := parseResponse(body, domain.APIKey{}, domain.RuntimeSettings{}, true)
		if err != nil {
			t.Fatal(err)
		}
		if ws, fallback := responseTransport(opt, req, domain.RuntimeSettings{}, domain.APIKey{}, domain.Account{Kind: domain.AccountChatGPT}, body, false, webSocketHistoryThreshold); !ws || fallback {
			t.Fatal("state-bound input sent to stateless HTTP")
		}
	}
}

func TestStatelessResponseIndexIsBoundedAndScoped(t *testing.T) {
	var seen statelessResponses
	a := domain.Continuation{KeyID: "key", AccountID: "a", ResponseID: "r"}
	b, c, other := a, a, a
	b.ResponseID, c.ResponseID, other.KeyID = "b", "c", "another"
	seen.remember(a, 2)
	seen.remember(b, 2)
	seen.remember(b, 2)
	if !seen.contains(a) || !seen.contains(b) || seen.contains(other) {
		t.Fatal("stateless response tracking lost a prior response or crossed key scope")
	}
	seen.remember(c, 2)
	if seen.contains(a) || !seen.contains(b) || !seen.contains(c) || len(seen.ids) != 2 {
		t.Fatal("stateless response index did not evict the oldest entry")
	}
}
