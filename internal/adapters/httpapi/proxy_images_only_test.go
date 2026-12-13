package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"codex-lb/internal/adapters/httpapi"
	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

func restrictWireKey(t *testing.T, store *sqlite.Store) domain.APIKey {
	t.Helper()
	key, err := store.GetAPIKey(t.Context(), "wire-key")
	if err != nil {
		t.Fatal(err)
	}
	key.ImagesOnly = true
	key.RequestPool = &domain.RequestPool{RequestsPerMinute: 10}
	if err := store.SaveAPIKey(t.Context(), key, time.Now()); err != nil {
		t.Fatal(err)
	}
	return key
}

func imageAccessRoutes(t *testing.T) (imageFixture, *application.RequestPools) {
	t.Helper()
	f := newImageFixture(t, 1, func(imageCall, int) (int, string) { return 200, imageOK })
	pools := application.NewRequestPools()
	mux := http.NewServeMux()
	proxy := application.NewProxy(f.store, nil, f.vault, application.ProxyConfig{})
	responses := httpapi.NewProxyHandler(f.store, proxy, nil)
	responses.ConfigureRequestPools(pools)
	responses.RegisterRoutes(mux)
	codex := httpapi.NewCodexOperationsHandler(f.store, f.operations, nil)
	codex.ConfigureRequestPools(pools)
	codex.RegisterRoutes(mux)
	native := httpapi.NewNativeAPIHandler(f.store, application.NewNativeAPIService(f.store, nil, nil, proxy), nil)
	native.ConfigureRequestPools(pools)
	native.RegisterRoutes(mux)
	videos := application.NewVideoService(f.store, f.vault, nil)
	if err := videos.AllowKey(t.Context(), "wire-key"); err != nil {
		t.Fatal(err)
	}
	video := httpapi.NewVideoHandler(f.store, videos)
	video.ConfigureRequestPools(pools)
	video.RegisterRoutes(mux)
	catalog := application.NewModelCatalogService(f.store, nil, nil, application.ModelCatalogConfig{})
	httpapi.NewModelCatalogHandler(f.store, catalog).RegisterPublicRoutes(mux)
	f.mux = mux
	return f, pools
}

func TestImagesOnlyRefusesOtherRoutesBeforeAdmission(t *testing.T) {
	f, pools := imageAccessRoutes(t)
	key := restrictWireKey(t, f.store)

	for _, route := range []string{
		"POST /v1/responses", "POST /backend-api/codex/responses/",
		"GET /v1/responses/", "GET /backend-api/codex/responses",
		"POST /v1/responses/compact", "POST /backend-api/codex/responses/compact/",
		"GET /v1/models", "GET /backend-api/codex/models/",
		"POST /v1/chat/completions", "POST /v1/embeddings/",
		"POST /backend-api/files", "POST /backend-api/files/file-1/uploaded",
		"GET /backend-api/codex/thread/goal/get", "POST /backend-api/codex/alpha/search",
		"POST /v1/audio/transcriptions", "POST /backend-api/transcribe",
		"POST /v1/warmup", "POST /v1/warmup/force/",
		"POST /backend-api/codex/realtime/calls", "GET /backend-api/codex/rtc_private",
		"POST /v1/realtime/calls/", "POST /v1/realtime/client_secrets",
		"GET /v1/realtime?call_id=rtc_private", "GET /v1/realtime?model=gpt-realtime",
		"POST /v1/live/calls", "POST /v1/live/client_secrets/", "GET /v1/live/rtc_private",
		"POST /video/v1/generations", "GET /video/v1/generations", "GET /video/v1/generations/job1",
	} {
		method, path, _ := strings.Cut(route, " ")
		payload := `{"model":"gpt-6-sol","input":"hello"}`
		if path == "/v1/responses" {
			payload = `{"model":"gpt-6-sol","input":"paint","tools":[{"type":"image_generation"}]}`
		}
		body := strings.NewReader(payload)
		r := httptest.NewRequest(method, path, body)
		r.Header.Set("Authorization", "Bearer synthetic-key")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"images_only"`) || body.Len() != len(payload) {
			t.Errorf("%s: status=%d, body bytes read=%d", route, w.Code, len(payload)-body.Len())
		}
	}
	if pools.Status(key).Remaining != key.RequestPool.RequestsPerMinute || len(f.stub.snapshot()) != 0 || f.pending(t) != 0 || len(f.logs(t)) != 0 {
		t.Fatal("a denied route took a request slot, called upstream or recorded usage")
	}
}

// Change the key after ingress authentication but before the use case runs.
type imageAccessBody struct {
	*strings.Reader
	restrict func()
}

func (b *imageAccessBody) Read(p []byte) (int, error) {
	if b.restrict != nil {
		b.restrict()
		b.restrict = nil
	}
	return b.Reader.Read(p)
}

func TestImagesOnlyRestrictionDuringUpload(t *testing.T) {
	f, _ := imageAccessRoutes(t)
	key, err := f.store.GetAPIKey(t.Context(), "wire-key")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/responses", "/v1/embeddings", "/v1/responses/compact", "/video/v1/generations"} {
		if err := f.store.SaveAPIKey(t.Context(), key, time.Now()); err != nil {
			t.Fatal(err)
		}
		payload := `{"model":"gpt-6-sol","input":"hello"}`
		if path == "/video/v1/generations" {
			payload = videoPinnedBody
		}
		body := &imageAccessBody{strings.NewReader(payload), func() { restrictWireKey(t, f.store) }}
		r := httptest.NewRequest("POST", path, body)
		r.Header.Set("Authorization", "Bearer synthetic-key")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		if body.restrict != nil || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "images_only") {
			t.Errorf("%s: did not recheck current key after upload, status=%d", path, w.Code)
		}
	}
	if len(f.stub.snapshot()) != 0 || f.pending(t) != 0 || len(f.logs(t)) != 0 {
		t.Fatal("late access refusal reached the provider or reserved usage")
	}
}

func TestImagesOnlyDedicatedRoutesAndPersonalUsageOnKeylessNetwork(t *testing.T) {
	f := newImageFixture(t, 1, func(imageCall, int) (int, string) { return 200, imageOK })
	if err := f.store.EnsureLocalProxyKey(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := true
	proxy := application.NewProxy(f.store, wireProvider(func(_ context.Context, target application.ResponseTarget, _ json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		if first {
			first = false
			if target.KeyID != "wire-key" {
				t.Error("recognized bearer was replaced by the keyless principal")
			}
		} else if target.KeyID != domain.LocalProxyKeyID {
			t.Error("keyless traffic lost its local principal")
		}
		return wireComplete("local_response", emit)
	}), f.vault, application.ProxyConfig{})
	httpapi.NewProxyHandler(f.store, proxy, nil).RegisterRoutes(f.mux)
	httpapi.NewKeyUsageHandler(f.store).RegisterPublicRoutes(f.mux)
	api := httpapi.New(f.store, f.vault, httpapi.Config{UnauthenticatedClientCIDRs: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}, nil)
	handler := api.Handler(f.mux, nil)
	request := func(method, path, token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "192.0.2.1:1234"
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	const chat = `{"model":"gpt-6-sol","input":"hello"}`
	if w := request("POST", "/v1/responses", "synthetic-key", chat); w.Code != http.StatusOK {
		t.Fatalf("ordinary bearer before restriction: %d", w.Code)
	}
	before, err := f.store.UsageTotals(t.Context(), "wire-key", "")
	if err != nil || before.RequestCount != 1 {
		t.Fatal("ordinary request did not retain the bearer identity")
	}
	key := restrictWireKey(t, f.store)
	if w := request("POST", "/v1/responses", "synthetic-key", chat); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "images_only") {
		t.Fatalf("restricted bearer on keyless network: %d", w.Code)
	}
	for _, token := range []string{"", "placeholder"} {
		if w := request("POST", "/v1/responses", token, chat); w.Code != http.StatusOK {
			t.Fatalf("keyless request: %d %s", w.Code, w.Body)
		}
	}
	for _, base := range []string{"/v1/images/", "/backend-api/codex/images/"} {
		for _, suffix := range []string{"", "/"} {
			for operation, body := range map[string]string{
				"generations": `{"prompt":"a boat"}`,
				"edits":       `{"prompt":"add a sail","images":[{"image_url":"data:image/png;base64,Zm9v"}]}`,
			} {
				path := base + operation + suffix
				if w := request("POST", path, "synthetic-key", body); w.Code != http.StatusOK || w.Body.String() != imageOK {
					t.Fatalf("%s: %d %s", path, w.Code, w.Body)
				}
			}
		}
	}
	totals, err := f.store.UsageTotals(t.Context(), key.ID, "")
	if err != nil || totals.RequestCount != 9 || totals.Usage.CostMicrodollars != before.Usage.CostMicrodollars+8*imageOKCost || f.pending(t) != 0 || len(f.stub.snapshot()) != 8 {
		t.Fatalf("image accounting for the bearer: %+v %v", totals, err)
	}
	for _, path := range []string{"/v1/usage", "/api/codex/usage/", "/v1/usage/reports/"} {
		w := request("GET", path, "synthetic-key", "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if path == "/v1/usage" {
			var own application.KeySelfUsage
			if json.Unmarshal(w.Body.Bytes(), &own) != nil || own.RequestCount != 9 {
				t.Fatal("self usage did not stay scoped to the image key")
			}
		}
	}
}

func TestImagesOnlyGroupChangeAppliesToOpenForkWebSocket(t *testing.T) {
	f := newForkFixture(t, domain.APIKey{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	group := domain.AccountGroup{ID: "art", Name: "Art", AccountIDs: []string{"fork-a"}}
	if err := f.store.SaveGroup(ctx, group, time.Now()); err != nil {
		t.Fatal(err)
	}
	parent, err := f.store.GetAPIKey(ctx, "parent-key")
	if err != nil {
		t.Fatal(err)
	}
	parent.GroupID = &group.ID
	if err := f.store.SaveAPIKey(ctx, parent, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, token := f.createFork(t, `{"name":"drawing"}`)
	url := "ws" + strings.TrimPrefix(f.server.URL, "http") + "/backend-api/codex/responses/"
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	turn := func() string {
		t.Helper()
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-6-sol","input":"hello"}`)); err != nil {
			t.Fatal(err)
		}
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if !strings.Contains(turn(), "response.completed") {
		t.Fatal("unrestricted fork did not complete its first turn")
	}
	group.ImagesOnly = true
	if err := f.store.SaveGroup(ctx, group, time.Now()); err != nil {
		t.Fatal(err)
	}
	if frame := turn(); !strings.Contains(frame, `"status":403`) || !strings.Contains(frame, `"code":"images_only"`) {
		t.Fatalf("open socket missed group restriction: %s", frame)
	}
	if answer := f.respond(t, parentSecret, "gpt-6-sol"); answer.status != 403 || errorField(answer, "code") != "images_only" {
		t.Fatalf("parent missed group restriction: %d", answer.status)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.accounts) != 1 {
		t.Fatalf("upstream calls: %d", len(f.accounts))
	}
}

func TestImagesOnlyRejectsExistingRealtimeSecretAndBrowserKey(t *testing.T) {
	f := newRealtimeAppFixture(t)
	res := f.post(t, "/v1/realtime/client_secrets", "application/json", `{}`, "synthetic-key")
	var secret struct{ Value string }
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&secret) != nil || secret.Value == "" {
		t.Fatal("could not issue client secret before restriction")
	}
	restrictWireKey(t, f.store)
	for _, value := range []string{secret.Value, "synthetic-key"} {
		conn, response, err := f.dial(t, "?model=gpt-realtime", nil, "realtime", "openai-insecure-api-key."+value)
		if conn != nil {
			conn.CloseNow()
		}
		if err == nil || response == nil || response.StatusCode != 403 {
			t.Fatal("browser handshake did not reject restricted credential")
		}
	}
	if call := f.post(t, "/v1/realtime/calls", "application/sdp", "v=offer\r\n", secret.Value); call.StatusCode != 403 {
		t.Fatalf("client secret survived restriction: %d", call.StatusCode)
	}
	if dials, _, _, calls := f.stub.snapshot(); len(dials)+len(calls) != 0 {
		t.Fatal("restricted Realtime credentials reached upstream")
	}
}
