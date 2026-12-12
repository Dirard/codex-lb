package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-lb/internal/adapters/credentials"
	"codex-lb/internal/adapters/httpapi"
	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
	"github.com/coder/websocket"
)

func TestPersistentReasoningRoutesAndKeyPolicy(t *testing.T) {
	const model = "gpt-6.3-astra"
	ctx := t.Context()
	type reasoning struct {
		Effort  string `json:"effort"`
		Summary string `json:"summary"`
	}
	type payload struct {
		Model     string    `json:"model"`
		Flat      string    `json:"reasoning_effort"`
		Reasoning reasoning `json:"reasoning"`
		Input     []struct {
			Type      string    `json:"type"`
			Reasoning reasoning `json:"reasoning"`
		} `json:"input"`
	}
	var calls atomic.Int64
	got := make(chan payload, 12)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body payload
		var socket *websocket.Conn
		if r.Header.Get("Upgrade") != "" {
			var err error
			socket, err = websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer socket.CloseNow()
			_, raw, err := socket.Read(r.Context())
			if err != nil || json.Unmarshal(raw, &body) != nil {
				t.Error("invalid WebSocket request")
				return
			}
		} else if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		id := calls.Add(1)
		got <- body
		output := "[]"
		if len(body.Input) > 0 && body.Input[len(body.Input)-1].Type == "compaction_trigger" {
			output = `[{"type":"compaction","encrypted_content":"opaque"}]`
		}
		terminal := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","status":"completed","output":%s,"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`, id, output)
		if socket != nil {
			if err := socket.Write(r.Context(), websocket.MessageText, []byte(terminal)); err != nil {
				t.Error(err)
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", terminal)
	}))
	defer upstream.Close()
	var adapter *provider.Adapter
	server, store, proxy := wireFixtureWithProxy(t, wireProvider(func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		return adapter.Respond(ctx, target, body, emit)
	}))
	adapter = provider.New(store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL})
	defer adapter.Close()
	prices := application.NewModelPricingService(store, nil)
	if _, err := prices.Save(ctx, model, pricing.Price{Standard: pricing.Rates{Input: 8000000, Cached: 400000, Output: 40000000}}); err != nil {
		t.Fatal(err)
	}
	proxy.ResolvePrice = func(ctx context.Context, _ domain.Account, model string) (pricing.Price, error) {
		return prices.ResolveCodex(ctx, model)
	}
	operations := application.NewCodexOperations(store, store, adapter, time.Hour)
	operations.ConfigurePrice(proxy.ResolvePrice)
	operations.ConfigureAdmission(proxy)
	operations.ConfigureAccountSelection(proxy)
	mux := http.NewServeMux()
	httpapi.RegisterCodexOperationRoutes(mux, store, operations, nil)
	httpapi.RegisterNativeAPIRoutes(mux, store, application.NewNativeAPIService(store, adapter, adapter, proxy), nil)
	compact := httptest.NewServer(mux)
	defer compact.Close()
	key, err := store.GetAPIKey(ctx, "wire-key")
	if err != nil {
		t.Fatal(err)
	}
	setPolicy := func(allowed []string, forced *string) {
		t.Helper()
		key.AllowedReasoningEfforts, key.EnforcedReasoningEffort = allowed, forced
		if err := store.SaveAPIKey(ctx, key, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	checkWire := func(effort string, updates ...string) {
		t.Helper()
		select {
		case body := <-got:
			if body.Model != model || body.Flat != "" || body.Reasoning.Effort != effort || body.Reasoning.Summary != "auto" {
				t.Fatalf("unexpected model or effort: %+v", body)
			}
			for _, item := range body.Input {
				if item.Type == "configuration_update" {
					if len(updates) == 0 || item.Reasoning.Effort != updates[0] {
						t.Fatalf("unexpected update: %+v", item)
					}
					updates = updates[1:]
				}
			}
			if len(updates) != 0 {
				t.Fatal("omitted reasoning update")
			}
		default:
			t.Fatal("request did not reach provider")
		}
	}
	const persistent = `{"model":"gpt-6.3-astra","input":"hello","reasoning":{"effort":"persistent","summary":"auto"}}`
	const disabled = `{"model":"gpt-6.3-astra","input":"hello","reasoning":{"effort":"disabled","summary":"auto"}}`
	const switched = `{"model":"gpt-6.3-astra","input":[{"type":"configuration_update","reasoning":{"effort":"high"}},{"type":"message","role":"user","content":"hi"},{"type":"configuration_update","reasoning":{"effort":"disabled"}}],"reasoning":{"effort":"high","summary":"auto"}}`
	post := func(url, input string, want int) {
		t.Helper()
		status, response := liteHTTPPost(t, url, input)
		if status != want || status == 403 && !strings.Contains(response, "reasoning_effort_not_allowed") {
			t.Fatalf("%s: status=%d want=%d response=%s", url, status, want, response)
		}
	}
	url := server.URL + "/backend-api/codex/responses"
	post(url, disabled, 200)
	checkWire("disabled")
	setPolicy([]string{"persistent"}, nil)
	post(server.URL+"/v1/responses/", persistent, 200)
	checkWire("disabled")
	for _, effort := range []string{"persistent", "disabled"} {
		post(compact.URL+"/v1/chat/completions", fmt.Sprintf(`{"model":"gpt-6.3-astra","messages":[{"role":"user","content":"hello"}],"reasoning_effort":%q,"reasoning":{"summary":"auto"}}`, effort), 200)
		checkWire("disabled")
	}
	post(compact.URL+"/backend-api/codex/responses/compact", disabled, 200)
	checkWire("disabled")
	post(compact.URL+"/v1/responses/compact/", persistent, 200)
	checkWire("disabled")
	ws := interruptConnection(t, ctx, server, "/backend-api/codex/responses")
	liteSocketTurn(t, ws, `{"type":"response.create",`+disabled[1:])
	checkWire("disabled")
	setPolicy([]string{"persistent", "high"}, nil)
	post(url, switched, 200)
	checkWire("high", "high", "disabled")
	logs, err := store.ListRequestLogs(ctx, domain.RequestLogFilter{Limit: 10})
	if err != nil || len(logs.Requests) != 8 {
		t.Fatalf("expected 8 settled requests: %v, %d", err, len(logs.Requests))
	}
	for _, row := range logs.Requests {
		if row.RequestKind == "normal" && (row.ReasoningEffort == nil || *row.ReasoningEffort != "persistent") {
			t.Error("normal request log lost Persistent")
		}
	}
	forced := "persistent"
	setPolicy(nil, &forced)
	post(url, switched, 200)
	checkWire("disabled", "disabled", "disabled")
	forced = "high"
	setPolicy(nil, &forced)
	post(url, switched, 200)
	checkWire("high", "high", "high")
	setPolicy([]string{"high"}, nil)
	for _, body := range []string{disabled, persistent, switched} {
		post(url, body, 403)
	}
	post(compact.URL+"/v1/responses/compact", disabled, 403)
	setPolicy([]string{"persistent"}, nil)
	post(url, strings.Replace(disabled, model, "gpt-6-astra", 1), 403)
	totals, err := store.UsageTotals(ctx, key.ID, "")
	if err != nil || calls.Load() != 10 || totals.RequestCount != 10 || totals.Usage.InputTokens != 20 || totals.Usage.OutputTokens != 10 {
		t.Fatalf("admission or accounting mismatch: calls=%d totals=%+v err=%v", calls.Load(), totals, err)
	}
}

func TestExternalAstraKeepsDisabledDistinctFromPersistent(t *testing.T) {
	ctx := t.Context()
	const model = "gpt-6.3-astra"
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := calls.Add(1)
		var body map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&body) != nil || string(body["reasoning"]) != `{"effort":"disabled","summary":"auto"}` {
			t.Error("external reasoning effort or summary changed")
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/chat/completions" {
			if string(body["reasoning_effort"]) != `"disabled"` || string(body["reasoningEffort"]) != `"disabled"` || string(body["thinking"]) != `{"effort":"disabled","type":"enabled"}` {
				t.Error("external Chat lost enforced disabled effort")
			}
			fmt.Fprint(w, `{"id":"chat_external","object":"chat.completion","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
			return
		}
		fmt.Fprintf(w, `{"id":"resp_%d","object":"response","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`, id)
	}))
	defer upstream.Close()
	var adapter *provider.Adapter
	server, store, proxy := wireFixtureWithProxy(t, wireProvider(func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		return adapter.Respond(ctx, target, body, emit)
	}))
	vault, err := credentials.Open(filepath.Join(t.TempDir(), "source.key"), true)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := vault.Encrypt([]byte("synthetic-source-key"))
	if err != nil {
		t.Fatal(err)
	}
	source := domain.ModelSource{ID: "external", Name: "Offline source", Kind: domain.ModelSourceOpenAICompatible,
		BaseURL: upstream.URL + "/v1", Enabled: true, Responses: true, Chat: true,
		Models: []domain.ModelSourceModel{{Model: model, Enabled: true, InputPerMillion: new(1.0),
			RawMetadataJSON: `{"supports_reasoning":true,"supported_reasoning_levels":["disabled","persistent","high"]}`}}}
	if err := store.SaveModelSource(ctx, source, &domain.AccountCredential{AccountID: source.ID, ExternalKeyEncrypted: secret}); err != nil {
		t.Fatal(err)
	}
	proxy.ResolvePrice = application.NewModelSourceService(store, vault).Price
	adapter = provider.New(store, fixedTokenSource{}, vault, provider.Config{HTTPClient: upstream.Client()})
	defer adapter.Close()
	native := application.NewNativeAPIService(store, adapter, adapter, proxy)
	native.ConfigureAdmission(proxy)
	mux := http.NewServeMux()
	httpapi.RegisterNativeAPIRoutes(mux, store, native, nil)
	chat := httptest.NewServer(mux)
	defer chat.Close()
	key, err := store.GetAPIKey(ctx, "wire-key")
	if err != nil {
		t.Fatal(err)
	}
	key.AllowedReasoningEfforts = []string{"persistent", "high"}
	key.Limits[0].MaxValue = 1 // Reservation would fail before the provider could see the request.
	if err := store.SaveAPIKey(ctx, key, time.Now()); err != nil {
		t.Fatal(err)
	}
	responsesURL, chatURL := server.URL+"/v1/responses", chat.URL+"/v1/chat/completions"
	const disabled = `{"model":"gpt-6.3-astra","input":"hello","reasoning":{"effort":"disabled","summary":"auto"}}`
	for _, test := range []struct{ url, body string }{
		{responsesURL, disabled},
		{responsesURL, `{"model":"gpt-6.3-astra","input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}},{"type":"configuration_update","reasoning":{"effort":"high"}}]}`},
		{chatURL, `{"model":"gpt-6.3-astra","messages":[],"reasoning_effort":"disabled"}`},
		{chatURL, `{"model":"gpt-6.3-astra","messages":[],"thinking":{"effort":"disabled"}}`},
	} {
		if status, reply := liteHTTPPost(t, test.url, test.body); status != 403 || !strings.Contains(reply, "reasoning_effort_not_allowed") || calls.Load() != 0 {
			t.Errorf("alias bypassed policy for %s: %d %s", test.body, status, reply)
		}
	}
	key.AllowedReasoningEfforts = []string{"disabled"}
	key.Limits[0].MaxValue = 100000
	if err := store.SaveAPIKey(ctx, key, time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, reply := liteHTTPPost(t, responsesURL, disabled); status != 200 {
		t.Fatalf("explicit disabled: %d %s", status, reply)
	}
	logs, err := store.ListRequestLogs(ctx, domain.RequestLogFilter{Limit: 10})
	if err != nil || len(logs.Requests) != 1 || logs.Requests[0].ReasoningEffort == nil || *logs.Requests[0].ReasoningEffort != "disabled" {
		t.Errorf("expected a single external disabled request, got %d requests: %v", len(logs.Requests), err)
	}
	key.AllowedReasoningEfforts, key.EnforcedReasoningEffort = nil, new("disabled")
	if err := store.SaveAPIKey(ctx, key, time.Now()); err != nil {
		t.Fatal(err)
	}
	const forced = `{"model":"gpt-6.3-astra","messages":[],"reasoning_effort":"high","reasoningEffort":"high","reasoning":{"effort":"high","summary":"auto"},"thinking":{"type":"enabled","effort":"high"}}`
	if status, reply := liteHTTPPost(t, chatURL, forced); status != 200 || calls.Load() != 2 {
		t.Fatalf("enforced disabled: %d %s calls=%d", status, reply, calls.Load())
	}
	source.Chat = false
	if err := store.SaveModelSource(ctx, source, nil); err != nil {
		t.Fatal(err)
	}
	key.AllowedReasoningEfforts, key.EnforcedReasoningEffort = []string{"persistent"}, nil
	if err := store.SaveAPIKey(ctx, key, time.Now()); err != nil {
		t.Fatal(err)
	}
	const translated = `{"model":"gpt-6.3-astra","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"disabled"}`
	if status, reply := liteHTTPPost(t, chatURL, translated); status != 403 || !strings.Contains(reply, "reasoning_effort_not_allowed") || calls.Load() != 2 {
		t.Fatalf("translated Chat bypassed external policy: %d %s", status, reply)
	}
}
