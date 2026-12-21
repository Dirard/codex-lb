package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"codex-lb/internal/adapters/credentials"
	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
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

const subscriptionPath, sourcePath = "/codex/", "/api/v1/"

type glmFixture struct {
	server *httptest.Server
	store  *sqlite.Store
	mu     sync.Mutex
	sent   []string
	refuse string // Path part of the provider that is out of quota.
}

// newGLMFixture serves the model from one loopback source; the subscription
// account is paused, so nothing else can answer.
func newGLMFixture(t *testing.T, change func(*domain.ModelSource)) *glmFixture {
	t.Helper()
	f := newGLMAndSubscriptionFixture(t, change)
	ctx := context.Background()
	account, err := f.store.GetAccount(ctx, "wire-account")
	if err != nil {
		t.Fatal(err)
	}
	account.Status = domain.AccountPaused
	if err := f.store.SaveAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	return f
}

func newGLMAndSubscriptionFixture(t *testing.T, change func(*domain.ModelSource)) *glmFixture {
	t.Helper()
	f := &glmFixture{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.sent = append(f.sent, string(body))
		n, refused := len(f.sent), f.refuse != "" && strings.Contains(r.URL.Path, f.refuse)
		f.mu.Unlock()
		if refused {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"type":"`+map[bool]string{true: "usage_limit_reached", false: "insufficient_quota"}[f.refuse == subscriptionPath]+`","code":"insufficient_quota","message":"limit"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_, _ = io.WriteString(w, `data: {"id":"chat_glm","choices":[{"index":0,"delta":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`+"\n\n"+
				`data: {"id":"chat_glm","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`+"\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, strings.ReplaceAll(zaiStream, "resp_glm", fmt.Sprintf("resp_%d", n)))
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
	adapter = provider.New(store, fixedTokenSource{}, vault, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL + "/codex"})
	t.Cleanup(func() { _ = adapter.Close() })
	sources, prices := application.NewModelSourceService(store, vault), application.NewModelPricingService(store, nil)
	proxy.ResolvePrice = func(ctx context.Context, account domain.Account, model string) (pricing.Price, error) {
		if account.Kind == domain.AccountExternal {
			return sources.Price(ctx, account, model)
		}
		return prices.ResolveCodex(ctx, model)
	}
	compaction := application.NewCodexOperations(store, store, adapter, time.Hour)
	compaction.ConfigureAdmission(proxy)
	compaction.ConfigureAccountSelection(proxy)
	compaction.ConfigurePrice(proxy.ResolvePrice)
	proxy.ConfigureCompaction(compaction)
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
	if err := store.SaveModelSource(context.Background(), source, &domain.AccountCredential{AccountID: source.ID, ExternalKeyEncrypted: secret}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *glmFixture) send(t *testing.T, body string) (int, string) {
	t.Helper()
	return liteHTTPPost(t, f.server.URL+"/backend-api/codex/responses", body, http.Header{})
}

// sendIn sends one turn of a Codex chat.
func (f *glmFixture) sendIn(t *testing.T, chat, body string) (int, string) {
	t.Helper()
	return liteHTTPPost(t, f.server.URL+"/backend-api/codex/responses", body, http.Header{"Session-Id": {"session-" + chat}, "Thread-Id": {chat}})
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
		"effort":                   {nil, codexGLMRequest(codexGLMTools, "xhigh"), "reasoning_effort_unsupported"},
		"another hosted tool":      {nil, codexGLMRequest(`{"type":"code_interpreter"}`, "max"), "unsupported_capability"},
		"required cached search":   {nil, forced, "unsupported_capability"},
		"required live search":     {compatible, strings.Replace(forced, cachedWebSearch, liveWebSearch, 1), "unsupported_capability"},
		"search, not configured":   {compatible, codexGLMRequest(`{"type":"web_search"}`, "max"), "unsupported_capability"},
		"effort without reasoning": {func(s *domain.ModelSource) { s.Models[0].RawMetadataJSON = "" }, codexGLMRequest(codexGLMTools, "high"), "unsupported_capability"},
		"streaming":                {func(s *domain.ModelSource) { s.Models[0].Streaming = false }, codexGLMRequest(codexGLMTools, "max"), "streaming_unsupported"},
		"Responses":                {func(s *domain.ModelSource) { compatible(s); s.Responses, s.Embeddings = false, true }, codexGLMRequest(codexGLMTools, "max"), "responses_protocol_unsupported"},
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

// Codex declares its search in every request: cached by default, live with
// full access. A source gets it only when it can run it as declared.
func TestDeclaredWebSearchFollowsTheSource(t *testing.T) {
	const indexed = `{"type":"web_search","external_web_access":true,"indexed_web_access":true}`
	compatible := func(s *domain.ModelSource) { s.Kind = domain.ModelSourceOpenAICompatible }
	configured := func(s *domain.ModelSource) { s.ProviderConfig.AllowedHostedTools = []string{"web_search"} }
	chat := func(s *domain.ModelSource) { s.Chat, s.Responses = true, false }
	for name, tc := range map[string]struct {
		change       []func(*domain.ModelSource)
		cached, live bool
	}{
		"Z.AI":                   {nil, false, true},
		"Z.AI, configured":       {[]func(*domain.ModelSource){configured}, false, true},
		"Z.AI Chat":              {[]func(*domain.ModelSource){chat}, false, false},
		"compatible":             {[]func(*domain.ModelSource){compatible}, false, false},
		"compatible Chat":        {[]func(*domain.ModelSource){compatible, chat}, false, false},
		"compatible, configured": {[]func(*domain.ModelSource){compatible, configured}, true, true},
	} {
		for tool, kept := range map[string]bool{cachedWebSearch: tc.cached, liveWebSearch: tc.live, indexed: tc.live} {
			t.Run(name+"/"+tool, func(t *testing.T) {
				f := newGLMFixture(t, func(s *domain.ModelSource) {
					for _, change := range tc.change {
						change(s)
					}
				})
				status, answer := f.send(t, codexGLMRequest(codexGLMTools+","+tool, "max"))
				sent := f.requests()
				if status != http.StatusOK || len(sent) != 1 {
					t.Fatalf("answer: %d %s, upstream %v", status, answer, sent)
				}
				if strings.Contains(sent[0], tool) != kept || strings.Contains(sent[0], "web_search") != kept || !strings.Contains(sent[0], "lookup") {
					t.Fatalf("upstream request: %s", sent[0])
				}
			})
		}
	}
}

// Codex sends a reasoning object in every request, also without an effort.
func TestReasoningWithoutEffortNeedsNoReasoningModel(t *testing.T) {
	for name, chat := range map[string]bool{"Responses": false, "Chat Completions": true} {
		for _, reasoning := range []string{`{"summary":"auto"}`, `{}`} {
			t.Run(name+"/"+reasoning, func(t *testing.T) {
				f := newGLMFixture(t, func(s *domain.ModelSource) {
					s.Models[0].RawMetadataJSON, s.Chat, s.Responses = "", chat, !chat
				})
				status, answer := f.send(t, strings.Replace(codexGLMRequest(codexGLMTools, "max"), `{"effort":"max","summary":"auto"}`, reasoning, 1))
				sent := f.requests()
				if status != http.StatusOK || len(sent) != 1 || strings.Contains(sent[0], `"reasoning":`) || !strings.Contains(sent[0], "lookup") {
					t.Fatalf("answer: %d %s, upstream %v", status, answer, sent)
				}
			})
		}
	}
}

// turn sends a request in a chat and checks the refusal, if one is expected:
// final, with the reason in words and without an upstream request.
func (f *glmFixture) turn(t *testing.T, name, chat, body string, status int, reason ...string) {
	t.Helper()
	before := len(f.requests())
	got, answer := f.sendIn(t, chat, body)
	sent := len(f.requests()) - before
	if got != status || (sent != 0) != (status == http.StatusOK || status == http.StatusTooManyRequests) {
		t.Fatalf("%s: %d, %d upstream: %s", name, got, sent, answer)
	}
	for _, text := range reason {
		if !strings.Contains(answer, text) {
			t.Fatalf("%s: no %q in %s", name, text, answer)
		}
	}
}

var (
	glmTurn = codexGLMRequest(codexGLMTools, "high")
	gptTurn = strings.Replace(glmTurn, "glm-5.3", "gpt-6-luna", 1)
)

func compactionOf(turn string) string {
	return strings.Replace(turn, `"text":"look up alpha"}]}`, `"text":"look up alpha"}]},{"type":"compaction_trigger"}`, 1)
}

// A chat keeps its provider. A model of another one is refused with that
// reason, not with a missing price or permission.
func TestChatNamesItsProviderWhenTheModelBelongsToAnother(t *testing.T) {
	const code, advice = `"model_not_available"`, "start a new chat"
	t.Run("both directions", func(t *testing.T) {
		f := newGLMAndSubscriptionFixture(t, nil)
		f.turn(t, "GLM starts a chat", "a", glmTurn, 200)
		f.turn(t, "GPT in the GLM chat", "a", gptTurn, 400, code, advice)
		f.turn(t, "GLM goes on", "a", glmTurn, 200)
		f.turn(t, "GPT starts a chat", "b", gptTurn, 200)
		f.turn(t, "GLM in the GPT chat", "b", glmTurn, 400, code, advice)
		f.turn(t, "compaction for GLM in the GPT chat", "b", compactionOf(glmTurn), 400, code, advice)
		f.turn(t, "GPT goes on", "b", gptTurn, 200)
	})
	for name, tc := range map[string]struct{ path, own, other string }{
		"GPT out of quota": {subscriptionPath, gptTurn, glmTurn},
		"GLM out of quota": {sourcePath, glmTurn, gptTurn},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGLMAndSubscriptionFixture(t, nil)
			f.turn(t, "first turn", "a", tc.own, 200)
			f.mu.Lock()
			f.refuse = tc.path
			f.mu.Unlock()
			if status, answer := f.sendIn(t, "a", tc.own); status == http.StatusOK {
				t.Fatalf("quota refusal: %d %s", status, answer)
			}
			f.turn(t, "the other provider's model", "a", tc.other, 400, code, advice)
			f.turn(t, "the advice", "b", tc.other, 200)
		})
	}
	for name, tc := range map[string]struct{ account, own, other string }{
		"GPT account gone": {"wire-account", gptTurn, glmTurn},
		"GLM source gone":  {"src_glm", glmTurn, gptTurn},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGLMAndSubscriptionFixture(t, nil)
			f.turn(t, "first turn", "a", tc.own, 200)
			account, err := f.store.GetAccount(t.Context(), tc.account)
			if err != nil {
				t.Fatal(err)
			}
			account.Status = domain.AccountPaused
			if err := f.store.SaveAccount(t.Context(), account); err != nil {
				t.Fatal(err)
			}
			f.turn(t, "the other provider's model", "a", tc.other, 400, code, advice)
			f.turn(t, "the advice", "b", tc.other, 200)
		})
	}
	t.Run("a model that nobody serves", func(t *testing.T) {
		f := newGLMAndSubscriptionFixture(t, nil)
		f.turn(t, "GLM starts a chat", "a", glmTurn, 200)
		ctx := context.Background()
		source, err := f.store.GetModelSource(ctx, "src_glm")
		if err != nil {
			t.Fatal(err)
		}
		source.Models[0].Model = "glm-5.4"
		if err := f.store.SaveModelSource(ctx, source, nil); err != nil {
			t.Fatal(err)
		}
		f.turn(t, "the retired model", "a", glmTurn, 404, code, "No permitted account")
		f.turn(t, "the new model", "a", strings.Replace(glmTurn, "glm-5.3", "glm-5.4", 1), 200)
	})
	t.Run("a refused chat may use another source of its provider", func(t *testing.T) {
		f := newGLMAndSubscriptionFixture(t, nil)
		f.turn(t, "GLM starts a chat", "a", glmTurn, 200)
		f.mu.Lock()
		f.refuse = sourcePath
		f.mu.Unlock()
		_, _ = f.sendIn(t, "a", glmTurn)
		f.mu.Lock()
		f.refuse = ""
		f.mu.Unlock()
		ctx := context.Background()
		second, err := f.store.GetModelSource(ctx, "src_glm")
		if err != nil {
			t.Fatal(err)
		}
		credential, err := f.store.GetAccountCredential(ctx, "src_glm")
		if err != nil {
			t.Fatal(err)
		}
		second.ID, second.Name, credential.AccountID = "src_glm2", "Z.AI 2", "src_glm2"
		second.Models = append([]domain.ModelSourceModel(nil), second.Models...)
		second.Models[0].Model = "glm-5.4"
		if err := f.store.SaveModelSource(ctx, second, &credential); err != nil {
			t.Fatal(err)
		}
		f.turn(t, "a model of the second source", "a", strings.Replace(glmTurn, "glm-5.3", "glm-5.4", 1), 200)
	})
}

// Codex compacts a chat remotely when its provider is named OpenAI. A source
// cannot do that; the answer says what to change, over HTTP and WebSocket.
func TestCompactionOfASourceChatNamesTheReason(t *testing.T) {
	const code, setting = `"compaction_unsupported"`, `capabilities = { remote_compaction = `
	overWebSocket := func(t *testing.T, f *glmFixture) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		client := interruptConnection(t, ctx, f.server, "/backend-api/codex/responses")
		interruptWrite(t, ctx, client, strings.Replace(compactionOf(glmTurn), `{"model"`, `{"type":"response.create","model"`, 1))
		if frame := string(interruptExpect(t, ctx, client, "error")); !strings.Contains(frame, code) || !strings.Contains(frame, setting) || !strings.Contains(frame, `"status":400`) {
			t.Fatalf("WebSocket: %s", frame)
		}
	}
	both := newGLMAndSubscriptionFixture(t, nil)
	both.turn(t, "GLM turn", "known", glmTurn, 200)
	both.turn(t, "known chat", "known", compactionOf(glmTurn), 400, code, setting)
	both.turn(t, "unknown chat", "unknown", compactionOf(glmTurn), 400, code, setting)
	overWebSocket(t, both)
	only := newGLMFixture(t, nil)
	only.turn(t, "source only", "unknown", compactionOf(glmTurn), 400, code, setting)
	overWebSocket(t, only)
}
