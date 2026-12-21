package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"codex-lb/internal/adapters/credentials"
	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

const (
	cachedWebSearch = `{"type":"web_search","external_web_access":false}`
	liveWebSearch   = `{"type":"web_search","external_web_access":true}`
	codexGLMTools   = `{"type":"function","name":"read_note","description":"Reads a note","strict":false,"parameters":{"type":"object","properties":{"key":{"type":"string"}}}},` +
		`{"type":"namespace","name":"mcp__demo","description":"Demo tools","tools":[{"type":"function","name":"lookup","strict":false,"parameters":{"type":"object","properties":{"key":{"type":"string"}}}}]}`
)

// codexGLMRequest is the request Codex 0.179.0 sends for a custom provider.
func codexGLMRequest(tools, effort string) string {
	return `{"model":"glm-5.3","instructions":"You are a coding agent.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"look up alpha"}]}],"tools":[` + tools +
		`],"tool_choice":"auto","parallel_tool_calls":true,"reasoning":{"effort":"` + effort + `","summary":"auto"},"store":false,"stream":true,"include":["reasoning.encrypted_content"],"prompt_cache_key":"synthetic","client_metadata":{"x-codex-window-id":"synthetic"}}`
}

// zaiStream is what Z.AI streamed for such a request on 2026-12-21.
var zaiStream = strings.Join([]string{
	`data: {"type":"response.created","response":{"id":"resp_glm","status":"in_progress","output":[]}}`,
	`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_call_glm","call_id":"call_glm","name":"lookup","namespace":"mcp__demo","arguments":"{\"key\": \"alpha\"}","status":"completed"}}`,
	`data: {"type":"response.completed","response":{"id":"resp_glm","status":"completed","output":[{"type":"function_call","id":"fc_call_glm","call_id":"call_glm","name":"lookup","namespace":"mcp__demo","arguments":"{\"key\": \"alpha\"}","status":"completed"}],"usage":{"input_tokens":431,"input_tokens_details":{"cached_tokens":0},"output_tokens":15,"output_tokens_details":{"reasoning_tokens":0},"tool_usage":{"web_search":{"num_requests":1}},"total_tokens":446}}}`,
}, "\n\n") + "\n\n"

type glmFixture struct {
	server *httptest.Server
	store  *sqlite.Store
	mu     sync.Mutex
	sent   []string
}

// newGLMFixture serves the model from one loopback source; the subscription
// account is paused, so nothing else can answer.
func newGLMFixture(t *testing.T, change func(*domain.ModelSource)) *glmFixture {
	t.Helper()
	f := &glmFixture{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.sent = append(f.sent, string(body))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_, _ = io.WriteString(w, `data: {"id":"chat_glm","choices":[{"index":0,"delta":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`+"\n\n"+
				`data: {"id":"chat_glm","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`+"\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, zaiStream)
	}))
	t.Cleanup(upstream.Close)
	var adapter *provider.Adapter
	server, store, proxy := wireFixtureWithProxy(t, wireProvider(func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		return adapter.Respond(ctx, target, body, emit)
	}))
	f.server, f.store = server, store
	vault, err := credentials.Open(filepath.Join(t.TempDir(), "source.key"), true)
	if err != nil {
		t.Fatal(err)
	}
	adapter = provider.New(store, fixedTokenSource{}, vault, provider.Config{HTTPClient: upstream.Client()})
	t.Cleanup(func() { _ = adapter.Close() })
	proxy.ResolvePrice = application.NewModelSourceService(store, vault).Price
	secret, err := vault.Encrypt([]byte("synthetic-source-key"))
	if err != nil {
		t.Fatal(err)
	}
	price := 0.1
	source := domain.ModelSource{ID: "src_glm", Name: "Z.AI", Kind: domain.ModelSourceZAI, BaseURL: upstream.URL + "/api/v1", Enabled: true, Responses: true,
		Models: []domain.ModelSourceModel{{Model: "glm-5.3", Enabled: true, Streaming: true, Tools: true, InputPerMillion: &price, CachedPerMillion: &price, OutputPerMillion: &price,
			RawMetadataJSON: `{"supports_reasoning":true,"supported_reasoning_levels":["low","high","max"],"default_reasoning_level":"max"}`}}}
	if change != nil {
		change(&source)
	}
	ctx := context.Background()
	if err := store.SaveModelSource(ctx, source, &domain.AccountCredential{AccountID: source.ID, ExternalKeyEncrypted: secret}); err != nil {
		t.Fatal(err)
	}
	account, err := store.GetAccount(ctx, "wire-account")
	if err != nil {
		t.Fatal(err)
	}
	account.Status = domain.AccountPaused
	if err := store.SaveAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *glmFixture) send(t *testing.T, body string) (int, string) {
	t.Helper()
	return liteHTTPPost(t, f.server.URL+"/backend-api/codex/responses", body, http.Header{})
}

func (f *glmFixture) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func sameJSON(t *testing.T, got, want string) bool {
	t.Helper()
	normal := func(raw string) string {
		var value any
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
		encoded, _ := json.Marshal(value)
		return string(encoded)
	}
	return normal(got) == normal(want)
}

// Every Codex request to GLM failed on the web search tool it declares by
// default, although Z.AI takes the whole request.
func TestCodexRequestReachesGLM(t *testing.T) {
	for name, tc := range map[string]struct{ tools, want string }{
		"default":         {codexGLMTools + "," + cachedWebSearch, codexGLMTools},
		"live web search": {codexGLMTools + "," + liveWebSearch, codexGLMTools + "," + liveWebSearch},
		"only web search": {cachedWebSearch, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGLMFixture(t, nil)
			status, answer := f.send(t, codexGLMRequest(tc.tools, "max"))
			if status != http.StatusOK || !strings.Contains(answer, `"namespace":"mcp__demo"`) {
				t.Fatalf("answer: %d %s", status, answer)
			}
			if sent := f.requests(); len(sent) != 1 || !sameJSON(t, sent[0], codexGLMRequest(tc.want, "max")) {
				t.Fatalf("Z.AI got %v", sent)
			}
			totals, err := f.store.UsageTotals(context.Background(), "wire-key", "")
			if err != nil || totals.Usage.InputTokens != 431 || totals.Usage.OutputTokens != 15 || totals.FailedCount != 0 {
				t.Fatalf("usage: %+v %v", totals, err)
			}
		})
	}
}

// A request the source cannot serve is final: with 502 Codex repeated it about
// thirty times.
func TestRequestASourceCannotServeIsAnsweredWithTheReason(t *testing.T) {
	compatible := func(source *domain.ModelSource) { source.Kind = domain.ModelSourceOpenAICompatible }
	forced := strings.Replace(codexGLMRequest(codexGLMTools+","+cachedWebSearch, "max"), `"tool_choice":"auto"`, `"tool_choice":{"type":"web_search"}`, 1)
	for name, tc := range map[string]struct {
		change     func(*domain.ModelSource)
		body, code string
	}{
		"effort":                      {nil, codexGLMRequest(codexGLMTools, "xhigh"), "reasoning_effort_unsupported"},
		"another hosted tool":         {nil, codexGLMRequest(`{"type":"code_interpreter"}`, "max"), "unsupported_capability"},
		"required cached search":      {nil, forced, "unsupported_capability"},
		"live search, not configured": {compatible, codexGLMRequest(liveWebSearch, "max"), "unsupported_capability"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGLMFixture(t, tc.change)
			status, answer := f.send(t, tc.body)
			if status != http.StatusBadRequest || !strings.Contains(answer, `"`+tc.code+`"`) || !strings.Contains(answer, "The selected model does not support") {
				t.Fatalf("answer: %d %s", status, answer)
			}
			if sent := f.requests(); len(sent) != 0 {
				t.Fatalf("the request went upstream: %v", sent)
			}
			totals, err := f.store.UsageTotals(context.Background(), "wire-key", "")
			if err != nil || totals.Usage != (domain.UsageAmount{}) {
				t.Fatalf("charged: %+v %v", totals, err)
			}
		})
	}
}

// Other sources keep their own configuration.
func TestCachedWebSearchFollowsTheSourceConfiguration(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*domain.ModelSource)
		search bool
	}{
		"not configured": {func(s *domain.ModelSource) { s.Kind = domain.ModelSourceOpenAICompatible }, false},
		"configured": {func(s *domain.ModelSource) {
			s.Kind = domain.ModelSourceOpenAICompatible
			s.ProviderConfig.AllowedHostedTools = []string{"web_search"}
		}, true},
		"Z.AI ignores the restriction": {func(s *domain.ModelSource) { s.ProviderConfig.AllowedHostedTools = []string{"web_search"} }, false},
		"Chat Completions":             {func(s *domain.ModelSource) { s.Chat, s.Responses = true, false }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGLMFixture(t, tc.change)
			status, answer := f.send(t, codexGLMRequest(codexGLMTools+","+cachedWebSearch, "max"))
			sent := f.requests()
			if status != http.StatusOK || len(sent) != 1 {
				t.Fatalf("answer: %d %s, upstream %v", status, answer, sent)
			}
			if strings.Contains(sent[0], cachedWebSearch) != tc.search || strings.Contains(sent[0], "web_search") != tc.search || !strings.Contains(sent[0], "lookup") {
				t.Fatalf("upstream request: %s", sent[0])
			}
		})
	}
}
