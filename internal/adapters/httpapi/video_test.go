package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"codex-lb/internal/adapters/credentials"
	"codex-lb/internal/adapters/httpapi"
	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/adapters/xai"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

const videoPinnedBody = `{"model":"grok-imagine-video-1.5","prompt":"The boat turns.","image":{"url":"data:image/jpeg;base64,Zmlyc3Q="},"last_frame":{"url":"data:image/jpeg;base64,bGFzdA=="},"duration":2,"resolution":"480p"}`

type videoCreate struct {
	account string
	body    string
}

// xaiStub is a loopback xAI: an access token names its account, and refresh
// rotates the refresh token as the real endpoint does.
type xaiStub struct {
	mu        sync.Mutex
	creates   []videoCreate
	gets      []string
	refreshes map[string]int
	onRefresh func()
	revoked   []string
	create    func(account string, index int) (int, string, http.Header)
	get       func(account, id string) (int, string)
	refused   map[string]bool
	reject401 map[string]bool
	jobSeq    atomic.Int64
	server    *httptest.Server
	// nextLogin is the account the next device sign-in belongs to, and
	// deviceAnswer holds a refusal to give instead of its tokens.
	nextLogin    string
	deviceAnswer map[string]string
	billing      map[string]videoBilling
	scopes       map[string]string
	// responses records text requests; respond and models answer them.
	responses []videoCreate
	respond   func(account string, index int) (int, string)
	models    func() (int, string)
}

type videoBilling struct {
	status int
	body   string
}

func newXAIStub(t *testing.T) *xaiStub {
	t.Helper()
	stub := &xaiStub{refreshes: map[string]int{}, refused: map[string]bool{}, reject401: map[string]bool{}, deviceAnswer: map[string]string{}, billing: map[string]videoBilling{}, scopes: map[string]string{}}
	stub.create = func(string, int) (int, string, http.Header) {
		return 200, fmt.Sprintf(`{"request_id":"upstream-%d"}`, stub.jobSeq.Add(1)), nil
	}
	stub.get = func(string, string) (int, string) {
		return 200, `{"status":"done","video":{"url":"https://vidgen.example.invalid/a.mp4","duration":2},"usage":{"cost_in_usd_ticks":1800000000},"progress":100}`
	}
	stub.respond = func(string, int) (int, string) { return 200, grokTextStream }
	stub.models = func() (int, string) { return 200, grokLanguageModels }
	stub.server = httptest.NewServer(http.HandlerFunc(stub.serve))
	t.Cleanup(stub.server.Close)
	return stub
}

func (x *xaiStub) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/oauth2/userinfo" {
		account, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "access-"), "-")
		_, _ = fmt.Fprintf(w, `{"sub":"user-%s","email":"%s@example.invalid"}`, account, account)
		return
	}
	if r.URL.Path == "/oauth2/device/code" {
		form, _ := url.ParseQuery(string(body))
		x.mu.Lock()
		next := x.nextLogin
		x.scopes[next] = form.Get("scope")
		x.mu.Unlock()
		if next == "" {
			w.WriteHeader(500)
			return
		}
		_, _ = fmt.Fprintf(w, `{"device_code":"device-%s","user_code":"CODE-%s","verification_uri":"https://accounts.example.invalid/device","verification_uri_complete":"https://accounts.example.invalid/device?user_code=CODE-%s","interval":5,"expires_in":1800}`, next, next, next)
		return
	}
	if r.URL.Path == "/oauth2/token" || r.URL.Path == "/oauth2/revoke" {
		values := strings.Split(string(body), "&")
		fields := map[string]string{}
		for _, value := range values {
			name, field, _ := strings.Cut(value, "=")
			fields[name] = field
		}
		x.mu.Lock()
		defer x.mu.Unlock()
		if r.URL.Path == "/oauth2/revoke" {
			x.revoked = append(x.revoked, fields["token"])
			return
		}
		if fields["grant_type"] == "urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code" {
			account := strings.TrimPrefix(fields["device_code"], "device-")
			if answer := x.deviceAnswer[account]; answer != "" {
				w.WriteHeader(400)
				_, _ = fmt.Fprintf(w, `{"error":%q}`, answer)
				return
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"access-%s-0","refresh_token":"refresh-%s-0","id_token":"unused","expires_in":21600,"token_type":"Bearer"}`, account, account)
			return
		}
		account, _, _ := strings.Cut(strings.TrimPrefix(fields["refresh_token"], "refresh-"), "-")
		if x.refused[account] || fields["client_id"] != "synthetic-cli-client" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		x.refreshes[account]++
		if x.onRefresh != nil {
			x.onRefresh()
		}
		count := x.refreshes[account]
		_, _ = fmt.Fprintf(w, `{"access_token":"access-%s-%d","refresh_token":"refresh-%s-%d","expires_in":21600,"token_type":"Bearer"}`, account, count, account, count)
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	account, version, _ := strings.Cut(strings.TrimPrefix(token, "access-"), "-")
	x.mu.Lock()
	rejected := x.reject401[account+"-"+version]
	x.mu.Unlock()
	if rejected {
		w.WriteHeader(401)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/billing":
		x.mu.Lock()
		answer, known := x.billing[account]
		granted := x.scopes[account]
		x.mu.Unlock()
		// As at xAI: without this permission the route refuses, whatever else is known.
		if !strings.Contains(" "+granted+" ", " grok-cli:access ") {
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"error":"User does not have Grok Code CLI permission"}`)
			return
		}
		if !known {
			answer = videoBilling{status: 200, body: `{"config":{"creditUsagePercent":1.0,"currentPeriod":{"end":"2099-01-01T00:00:00.000+00:00"}}}`}
		}
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/language-models":
		status, payload := x.models()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, payload)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/responses":
		if status, refusal := xaiRefusal(body); status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, refusal)
			return
		}
		x.mu.Lock()
		index := len(x.responses)
		x.responses = append(x.responses, videoCreate{account: account, body: string(body)})
		x.mu.Unlock()
		status, payload := x.respond(account, index)
		if status == http.StatusOK {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, payload)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/generations":
		x.mu.Lock()
		index := len(x.creates)
		x.creates = append(x.creates, videoCreate{account: account, body: string(body)})
		x.mu.Unlock()
		status, payload, headers := x.create(account, index)
		for name, value := range headers {
			w.Header()[name] = value
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, payload)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/videos/"):
		x.mu.Lock()
		x.gets = append(x.gets, account)
		x.mu.Unlock()
		status, payload := x.get(account, strings.TrimPrefix(r.URL.Path, "/v1/videos/"))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, payload)
	default:
		w.WriteHeader(404)
	}
}

func (x *xaiStub) createCalls() []videoCreate {
	x.mu.Lock()
	defer x.mu.Unlock()
	return append([]videoCreate(nil), x.creates...)
}

func (x *xaiStub) getCalls() []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return append([]string(nil), x.gets...)
}

type videoFixture struct {
	stub    *xaiStub
	store   *sqlite.Store
	service *application.VideoService
	mux     *http.ServeMux
}

func newVideoFixture(t *testing.T, accounts ...string) videoFixture {
	t.Helper()
	stub := newXAIStub(t)
	_, store, proxy := wireFixtureWithProxy(t, nil)
	vault, err := credentials.Open(filepath.Join(t.TempDir(), "video-key"), true)
	if err != nil {
		t.Fatal(err)
	}
	service := application.NewVideoService(store, vault, xai.New(xai.Config{HTTPClient: stub.server.Client(), APIBaseURL: stub.server.URL, AuthBaseURL: stub.server.URL, BillingBaseURL: stub.server.URL, ClientID: "synthetic-cli-client"}))
	service.ConfigureAdmission(proxy)
	mux := http.NewServeMux()
	httpapi.NewVideoHandler(store, service).RegisterRoutes(mux)
	f := videoFixture{stub: stub, store: store, service: service, mux: mux}
	for _, account := range accounts {
		signInVideoAccount(t, f, account)
	}
	if err := service.AllowKey(context.Background(), "wire-key"); err != nil {
		t.Fatal(err)
	}
	return f
}

// signInVideoAccount runs a device sign-in that the stub approves at once.
func signInVideoAccount(t *testing.T, f videoFixture, account string) {
	t.Helper()
	ctx := context.Background()
	f.stub.mu.Lock()
	f.stub.nextLogin = account
	f.stub.mu.Unlock()
	login, err := f.service.StartLogin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	status, err := f.service.LoginStatus(ctx, login.FlowID)
	if err != nil || status.Status != "success" {
		t.Fatalf("sign-in of %s: %+v %v", account, status, err)
	}
}

func (f videoFixture) request(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer synthetic-key")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f videoFixture) createJob(t *testing.T) string {
	t.Helper()
	w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	if w.Code != http.StatusAccepted {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var job struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil || job.ID == "" {
		t.Fatalf("create body: %s", w.Body.String())
	}
	return job.ID
}

func (f videoFixture) accountStatus(t *testing.T, email string) domain.VideoAccount {
	t.Helper()
	accounts, err := f.service.ListAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range accounts {
		if account.Email == email+"@example.invalid" {
			return account.VideoAccount
		}
	}
	t.Fatalf("no account %s", email)
	return domain.VideoAccount{}
}

func TestVideoFirstLastFrameAndTextRoundTrip(t *testing.T) {
	f := newVideoFixture(t, "one")
	w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	if w.Code != http.StatusAccepted || strings.Contains(w.Body.String(), "upstream-") || strings.Contains(w.Body.String(), "one") {
		t.Fatalf("created job names its upstream: %d %s", w.Code, w.Body.String())
	}
	calls := f.stub.createCalls()
	if len(calls) != 1 || calls[0].body != videoPinnedBody {
		t.Fatalf("frames were not forwarded unchanged: %+v", calls)
	}
	var job struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Mode   string `json:"mode"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil || !strings.HasPrefix(job.ID, "vid_") || job.Status != "pending" || job.Mode != "first_last_frame" {
		t.Fatalf("job: %s", w.Body.String())
	}
	status := f.request(http.MethodGet, "/video/v1/generations/"+job.ID, "")
	var done struct {
		Status  string   `json:"status"`
		CostUSD *float64 `json:"cost_usd"`
		Video   struct {
			URL string `json:"url"`
		} `json:"video"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &done); err != nil || status.Code != 200 || done.Status != "done" || done.Video.URL == "" || done.CostUSD == nil || *done.CostUSD != 0.18 {
		t.Fatalf("status: %d %s", status.Code, status.Body.String())
	}
	if again := f.request(http.MethodGet, "/video/v1/generations/"+job.ID, ""); again.Code != 200 || len(f.stub.getCalls()) != 1 {
		t.Fatalf("a finished job called xAI again: %d gets", len(f.stub.getCalls()))
	}
}

func TestVideoRequestsAreValidatedBeforeAnyJob(t *testing.T) {
	f := newVideoFixture(t, "one")
	frame := `{"url":"data:image/png;base64,Zm9v"}`
	keyframe := `{"image":` + frame + `,"timestamp_s":1}`
	for _, test := range []struct{ name, body, param string }{
		{"not an object", `[]`, ""},
		{"unknown model", `{"model":"gpt-image-2","prompt":"x"}`, "model"},
		{"unknown field", `{"model":"grok-imagine-video","prompt":"x","storage_options":{"filename":"a"}}`, "storage_options"},
		{"upload target", `{"model":"grok-imagine-video","prompt":"x","output":{"upload_url":"https://example.invalid"}}`, "output"},
		{"file reference", `{"model":"grok-imagine-video","image":{"file_id":"file-1"}}`, "image"},
		{"no prompt or frame", `{"model":"grok-imagine-video"}`, "prompt"},
		{"long clip", `{"model":"grok-imagine-video","prompt":"x","duration":16}`, "duration"},
		{"short clip", `{"model":"grok-imagine-video","prompt":"x","duration":0}`, "duration"},
		{"last frame on classic", `{"model":"grok-imagine-video","prompt":"x","last_frame":` + frame + `}`, "last_frame"},
		{"last frame on lite", `{"model":"grok-imagine-video-1.5-lite","prompt":"x","last_frame":` + frame + `}`, "last_frame"},
		{"five keyframes", `{"model":"grok-imagine-video-1.5","keyframes":[` + strings.TrimSuffix(strings.Repeat(keyframe+",", 5), ",") + `]}`, "keyframes"},
		{"keyframe at the end", `{"model":"grok-imagine-video-1.5","duration":2,"keyframes":[{"image":` + frame + `,"timestamp_s":2}]}`, "keyframes"},
		{"bad resolution", `{"model":"grok-imagine-video","prompt":"x","resolution":"4k"}`, "resolution"},
		{"bad aspect", `{"model":"grok-imagine-video","prompt":"x","aspect_ratio":"7:1"}`, "aspect_ratio"},
	} {
		w := f.request(http.MethodPost, "/video/v1/generations", test.body)
		code, param := errorParam(t, w.Body.Bytes())
		if w.Code != 400 || code != "invalid_request" || param != test.param {
			t.Fatalf("%s: %d %s", test.name, w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/video/v1/generations", strings.NewReader("{}"))
	r.ContentLength = 65 << 20 // Above the default 64 MiB key share.
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer synthetic-key")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if code, _ := errorParam(t, w.Body.Bytes()); w.Code != 503 || code != "local_capacity_exceeded" || w.Header().Get("Retry-After") == "" {
		t.Fatalf("request above key share: %d %s", w.Code, w.Body.String())
	}
	jobs, err := f.store.VideoJobEntries(context.Background(), nil, 10)
	if err != nil || len(jobs) != 0 || len(f.stub.createCalls()) != 0 {
		t.Fatalf("an invalid request created work: %+v %v", jobs, err)
	}
}

func TestVideoAccessIsDeniedUntilTheKeyIsListed(t *testing.T) {
	f := newVideoFixture(t, "one")
	ctx := context.Background()
	if err := f.service.DenyKey(ctx, "wire-key"); err != nil {
		t.Fatal(err)
	}
	for _, request := range [][2]string{{http.MethodPost, "/video/v1/generations"}, {http.MethodGet, "/video/v1/generations"}, {http.MethodGet, "/video/v1/generations/vid_x"}} {
		w := f.request(request[0], request[1], videoPinnedBody)
		if code, _ := errorParam(t, w.Body.Bytes()); w.Code != 403 || code != "video_access_denied" {
			t.Fatalf("%v: %d %s", request, w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/video/v1/generations", strings.NewReader(videoPinnedBody))
	r.Header.Set("Content-Type", "application/json")
	noKey := httptest.NewRecorder()
	f.mux.ServeHTTP(noKey, r)
	if noKey.Code != 401 || len(f.stub.createCalls()) != 0 {
		t.Fatalf("a request without a key: %d", noKey.Code)
	}
	if err := f.service.AllowKey(ctx, domain.LocalProxyKeyID); err == nil {
		t.Fatal("the internal principal was allowed")
	}
	if err := f.service.AllowKey(ctx, "wire-key"); err != nil {
		t.Fatal(err)
	}
	key, err := f.store.GetAPIKey(ctx, "wire-key")
	if err != nil {
		t.Fatal(err)
	}
	key.IsActive = false
	if err := f.store.SaveAPIKey(ctx, key, time.Now()); err != nil {
		t.Fatal(err)
	}
	if w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody); w.Code != 401 {
		t.Fatalf("an inactive listed key: %d", w.Code)
	}
}

func TestVideoImagesOnlyAfterAdmission(t *testing.T) {
	f := newVideoFixture(t, "one")
	admission := &restrictAtAdmission{t: t, store: f.store}
	f.service.ConfigureAdmission(admission)
	w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	if code, _ := errorParam(t, w.Body.Bytes()); w.Code != http.StatusForbidden || code != "images_only" {
		t.Fatalf("queued generation: %d %s", w.Code, w.Body)
	}
	entries, err := f.store.VideoJobEntries(t.Context(), nil, 10)
	if err != nil || len(entries) != 0 || len(f.stub.createCalls()) != 0 || admission.released != 1 {
		t.Fatalf("queued generation left a job, a call or a lease: %+v %v", entries, err)
	}
}

func TestVideoImagesOnlyStopsRetriesAndRefresh(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		duringToken bool
	}{
		{"next account", http.StatusTooManyRequests, false},
		{"before refresh", http.StatusUnauthorized, false},
		{"during refresh", http.StatusUnauthorized, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVideoFixture(t, "one", "two")
			ctx := t.Context()
			group := domain.AccountGroup{ID: "art", Name: "Art"}
			if err := f.store.SaveGroup(ctx, group, time.Now()); err != nil {
				t.Fatal(err)
			}
			key, err := f.store.GetAPIKey(ctx, "wire-key")
			if err != nil {
				t.Fatal(err)
			}
			key.GroupID = &group.ID
			if err := f.store.SaveAPIKey(ctx, key, time.Now()); err != nil {
				t.Fatal(err)
			}
			group.ImagesOnly = true
			restrict := func() {
				if err := f.store.SaveGroup(ctx, group, time.Now()); err != nil {
					t.Error(err)
				}
			}
			f.stub.create = func(_ string, index int) (int, string, http.Header) {
				if index != 0 {
					return 200, `{"request_id":"unexpected"}`, nil
				}
				if !tc.duringToken {
					restrict()
				}
				return tc.status, `{}`, nil
			}
			if tc.duringToken {
				f.stub.onRefresh = restrict
			}
			w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
			if code, _ := errorParam(t, w.Body.Bytes()); w.Code != http.StatusForbidden || code != "images_only" {
				t.Fatalf("access changed during generation: %d %s", w.Code, w.Body)
			}
			f.stub.mu.Lock()
			refreshed := len(f.stub.refreshes) > 0
			f.stub.mu.Unlock()
			entries, err := f.store.VideoJobEntries(ctx, nil, 10)
			if err != nil || len(entries) != 1 || entries[0].Status != domain.VideoJobRefused ||
				len(f.stub.createCalls()) != 1 || refreshed != tc.duringToken {
				t.Fatalf("unexpected retry or unfinished job: %+v %v, refreshed=%v", entries, err, refreshed)
			}
		})
	}
}

func TestVideoImagesOnlyStopsUserPollAfterRefresh(t *testing.T) {
	f := newVideoFixture(t, "one")
	id := f.createJob(t)
	f.stub.reject401["one-0"] = true
	f.stub.onRefresh = func() {
		key, err := f.store.GetAPIKey(t.Context(), "wire-key")
		if err != nil {
			t.Error(err)
			return
		}
		key.ImagesOnly = true
		if err = f.store.SaveAPIKey(t.Context(), key, time.Now()); err != nil {
			t.Error(err)
		}
	}
	f.stub.get = func(string, string) (int, string) {
		t.Error("attempted to poll job after restriction")
		return 200, `{"status":"pending"}`
	}
	w := f.request(http.MethodGet, "/video/v1/generations/"+id, "")
	if code, _ := errorParam(t, w.Body.Bytes()); w.Code != http.StatusForbidden || code != "images_only" {
		t.Fatalf("status after restriction: %d %s", w.Code, w.Body)
	}
}

func TestVideoImagesOnlyKeepsPendingJobSettlement(t *testing.T) {
	f := newVideoFixture(t, "one")
	id := f.createJob(t)
	restrictWireKey(t, f.store)
	f.service.ConfigureClock(func() time.Time { return time.Now().Add(time.Minute) })
	if err := f.service.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	job, err := f.store.GetVideoJob(t.Context(), id)
	if err != nil || job.Status != domain.VideoJobDone || job.CostMicrodollars == nil || *job.CostMicrodollars != 180000 {
		t.Fatalf("a pending job lost its settlement: %s %v", job.Status, err)
	}
}

func TestVideoPoolStaysOutOfTheAccountPool(t *testing.T) {
	f := newVideoFixture(t, "one", "two")
	ctx := context.Background()
	id := f.createJob(t)
	if w := f.request(http.MethodGet, "/video/v1/generations/"+id, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	accounts, err := f.store.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].ID != "wire-account" {
		t.Fatalf("video accounts reached the account pool: %+v %v", accounts, err)
	}
	eligible, err := f.store.EligibleAccounts(ctx, "wire-key")
	if err != nil || len(eligible) != 1 || eligible[0].ID != "wire-account" {
		t.Fatalf("video accounts reached selection: %+v %v", eligible, err)
	}
	totals, err := f.store.UsageTotals(ctx, "wire-key", "")
	if err != nil || totals.RequestCount != 0 || totals.Usage.CostMicrodollars != 0 {
		t.Fatalf("a video job reached usage reports: %+v %v", totals, err)
	}
	pending, err := f.store.ListReservationsNeedingReconciliation(ctx, "", 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("a video job reached the ledger: %+v %v", pending, err)
	}
}

func TestVideoBalancesAcrossAccountsWithoutALocalBound(t *testing.T) {
	f := newVideoFixture(t, "one", "two")
	for range 4 {
		f.createJob(t)
	}
	counts := map[string]int{}
	for _, call := range f.stub.createCalls() {
		counts[call.account]++
	}
	if counts["one"] != 2 || counts["two"] != 2 {
		t.Fatalf("jobs did not spread: %v", counts)
	}
	// Jobs xAI holds on to never stop new ones: on prod, four hung jobs answered
	// every new request with 503 for an hour while xAI would have accepted them.
	single := newVideoFixture(t, "solo")
	for range 6 {
		single.createJob(t)
	}
	if calls := len(single.stub.createCalls()); calls != 6 {
		t.Fatalf("creates on one account: %d", calls)
	}
}

func TestVideoWithoutAnActiveAccountSaysSo(t *testing.T) {
	f := newVideoFixture(t, "solo")
	account := f.accountStatus(t, "solo")
	if err := f.store.SetVideoAccountStatus(context.Background(), account.ID, domain.VideoAccountPaused, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	if code, _ := errorParam(t, w.Body.Bytes()); w.Code != 503 || code != "video_no_accounts" || !strings.Contains(w.Body.String(), "No video account is active") || len(f.stub.createCalls()) != 0 {
		t.Fatalf("no active account: %d %s calls=%d", w.Code, w.Body.String(), len(f.stub.createCalls()))
	}
}

// On prod xAI answered 400 to every status read of some jobs. They stayed pending
// for an hour and the body, the only reason anyone could read, was thrown away.
func TestVideoStatusRefusalFinishesTheJobAndKeepsTheAnswer(t *testing.T) {
	f := newVideoFixture(t, "one")
	var logged bytes.Buffer
	f.service.ConfigureLogger(slog.New(slog.NewJSONHandler(&logged, nil)))
	id := f.createJob(t)
	var offset atomic.Int64
	f.service.ConfigureClock(func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	const answer = `{"code":"invalid_argument","error":"Blocked by the provider policy"}`
	f.stub.get = func(string, string) (int, string) { return 400, answer }

	offset.Store(int64(30 * time.Second))
	young := f.request(http.MethodGet, "/video/v1/generations/"+id, "")
	if young.Code != 200 || !strings.Contains(young.Body.String(), `"status":"pending"`) {
		t.Fatalf("a young job: %d %s", young.Code, young.Body.String())
	}
	entries, _, err := f.service.Jobs(context.Background(), nil, 10)
	if err != nil || entries[0].Answer.HTTPStatus != 400 || entries[0].Answer.Body != answer {
		t.Fatalf("a kept answer: %+v %v", entries, err)
	}

	offset.Store(int64(3 * time.Minute))
	w := f.request(http.MethodGet, "/video/v1/generations/"+id, "")
	var job struct {
		Status, Error string
		ErrorMessage  string `json:"error_message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil || w.Code != 200 {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	if job.Status != "failed" || job.Error != "video_failed" || job.ErrorMessage != "Blocked by the provider policy" {
		t.Fatalf("a refused job: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "invalid_argument") {
		t.Fatalf("the REST surface returned xAI's body: %s", w.Body.String())
	}
	entries, _, err = f.service.Jobs(context.Background(), nil, 10)
	if err != nil || entries[0].Answer.HTTPStatus != 400 || entries[0].Answer.Body != answer || entries[0].Answer.At.IsZero() {
		t.Fatalf("the final answer: %+v %v", entries, err)
	}
	for _, want := range []string{`"level":"INFO"`, `"upstream_http_status":400`, `"msg":"video job finished"`, `"status":"failed"`} {
		if !strings.Contains(logged.String(), want) {
			t.Fatalf("log lacks %s: %s", want, logged.String())
		}
	}
	if strings.Contains(logged.String(), "Blocked by") || strings.Contains(logged.String(), "invalid_argument") {
		t.Fatalf("the log holds xAI's body: %s", logged.String())
	}

	// A silent refusal still names itself, and a read with no answer keeps its error.
	silent := f.createJob(t)
	f.stub.get = func(string, string) (int, string) { return 400, `not json` }
	offset.Store(int64(6 * time.Minute))
	if w := f.request(http.MethodGet, "/video/v1/generations/"+silent, ""); !strings.Contains(w.Body.String(), "xAI refused to read this job") {
		t.Fatalf("a silent refusal: %s", w.Body.String())
	}
}

func TestVideoModerationFinishesAtOnceAndCountsItsCost(t *testing.T) {
	f := newVideoFixture(t, "one")
	id := f.createJob(t)
	reads := 0
	f.stub.get = func(string, string) (int, string) {
		reads++
		return 400, `{"code":"imagine:content-moderated","error":"Generated video rejected by content moderation.","usage":{"cost_in_usd_ticks":2900000000}}`
	}
	var job struct {
		Status, Error string
		ErrorMessage  string `json:"error_message"`
		Video         *struct{ URL string }
		CostUSD       *float64 `json:"cost_usd"`
	}
	// The job is seconds old: this code does not wait the two minutes of other 400s.
	for range 2 {
		w := f.request(http.MethodGet, "/video/v1/generations/"+id, "")
		if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil || w.Code != 200 {
			t.Fatalf("status: %d %s", w.Code, w.Body.String())
		}
		if job.Status != "failed" || job.Error != "video_moderated" || job.ErrorMessage != "Generated video rejected by content moderation." ||
			job.Video != nil || job.CostUSD == nil || *job.CostUSD != 0.29 {
			t.Fatalf("a moderated job: %s", w.Body.String())
		}
	}
	if reads != 1 {
		t.Fatalf("a finished job read xAI %d times", reads)
	}
	summary, err := f.service.Summary(context.Background())
	if err != nil || summary.Today.CostMicrodollars != 290000 || summary.Today.Done != 0 {
		t.Fatalf("totals: %+v %v", summary.Today, err)
	}
	entries, _, err := f.service.Jobs(context.Background(), nil, 10)
	if err != nil || entries[0].ErrorCode != "video_moderated" || entries[0].CostMicrodollars == nil || *entries[0].CostMicrodollars != 290000 {
		t.Fatalf("dashboard entry: %+v %v", entries, err)
	}

	// Any other outcome with a reported cost counts it too, and without one stays unknown.
	for body, want := range map[string]int64{
		`{"status":"failed","error":"No capacity","usage":{"cost_in_usd_ticks":100000}}`:                      10,
		`{"status":"done","video":{"url":"","respect_moderation":false},"usage":{"cost_in_usd_ticks":20000}}`: 2,
		`{"status":"expired"}`: -1,
	} {
		other := f.createJob(t)
		f.stub.get = func(string, string) (int, string) { return 200, body }
		w := f.request(http.MethodGet, "/video/v1/generations/"+other, "")
		var finished struct {
			CostUSD *float64 `json:"cost_usd"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &finished); err != nil {
			t.Fatal(err)
		}
		if want < 0 && finished.CostUSD != nil || want >= 0 && (finished.CostUSD == nil || *finished.CostUSD != float64(want)/1e6) {
			t.Fatalf("%s: %s", body, w.Body.String())
		}
	}
}

func TestVideoAnswersAreBoundedAndHideURLsOnTheDashboard(t *testing.T) {
	f := newVideoFixture(t, "one")
	id := f.createJob(t)
	f.stub.get = func(string, string) (int, string) {
		return 200, `{"status":"done","video":{"url":"https://vidgen.example.invalid/\"x.mp4","duration":2},"pad":"` + strings.Repeat("я", 9000) + `"}`
	}
	if w := f.request(http.MethodGet, "/video/v1/generations/"+id, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"done"`) {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	entries, _, err := f.service.Jobs(context.Background(), nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	body := entries[0].Answer.Body
	if strings.Contains(body, "vidgen") || !strings.Contains(body, `"url":"(hidden)"`) || len(body) > 8200 || !utf8.ValidString(body) {
		t.Fatalf("a dashboard answer of %d bytes: %.120s", len(body), body)
	}
	stored, err := f.store.GetVideoJob(context.Background(), id)
	if err != nil || !strings.Contains(stored.Answer.Body, "vidgen") || stored.Answer.HTTPStatus != 200 {
		t.Fatalf("the stored answer: %v %.120s", err, stored.Answer.Body)
	}
}

func TestVideoRefusalBeforeExecutionMovesToAnotherAccount(t *testing.T) {
	t.Run("429 cools the account down", func(t *testing.T) {
		f := newVideoFixture(t, "one", "two")
		var limited atomic.Value
		f.stub.create = func(account string, index int) (int, string, http.Header) {
			if index == 0 {
				limited.Store(account)
			}
			if account == limited.Load() {
				return 429, `{"code":"resource-exhausted","error":"limit"}`, http.Header{"Retry-After": {"120"}}
			}
			return 200, fmt.Sprintf(`{"request_id":"upstream-%d"}`, index), nil
		}
		f.createJob(t)
		calls := f.stub.createCalls()
		if len(calls) != 2 || calls[0].account == calls[1].account || calls[1].body != videoPinnedBody {
			t.Fatalf("failover: %+v", calls)
		}
		first := limited.Load().(string)
		account := f.accountStatus(t, first)
		if account.CooldownUntil == nil || time.Until(*account.CooldownUntil) > 2*time.Minute || account.LastRefusalCode != "http_429" || account.Status != domain.VideoAccountActive {
			t.Fatalf("cooldown: %+v", account)
		}
		f.createJob(t)
		if calls = f.stub.createCalls(); len(calls) != 3 || calls[2].account == first {
			t.Fatalf("a cooling account was selected: %+v", calls)
		}
		var listed struct {
			Jobs []struct {
				Status string `json:"status"`
			} `json:"jobs"`
		}
		w := f.request(http.MethodGet, "/video/v1/generations", "")
		if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || len(listed.Jobs) != 2 {
			t.Fatalf("a refused attempt reached the client: %s", w.Body.String())
		}
	})
	t.Run("403 needs the operator", func(t *testing.T) {
		f := newVideoFixture(t, "one", "two")
		var denied atomic.Value
		f.stub.create = func(account string, index int) (int, string, http.Header) {
			if index == 0 {
				denied.Store(account)
				return 403, `{"error":"The caller does not have permission"}`, nil
			}
			return 200, `{"request_id":"upstream-ok"}`, nil
		}
		f.createJob(t)
		if account := f.accountStatus(t, denied.Load().(string)); account.Status != domain.VideoAccountAccessDenied {
			t.Fatalf("status: %+v", account)
		}
	})
	t.Run("every account refuses", func(t *testing.T) {
		f := newVideoFixture(t, "one", "two")
		f.stub.create = func(string, int) (int, string, http.Header) {
			return 429, `{"error":"limit"}`, http.Header{"Retry-After": {"90"}}
		}
		w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
		if code, _ := errorParam(t, w.Body.Bytes()); w.Code != 429 || code != "video_pool_exhausted" || w.Header().Get("Retry-After") == "" || len(f.stub.createCalls()) != 2 {
			t.Fatalf("exhausted: %d %s calls=%d", w.Code, w.Body.String(), len(f.stub.createCalls()))
		}
	})
}

func TestVideoDoneWithoutUsableResultFinishesTheJob(t *testing.T) {
	cases := []struct{ name, body, code, message string }{
		{"moderated without url", `{"status":"done","video":{"url":"","respect_moderation":false}}`, "video_moderated", "xAI blocked this video by moderation"},
		{"moderated with url", `{"status":"done","video":{"url":"https://vidgen.example.invalid/x.mp4","respect_moderation":false}}`, "video_moderated", "xAI blocked this video by moderation"},
		{"no url", `{"status":"done","video":{"url":""}}`, "video_failed", "xAI finished this job without a video"},
		{"failed with an object", `{"status":"failed","error":{"code":"invalid_argument","message":"Blocked: the last frame"}}`, "video_failed", "Blocked: the last frame"},
		{"failed with a string", `{"status":"failed","error":"No capacity"}`, "video_failed", "No capacity"},
		{"failed in silence", `{"status":"failed"}`, "video_failed", "xAI could not generate this video"},
		{"expired", `{"status":"expired"}`, "video_expired", "xAI expired this job before it gave a video"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newVideoFixture(t, "one")
			id := f.createJob(t)
			f.stub.get = func(string, string) (int, string) { return 200, c.body }
			w := f.request(http.MethodGet, "/video/v1/generations/"+id, "")
			var job struct {
				Status, Error string
				ErrorMessage  string `json:"error_message"`
				Video         *struct{ URL string }
				CostUSD       *float64 `json:"cost_usd"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil || w.Code != 200 {
				t.Fatalf("status: %d %s", w.Code, w.Body.String())
			}
			if job.Error != c.code || job.ErrorMessage != c.message || job.Video != nil || job.CostUSD != nil {
				t.Fatalf("job: %s", w.Body.String())
			}
			// The reason survives the read of a finished job and reaches the dashboard.
			if again := f.request(http.MethodGet, "/video/v1/generations/"+id, ""); !strings.Contains(again.Body.String(), c.message) {
				t.Fatalf("reread: %s", again.Body.String())
			}
			entries, _, err := f.service.Jobs(context.Background(), nil, 10)
			if err != nil || len(entries) != 1 || entries[0].ErrorMessage != c.message {
				t.Fatalf("dashboard entry: %+v %v", entries, err)
			}
		})
	}
}

func TestVideoUnfinishedJobLeavesOneTracePerDuePoll(t *testing.T) {
	f := newVideoFixture(t, "one")
	var logged bytes.Buffer
	f.service.ConfigureLogger(slog.New(slog.NewJSONHandler(&logged, nil)))
	id := f.createJob(t)
	var offset atomic.Int64
	f.service.ConfigureClock(func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	f.stub.get = func(string, string) (int, string) { return 202, `{"status":"pending"}` }
	offset.Store(int64(30 * time.Second))
	f.request(http.MethodGet, "/video/v1/generations/"+id, "")
	if !strings.Contains(logged.String(), `"level":"INFO"`) || !strings.Contains(logged.String(), `"upstream_http_status":202`) {
		t.Fatalf("a young job's poll: %s", logged.String())
	}
	logged.Reset()
	offset.Store(int64(3 * time.Minute))
	for range 3 {
		if w := f.request(http.MethodGet, "/video/v1/generations/"+id, ""); w.Code != 200 {
			t.Fatalf("status: %d %s", w.Code, w.Body.String())
		}
	}
	if count := strings.Count(logged.String(), "still unfinished"); count != 1 {
		t.Fatalf("traces within one minute: %d\n%s", count, logged.String())
	}
	for _, want := range []string{`"job":"` + id + `"`, `"upstream_http_status":202`, `"upstream_status":"pending"`} {
		if !strings.Contains(logged.String(), want) {
			t.Fatalf("trace lacks %s: %s", want, logged.String())
		}
	}
	if strings.Contains(logged.String(), "upstream-") {
		t.Fatalf("trace names the upstream request: %s", logged.String())
	}
	logged.Reset()
	f.stub.get = func(string, string) (int, string) { return 503, `{"error":"secret provider text"}` }
	offset.Store(int64(5 * time.Minute))
	f.request(http.MethodGet, "/video/v1/generations/"+id, "")
	if !strings.Contains(logged.String(), `"upstream_http_status":503`) || strings.Contains(logged.String(), "secret provider text") {
		t.Fatalf("failed read trace: %s", logged.String())
	}
}

func TestVideoRateLimitWithoutRetryAfterPausesBriefly(t *testing.T) {
	f := newVideoFixture(t, "one")
	f.stub.create = func(_ string, index int) (int, string, http.Header) {
		if index == 0 {
			return 429, `{"error":"too many"}`, nil
		}
		return 200, `{"request_id":"upstream-later"}`, nil
	}
	w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	if code, _ := errorParam(t, w.Body.Bytes()); w.Code != 429 || code != "video_pool_exhausted" {
		t.Fatalf("a rate limit: %d %s", w.Code, w.Body.String())
	}
	if retry, _ := strconv.Atoi(w.Header().Get("Retry-After")); retry < 1 || retry > 60 {
		t.Fatalf("Retry-After: %q", w.Header().Get("Retry-After"))
	}
	account := f.accountStatus(t, "one")
	if account.CooldownUntil == nil || time.Until(*account.CooldownUntil) > time.Minute {
		t.Fatalf("a rate limit took the account out for long: %+v", account.CooldownUntil)
	}
	var offset atomic.Int64
	f.service.ConfigureClock(func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	offset.Store(int64(61 * time.Second))
	f.createJob(t)
}

func TestVideoAttemptThatMayHaveExecutedIsNotReplayed(t *testing.T) {
	f := newVideoFixture(t, "one", "two")
	f.stub.create = func(string, int) (int, string, http.Header) { return 500, `{"error":"boom"}`, nil }
	w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	if code, _ := errorParam(t, w.Body.Bytes()); w.Code != 502 || code != "video_upstream_error" || len(f.stub.createCalls()) != 1 {
		t.Fatalf("server error: %d %s calls=%d", w.Code, w.Body.String(), len(f.stub.createCalls()))
	}
	entries, err := f.store.VideoJobEntries(context.Background(), nil, 10)
	if err != nil || len(entries) != 1 || entries[0].Status != domain.VideoJobUnknown {
		t.Fatalf("entries: %+v %v", entries, err)
	}

	rejected := newVideoFixture(t, "one", "two")
	rejected.stub.create = func(string, int) (int, string, http.Header) {
		return 400, `{"code":"invalid-argument","error":"The prompt was rejected by moderation."}`, nil
	}
	reject := rejected.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	if reject.Code != 400 || !strings.Contains(reject.Body.String(), "moderation") || len(rejected.stub.createCalls()) != 1 {
		t.Fatalf("client error: %d %s calls=%d", reject.Code, reject.Body.String(), len(rejected.stub.createCalls()))
	}
}

func TestVideoJobsBelongToTheirKeyAndAccount(t *testing.T) {
	f := newVideoFixture(t, "one", "two")
	ctx := context.Background()
	id := f.createJob(t)
	owner := f.stub.createCalls()[0].account
	if w := f.request(http.MethodGet, "/video/v1/generations/vid_missing", ""); w.Code != 404 {
		t.Fatalf("missing job: %d", w.Code)
	}
	other, err := f.store.GetAPIKey(ctx, "wire-key")
	if err != nil {
		t.Fatal(err)
	}
	other.ID, other.Name, other.KeyPrefix = "second-key", "second", "second"
	other.KeyHash = fmt.Sprintf("%x", sha256.Sum256([]byte("second-key")))
	if err := f.store.SaveAPIKey(ctx, other, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Status(ctx, "second-key", id); err == nil {
		t.Fatal("another key read this job")
	}
	if gets := f.stub.getCalls(); len(gets) != 0 {
		t.Fatalf("another key's read reached xAI: %v", gets)
	}
	if w := f.request(http.MethodGet, "/video/v1/generations/"+id, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if gets := f.stub.getCalls(); len(gets) != 1 || gets[0] != owner {
		t.Fatalf("the job was read on another account: %v (owner %s)", gets, owner)
	}
	for range 3 {
		f.createJob(t)
	}
	first := f.request(http.MethodGet, "/video/v1/generations?limit=3", "")
	var page struct {
		Jobs []struct {
			ID string `json:"id"`
		} `json:"jobs"`
		Next *string `json:"next_cursor"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil || len(page.Jobs) != 3 || page.Next == nil {
		t.Fatalf("first page: %s", first.Body.String())
	}
	second := f.request(http.MethodGet, "/video/v1/generations?limit=3&cursor="+*page.Next, "")
	var rest struct {
		Jobs []struct {
			ID string `json:"id"`
		} `json:"jobs"`
		Next *string `json:"next_cursor"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &rest); err != nil || len(rest.Jobs) != 1 || rest.Next != nil || rest.Jobs[0].ID == page.Jobs[2].ID {
		t.Fatalf("second page: %s", second.Body.String())
	}
	if bad := f.request(http.MethodGet, "/video/v1/generations?cursor=%21", ""); bad.Code != 400 {
		t.Fatalf("bad cursor: %d", bad.Code)
	}
}

func TestVideoJobCostCountsOnceAcrossPollsAndSweep(t *testing.T) {
	f := newVideoFixture(t, "one")
	ctx := context.Background()
	id := f.createJob(t)
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, _ = f.service.Status(ctx, "wire-key", id)
		}()
	}
	group.Wait()
	summary, err := f.service.Summary(ctx)
	if err != nil || summary.Today.CostMicrodollars != 180000 || summary.Today.Done != 1 {
		t.Fatalf("cost was not counted once: %+v %v", summary.Today, err)
	}
}

func TestVideoSweepFinishesJobsNobodyPolls(t *testing.T) {
	f := newVideoFixture(t, "one", "two")
	ctx := context.Background()
	for range 2 {
		f.createJob(t)
	}
	var offset atomic.Int64
	f.service.ConfigureClock(func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	offset.Store(int64(11 * time.Second))
	f.stub.get = func(_, id string) (int, string) {
		if strings.HasSuffix(id, "-1") {
			return 500, `{"error":"temporary"}`
		}
		return 200, `{"status":"failed"}`
	}
	if err := f.service.Sweep(ctx); err != nil {
		t.Fatalf("a temporary read failure failed the sweep: %v", err)
	}
	entries, err := f.store.VideoJobEntries(ctx, nil, 10)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries: %+v %v", entries, err)
	}
	statuses := map[domain.VideoJobStatus]int{}
	for _, entry := range entries {
		statuses[entry.Status]++
	}
	if statuses[domain.VideoJobPending] != 1 || statuses[domain.VideoJobFailed] != 1 {
		t.Fatalf("partial failure lost a result: %v", statuses)
	}
	for _, entry := range entries {
		if entry.CostMicrodollars != nil {
			t.Fatalf("a job without a result has a cost: %+v", entry)
		}
	}
	offset.Store(int64(2 * time.Hour))
	if err := f.service.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	entries, _ = f.store.VideoJobEntries(ctx, nil, 10)
	statuses = map[domain.VideoJobStatus]int{}
	for _, entry := range entries {
		statuses[entry.Status]++
	}
	if statuses[domain.VideoJobUnknown] != 1 {
		t.Fatalf("a stale pending job stayed: %v", statuses)
	}
}

func TestVideoTokensRefreshOnceAndRotate(t *testing.T) {
	f := newVideoFixture(t, "one")
	ctx := context.Background()
	if count := f.stub.refreshes["one"]; count != 0 {
		t.Fatalf("a fresh sign-in needs no refresh, got %d", count)
	}
	f.stub.mu.Lock()
	f.stub.reject401["one-0"] = true
	f.stub.mu.Unlock()
	var group sync.WaitGroup
	for range 3 {
		group.Add(1)
		go func() {
			defer group.Done()
			f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
		}()
	}
	group.Wait()
	f.stub.mu.Lock()
	refreshes := f.stub.refreshes["one"]
	f.stub.mu.Unlock()
	if refreshes != 1 {
		t.Fatalf("concurrent 401s refreshed %d times", refreshes)
	}
	if calls := f.stub.createCalls(); len(calls) != 3 {
		t.Fatalf("repeat after refresh: %+v", calls)
	}

	f.stub.mu.Lock()
	f.stub.refused["one"] = true
	f.stub.reject401["one-1"] = true
	f.stub.mu.Unlock()
	w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	if w.Code != 429 && w.Code != 503 {
		t.Fatalf("a dead session: %d %s", w.Code, w.Body.String())
	}
	if account := f.accountStatus(t, "one"); account.Status != domain.VideoAccountReauthRequired {
		t.Fatalf("status: %+v", account)
	}
	if err := f.service.UpdateAccount(ctx, f.accountStatus(t, "one").ID, nil, videoStatusPtr(domain.VideoAccountActive)); err == nil {
		t.Fatal("resume brought back an account without a session")
	}
	f.stub.mu.Lock()
	f.stub.refused["one"] = false
	f.stub.reject401 = map[string]bool{}
	f.stub.mu.Unlock()
	signInVideoAccount(t, f, "one")
	accounts, err := f.service.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].Status != domain.VideoAccountActive {
		t.Fatalf("a new sign-in of the same user: %+v %v", accounts, err)
	}
}

func TestVideoLoginWaitsRefusesAndExpires(t *testing.T) {
	f := newVideoFixture(t)
	ctx := context.Background()
	var offset atomic.Int64
	f.service.ConfigureClock(func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	f.stub.nextLogin = "slow"
	f.stub.deviceAnswer["slow"] = "authorization_pending"
	login, err := f.service.StartLogin(ctx)
	if err != nil || login.UserCode != "CODE-slow" || login.IntervalSeconds != 5 || !strings.Contains(login.VerificationURL, "user_code=CODE-slow") {
		t.Fatalf("start: %+v %v", login, err)
	}
	if status, err := f.service.LoginStatus(ctx, login.FlowID); err != nil || status.Status != "pending" {
		t.Fatalf("waiting: %+v %v", status, err)
	}
	if status, err := f.service.LoginStatus(ctx, "vlogin_missing"); err == nil {
		t.Fatalf("an unknown sign-in: %+v", status)
	}
	f.stub.mu.Lock()
	f.stub.deviceAnswer["slow"] = ""
	f.stub.mu.Unlock()
	if status, err := f.service.LoginStatus(ctx, login.FlowID); err != nil || status.Status != "pending" {
		t.Fatalf("a poll before the interval went upstream: %+v %v", status, err)
	}
	offset.Store(int64(6 * time.Second))
	status, err := f.service.LoginStatus(ctx, login.FlowID)
	if err != nil || status.Status != "success" || status.Email != "slow@example.invalid" {
		t.Fatalf("approved: %+v %v", status, err)
	}
	accounts, err := f.service.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].Email != "slow@example.invalid" {
		t.Fatalf("accounts: %+v %v", accounts, err)
	}

	f.stub.nextLogin = "denied"
	f.stub.deviceAnswer["denied"] = "access_denied"
	refused, err := f.service.StartLogin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := f.service.LoginStatus(ctx, refused.FlowID); err != nil || status.Status != "error" {
		t.Fatalf("refused: %+v %v", status, err)
	}

	f.stub.nextLogin = "late"
	f.stub.deviceAnswer["late"] = "authorization_pending"
	late, err := f.service.StartLogin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	offset.Store(int64(2 * time.Hour))
	if status, err := f.service.LoginStatus(ctx, late.FlowID); err != nil || status.Status != "error" {
		t.Fatalf("expired: %+v %v", status, err)
	}

	f.stub.nextLogin = "closed"
	closed, err := f.service.StartLogin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.service.CancelLogin(closed.FlowID)
	if _, err := f.service.LoginStatus(ctx, closed.FlowID); err == nil {
		t.Fatal("a cancelled sign-in stayed alive")
	}
	if accounts, _ := f.service.ListAccounts(ctx); len(accounts) != 1 {
		t.Fatalf("a refused, expired or cancelled sign-in added an account: %+v", accounts)
	}
	for range maxVideoLoginsForTest {
		if _, err := f.service.StartLogin(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.service.StartLogin(ctx); err == nil {
		t.Fatal("sign-ins are not bounded")
	}
}

const maxVideoLoginsForTest = 8

func videoStatusPtr(status domain.VideoAccountStatus) *domain.VideoAccountStatus { return &status }

func TestVideoAdminRoutes(t *testing.T) {
	f := newVideoFixture(t)
	vault, err := credentials.Open(filepath.Join(t.TempDir(), "admin-key"), true)
	if err != nil {
		t.Fatal(err)
	}
	api := httpapi.New(f.store, vault, httpapi.Config{BootstrapToken: "synthetic-bootstrap-token-0123456789abcdef"}, nil)
	api.ConfigureVideo(f.service)
	handler := api.Handler(f.mux, nil)
	var cookie *http.Cookie
	call := func(method, path, contentType string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost:2455"+path, bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:5678"
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := call(http.MethodGet, "/api/video/accounts", "", nil); w.Code != 401 {
		t.Fatalf("unauthenticated admin: %d", w.Code)
	}
	setup := call(http.MethodPost, "/api/dashboard-auth/password/setup", "application/json", []byte(`{"password":"synthetic-test-password","bootstrapToken":"synthetic-bootstrap-token-0123456789abcdef"}`))
	if setup.Code != 200 {
		t.Fatalf("setup: %d", setup.Code)
	}
	cookie = setup.Result().Cookies()[0]
	f.stub.nextLogin = "one"
	started := call(http.MethodPost, "/api/video/accounts/login", "", nil)
	if started.Code != 200 || strings.Contains(started.Body.String(), "device-one") {
		t.Fatalf("login start exposes the device code: %d %s", started.Code, started.Body.String())
	}
	var login struct {
		FlowID string `json:"flowId"`
		Code   string `json:"userCode"`
		URL    string `json:"verificationUrl"`
	}
	if err := json.Unmarshal(started.Body.Bytes(), &login); err != nil || login.Code != "CODE-one" || login.URL == "" {
		t.Fatal(started.Body.String())
	}
	finished := call(http.MethodGet, "/api/video/accounts/login/"+login.FlowID, "", nil)
	if finished.Code != 200 || !strings.Contains(finished.Body.String(), `"success"`) || strings.Contains(finished.Body.String(), "access-") {
		t.Fatalf("login status: %d %s", finished.Code, finished.Body.String())
	}
	if w := call(http.MethodDelete, "/api/video/accounts/login/"+login.FlowID, "", nil); w.Code != 204 {
		t.Fatalf("login cancel: %d", w.Code)
	}
	var account struct {
		ID string `json:"id"`
	}
	accountsNow, err := f.service.ListAccounts(context.Background())
	if err != nil || len(accountsNow) != 1 {
		t.Fatalf("accounts: %+v %v", accountsNow, err)
	}
	account.ID = accountsNow[0].ID
	listed := call(http.MethodGet, "/api/video/accounts", "", nil)
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), "one@example.invalid") || strings.Contains(listed.Body.String(), "access-") {
		t.Fatalf("list: %s", listed.Body.String())
	}
	if w := call(http.MethodPatch, "/api/video/accounts/"+account.ID, "application/json", []byte(`{"label":"Main","status":"paused"}`)); w.Code != 204 {
		t.Fatalf("patch: %d %s", w.Code, w.Body.String())
	}
	// A paused account leaves selection, and the key is on the list from the fixture.
	r := httptest.NewRequest(http.MethodPost, "/video/v1/generations", strings.NewReader(videoPinnedBody))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer synthetic-key")
	mounted := httptest.NewRecorder()
	handler.ServeHTTP(mounted, r)
	if mounted.Code != 503 {
		t.Fatalf("mounted route with a paused pool: %d %s", mounted.Code, mounted.Body.String())
	}
	if w := call(http.MethodPatch, "/api/video/accounts/"+account.ID, "application/json", []byte(`{"status":"active"}`)); w.Code != 204 {
		t.Fatalf("resume: %d", w.Code)
	}
	keys := call(http.MethodGet, "/api/video/keys", "", nil)
	if keys.Code != 200 || !strings.Contains(keys.Body.String(), `"wire-key"`) || strings.Contains(keys.Body.String(), domain.LocalProxyKeyID) {
		t.Fatalf("keys: %s", keys.Body.String())
	}
	if w := call(http.MethodDelete, "/api/video/keys/wire-key", "", nil); w.Code != 204 {
		t.Fatalf("deny: %d", w.Code)
	}
	if w := call(http.MethodPut, "/api/video/keys/wire-key", "", nil); w.Code != 204 {
		t.Fatalf("allow: %d", w.Code)
	}
	if w := call(http.MethodPut, "/api/video/keys/unknown", "", nil); w.Code != 404 {
		t.Fatalf("unknown key: %d", w.Code)
	}
	id := f.createJob(t)
	if w := f.request(http.MethodGet, "/video/v1/generations/"+id, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	jobs := call(http.MethodGet, "/api/video/jobs?limit=10", "", nil)
	if jobs.Code != 200 || !strings.Contains(jobs.Body.String(), id) || strings.Contains(jobs.Body.String(), "vidgen") ||
		!strings.Contains(jobs.Body.String(), `"upstreamHttpStatus":200`) || !strings.Contains(jobs.Body.String(), "(hidden)") {
		t.Fatalf("jobs: %s", jobs.Body.String())
	}
	summary := call(http.MethodGet, "/api/video/summary", "", nil)
	var totals struct {
		Today struct {
			Done    int64   `json:"done"`
			CostUSD float64 `json:"costUsd"`
		} `json:"today"`
	}
	if err := json.Unmarshal(summary.Body.Bytes(), &totals); err != nil || totals.Today.Done != 1 || strconv.FormatFloat(totals.Today.CostUSD, 'f', 2, 64) != "0.18" {
		t.Fatalf("summary: %s", summary.Body.String())
	}
	second := f.createJob(t)
	if w := call(http.MethodDelete, "/api/video/accounts/"+account.ID, "", nil); w.Code != 204 {
		t.Fatalf("delete: %d", w.Code)
	}
	f.stub.mu.Lock()
	revoked := len(f.stub.revoked)
	f.stub.mu.Unlock()
	if revoked != 1 {
		t.Fatalf("delete did not revoke: %d", revoked)
	}
	job, err := f.store.GetVideoJob(context.Background(), second)
	if err != nil || job.Status != domain.VideoJobUnknown {
		t.Fatalf("a pending job of a deleted account: %+v %v", job, err)
	}
}

func videoBillingAt(percent string, end time.Time) videoBilling {
	return videoBilling{status: 200, body: fmt.Sprintf(`{"config":{"creditUsagePercent":%s,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","end":%q}}}`, percent, end.Format(time.RFC3339Nano))}
}

func (x *xaiStub) setBilling(account string, answer videoBilling) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.billing[account] = answer
}

func TestVideoPoolUsageIsReadAndKept(t *testing.T) {
	f := newVideoFixture(t, "one")
	ctx := context.Background()
	f.stub.mu.Lock()
	scope := f.stub.scopes["one"]
	f.stub.mu.Unlock()
	if !strings.Contains(scope, "grok-cli:access") || !strings.Contains(scope, "api:access") || strings.Contains(scope, "conversations") {
		t.Fatalf("sign-in scope: %q", scope)
	}
	account := f.accountStatus(t, "one")
	if account.UsagePercent == nil || *account.UsagePercent != 1 || account.UsagePeriodEnd == nil || account.UsageCheckedAt == nil || account.UsageError != "" {
		t.Fatalf("a sign-in did not read the pool: %+v", account)
	}
	end := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Millisecond)
	f.stub.setBilling("one", videoBillingAt("37.5", end))
	if err := f.service.RefreshUsage(ctx); err != nil {
		t.Fatal(err)
	}
	account = f.accountStatus(t, "one")
	if *account.UsagePercent != 37.5 || !account.UsagePeriodEnd.Equal(end) {
		t.Fatalf("reading: %+v", account)
	}
	f.stub.setBilling("one", videoBilling{status: 500, body: `{"error":"boom"}`})
	if err := f.service.RefreshUsage(ctx); err != nil {
		t.Fatalf("a failed read failed the task: %v", err)
	}
	account = f.accountStatus(t, "one")
	if *account.UsagePercent != 37.5 || account.UsageError != "unavailable" {
		t.Fatalf("a failed read lost the last value: %+v", account)
	}
	f.stub.setBilling("one", videoBilling{status: 200, body: `{"config":{"currentPeriod":{"end":"2099-01-01T00:00:00+00:00"}}}`})
	if err := f.service.RefreshUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if account = f.accountStatus(t, "one"); *account.UsagePercent != 0 || account.UsageError != "" {
		t.Fatalf("an absent percentage means nothing was used: %+v", account)
	}
	f.stub.setBilling("one", videoBilling{status: 200, body: `{"config":{}}`})
	if err := f.service.RefreshUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if account = f.accountStatus(t, "one"); account.UsageError != "unavailable" {
		t.Fatalf("an answer without a period was accepted: %+v", account)
	}
}

func TestVideoAccountWithoutPermissionKeepsWorking(t *testing.T) {
	f := newVideoFixture(t, "old")
	f.stub.setBilling("old", videoBilling{status: 403, body: `{"error":"User does not have Grok Code CLI permission"}`})
	if err := f.service.RefreshUsage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if account := f.accountStatus(t, "old"); account.UsageError != application.VideoUsageScopeMissing || account.Status != domain.VideoAccountActive {
		t.Fatalf("a missing permission: %+v", account)
	}
	f.createJob(t)
	f.stub.setBilling("old", videoBillingAt("5", time.Now().Add(time.Hour)))
	signInVideoAccount(t, f, "old")
	if account := f.accountStatus(t, "old"); account.UsageError != "" || account.UsagePercent == nil || *account.UsagePercent != 5 {
		t.Fatalf("a new sign-in did not restore the reading: %+v", account)
	}
}

func TestVideoSelectionFollowsThePool(t *testing.T) {
	f := newVideoFixture(t, "busy", "fresh")
	ctx := context.Background()
	week := time.Now().Add(7 * 24 * time.Hour)
	f.stub.setBilling("busy", videoBillingAt("60", week))
	f.stub.setBilling("fresh", videoBillingAt("5", week))
	if err := f.service.RefreshUsage(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.createJob(t)
	}
	for _, call := range f.stub.createCalls() {
		if call.account != "fresh" {
			t.Fatalf("the fuller account was preferred: %+v", f.stub.createCalls())
		}
	}
	// In one band the jobs spread by load, whatever the exact percentage is.
	f.stub.setBilling("busy", videoBillingAt("7", week))
	if err := f.service.RefreshUsage(ctx); err != nil {
		t.Fatal(err)
	}
	f.createJob(t)
	if calls := f.stub.createCalls(); calls[len(calls)-1].account != "busy" {
		t.Fatalf("the less loaded account of a band was not chosen: %+v", calls)
	}
}

func TestVideoExhaustedPoolIsSkippedUntilItResets(t *testing.T) {
	f := newVideoFixture(t, "full", "spare")
	ctx := context.Background()
	end := time.Now().Add(48 * time.Hour)
	f.stub.setBilling("full", videoBillingAt("100", end))
	if err := f.service.RefreshUsage(ctx); err != nil {
		t.Fatal(err)
	}
	f.createJob(t)
	if calls := f.stub.createCalls(); len(calls) != 1 || calls[0].account != "spare" {
		t.Fatalf("an exhausted account was tried: %+v", calls)
	}
	f.stub.setBilling("spare", videoBillingAt("120", end))
	if err := f.service.RefreshUsage(ctx); err != nil {
		t.Fatal(err)
	}
	w := f.request(http.MethodPost, "/video/v1/generations", videoPinnedBody)
	code, _ := errorParam(t, w.Body.Bytes())
	retry, _ := strconv.Atoi(w.Header().Get("Retry-After"))
	if w.Code != 429 || code != "video_pool_exhausted" || retry < 47*3600 || retry > 48*3600+1 || len(f.stub.createCalls()) != 1 {
		t.Fatalf("all exhausted: %d %s retry=%d calls=%d", w.Code, w.Body.String(), retry, len(f.stub.createCalls()))
	}
	var offset atomic.Int64
	f.service.ConfigureClock(func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	offset.Store(int64(49 * time.Hour))
	f.createJob(t)
	if calls := f.stub.createCalls(); len(calls) != 2 {
		t.Fatalf("an elapsed period stayed exhausted: %+v", calls)
	}
}
