package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/domain"
)

// groupAdminFixture extends the key page fixture (keys "a" in group grp-a on
// acct-shared, "b" ungrouped on acct-secret) with a plain key "c" of grp-a
// that also has a request on acct-secret, a fork "f" of "c", a key "d" of
// another group and an administrator session.
type groupAdminFixture struct {
	keyPageFixture
	admin *http.Cookie
}

func newGroupAdminFixture(t *testing.T) groupAdminFixture {
	t.Helper()
	f := groupAdminFixture{keyPageFixture: newKeyPageFixture(t)}
	ctx := context.Background()
	now := time.Now().UTC()
	token, err := f.server.auth.SetupPassword(ctx, "test", "", "synthetic-test-password", false, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	f.admin = &http.Cookie{Name: sessionCookie, Value: token}
	if err := f.store.SaveGroup(ctx, domain.AccountGroup{ID: "grp-b", Name: "Team B"}, now); err != nil {
		t.Fatal(err)
	}
	grpA, grpB := "grp-a", "grp-b"
	for _, key := range []domain.APIKey{
		{ID: "c", Name: "Key c", GroupID: &grpA},
		{ID: "d", Name: "Key d", GroupID: &grpB},
		{ID: "f", Name: "Fork f", Fork: &domain.KeyFork{ParentID: "c", CreatedBy: domain.KeyActorOwner, UpdatedBy: domain.KeyActorOwner}},
	} {
		key.KeyHash, key.KeyPrefix = fmt.Sprintf("%x", sha256.Sum256([]byte("synthetic-"+key.ID))), "sk-clb-"+key.ID
		key.IsActive, key.CreatedAt, key.UsageSections = true, now, "upstream_limits,account_pool_usage"
		if err := f.store.SaveAPIKey(ctx, key, now); err != nil {
			t.Fatal(err)
		}
	}
	// acct-secret serves key c while it is in grp-a and leaves the group
	// afterwards, so its request reads as "Other account".
	groupLimits := []domain.LimitRule{{Type: domain.LimitCostUSD, Window: domain.WindowDaily, MaxValue: 50_000_000}}
	if err := f.store.SaveGroup(ctx, domain.AccountGroup{ID: "grp-a", Name: "Team A", AccountIDs: []string{"acct-shared", "acct-secret"}, Limits: groupLimits}, now); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.store.SaveGroup(ctx, domain.AccountGroup{ID: "grp-a", Name: "Team A", AccountIDs: []string{"acct-shared"}, Limits: groupLimits}, now); err != nil {
			t.Fatal(err)
		}
	}()
	for i, account := range []string{"acct-shared", "acct-secret"} {
		id := fmt.Sprintf("req-c-%d", i)
		usage := domain.UsageAmount{InputTokens: 10, OutputTokens: 5, CostMicrodollars: 500_000}
		at := now.Add(-time.Duration(2-i) * time.Minute)
		if _, err := f.store.ReserveUsage(ctx, domain.ReservationRequest{ID: id, APIKeyID: "c", AccountID: account, Model: "model-a", Budget: usage, Now: at}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.SettleUsage(ctx, id, domain.UsageSettlement{Status: "finalized", Event: domain.UsageEvent{RequestID: id,
			APIKeyID: "c", AccountID: account, Model: "model-a", RequestKind: "normal", Status: "error", ErrorCode: "upstream_error",
			RequestedAt: at, ClientIP: "203.0.113.9", ConversationID: "conv-secret-c",
			UserAgent: "secret-agent/1.0 (full string)", UserAgentGroup: "codex", Transport: "http", Usage: usage}}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// call sends a JSON request with an optional body and cookie.
func (f groupAdminFixture) call(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1234"
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return serve(f.handler, r)
}

func (f groupAdminFixture) markGroupAdmin(t *testing.T, id string) {
	t.Helper()
	if got := f.call("PATCH", "/api/api-keys/"+id, `{"groupAdmin":true}`, f.admin); got.Code != 200 {
		t.Fatalf("mark %s: %d %s", id, got.Code, got.Body.String())
	}
}

func sessionState(t *testing.T, f groupAdminFixture, cookie *http.Cookie) keyReportSessionState {
	t.Helper()
	var state keyReportSessionState
	got := f.call("GET", "/api/key-reports/session", "", cookie)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &state) != nil {
		t.Fatalf("session %d %s", got.Code, got.Body.String())
	}
	return state
}

// The administrator marks only grouped plain keys; the session reports the
// role from the current key, and a group change clears the role and own
// limits (R1, R2, R3).
func TestGroupAdminFlagAndSessionRole(t *testing.T) {
	f := newGroupAdminFixture(t)
	for _, id := range []string{"b", "f"} {
		got := f.call("PATCH", "/api/api-keys/"+id, `{"groupAdmin":true}`, f.admin)
		if got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_group_admin") {
			t.Fatalf("mark %s: %d %s", id, got.Code, got.Body.String())
		}
	}
	cookie := ownerLogin(t, f.handler, "synthetic-a")
	if state := sessionState(t, f, cookie); state.Role != "owner" || state.Group != nil {
		t.Fatalf("owner state %+v", state)
	}
	f.markGroupAdmin(t, "a")
	if state := sessionState(t, f, cookie); state.Role != "group_admin" || state.Group == nil || state.Group.ID != "grp-a" || state.Group.Name != "Team A" {
		t.Fatalf("group admin state %+v", state)
	}
	list := f.call("GET", "/api/keys?limit=50", "", f.admin)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"id":"a"`) || !strings.Contains(list.Body.String(), `"groupAdmin":true`) {
		t.Fatalf("keys list %d %s", list.Code, list.Body.String())
	}
	if got := f.call("PATCH", "/api/api-keys/c", `{"limitOverrides":[{"limitType":"cost_usd","limitWindow":"daily","maxValue":10000000}]}`, f.admin); got.Code != 200 {
		t.Fatalf("own limits %d %s", got.Code, got.Body.String())
	}
	if got := f.call("PATCH", "/api/api-keys/c", `{"limitOverrides":[{"limitType":"cost_usd","limitWindow":"daily","maxValue":90000000}]}`, f.admin); got.Code != 400 || !strings.Contains(got.Body.String(), "limit_above_group") {
		t.Fatalf("own limit above the group %d %s", got.Code, got.Body.String())
	}
	for _, id := range []string{"a", "c"} {
		if got := f.call("PATCH", "/api/api-keys/"+id, `{"groupId":"grp-b"}`, f.admin); got.Code != 200 {
			t.Fatalf("move %s: %d %s", id, got.Code, got.Body.String())
		}
		key, err := f.store.GetStoredAPIKey(context.Background(), id)
		if err != nil || key.GroupAdmin || len(key.LimitOverrides) != 0 {
			t.Fatalf("moved %s kept its role or own limits: %+v %v", id, key, err)
		}
	}
	if state := sessionState(t, f, cookie); state.Role != "owner" {
		t.Fatalf("state after the move %+v", state)
	}
	if got := f.call("GET", "/api/key-reports/group", "", cookie); got.Code != 403 || !strings.Contains(got.Body.String(), "group_admin_required") {
		t.Fatalf("former group admin %d %s", got.Code, got.Body.String())
	}
}

// A group administrator reads its group's summary, accounts and any key page
// of the group with labelled accounts but none of the administrator's
// identifiers; other groups' keys are not found (R4-R8).
func TestGroupAdminReadsItsGroupRedacted(t *testing.T) {
	f := newGroupAdminFixture(t)
	owner := ownerLogin(t, f.handler, "synthetic-b")
	for _, path := range []string{"/api/key-reports/group", "/api/key-reports/group/accounts", "/api/key-reports/group/keys/a/page"} {
		if got := f.call("GET", path, "", owner); got.Code != 403 || !strings.Contains(got.Body.String(), "group_admin_required") {
			t.Fatalf("owner %s: %d %s", path, got.Code, got.Body.String())
		}
		if got := f.call("GET", path, "", nil); got.Code != 401 {
			t.Fatalf("anonymous %s: %d", path, got.Code)
		}
	}
	f.markGroupAdmin(t, "a")
	cookie := ownerLogin(t, f.handler, "synthetic-a")
	got := f.call("GET", "/api/key-reports/group?timezone=UTC", "", cookie)
	if got.Code != 200 || got.Header().Get("Cache-Control") != "no-store" || !strings.Contains(got.Header().Get("Vary"), "Cookie") {
		t.Fatalf("summary %d %s", got.Code, got.Body.String())
	}
	var summary domain.GroupAdminSummary
	if err := json.Unmarshal(got.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	rows := map[string]domain.GroupAdminKey{}
	for _, row := range summary.Keys {
		rows[row.ID] = row
	}
	if summary.Group.ID != "grp-a" || summary.Group.Name != "Team A" || len(summary.Group.Limits) != 1 || summary.Group.AccountCount != 1 ||
		len(rows) != 3 || !rows["a"].IsCurrent || !rows["a"].GroupAdmin || rows["a"].Editable || !rows["c"].Editable ||
		rows["f"].Editable || rows["f"].ParentID == nil || rows["c"].Measures == nil || rows["c"].Measures.Errors != 2 ||
		summary.Summary.Requests != 5 || summary.Pool == nil {
		t.Fatalf("summary %s", got.Body.String())
	}
	accounts := f.call("GET", "/api/key-reports/group/accounts", "", cookie)
	body := accounts.Body.String()
	if accounts.Code != 200 || !strings.Contains(body, `"label":"sh…@example.invalid"`) || strings.Contains(body, "acct-") ||
		strings.Contains(body, "shared@") || strings.Contains(body, "secret@") || strings.Contains(body, `"kind":"chatgpt"`) == false {
		t.Fatalf("accounts %d %s", accounts.Code, body)
	}
	page := f.call("GET", "/api/key-reports/group/keys/c/page?timezone=UTC", "", cookie)
	requests := f.call("GET", "/api/key-reports/group/keys/c/requests?limit=5", "", cookie)
	for name, result := range map[string]*httptest.ResponseRecorder{"page": page, "requests": requests} {
		body := result.Body.String()
		if result.Code != 200 || !strings.Contains(body, `"accountLabel":"sh…@example.invalid"`) || !strings.Contains(body, `"accountLabel":"Other account"`) {
			t.Fatalf("%s %d %s", name, result.Code, body)
		}
		for _, forbidden := range []string{`"accountId":"`, `"clientIp"`, `"conversationId"`, `"useragent":`, `"errorMessage"`, `"shell"`,
			`"assignedAccounts"`, `"planType"`, `"modelSourceId"`, "acct-", "shared@", "secret@", "203.0.113.9", "conv-secret", "secret-agent", "secret provider"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s exposes %s: %s", name, forbidden, body)
			}
		}
	}
	var decoded domain.KeyPageResponse
	if err := json.Unmarshal(page.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Scope != domain.KeyPageGroupAdmin || decoded.Lifetime == nil || decoded.ByAccount == nil || len(*decoded.ByAccount) != 2 ||
		decoded.Pool == nil || decoded.Group == nil || len(decoded.Group.Keys) != 3 {
		t.Fatalf("group admin page %s", page.Body.String())
	}
	for _, id := range []string{"b", "d", "missing", domain.LocalProxyKeyID} {
		for _, path := range []string{"/api/key-reports/group/keys/" + id + "/page", "/api/key-reports/group/keys/" + id + "/requests"} {
			if got := f.call("GET", path, "", cookie); got.Code != 404 || !strings.Contains(got.Body.String(), "key_not_found") {
				t.Fatalf("%s: %d %s", path, got.Code, got.Body.String())
			}
		}
	}
	if got := f.call("GET", "/api/key-reports/group?group_id=grp-b", "", cookie); got.Code != 400 {
		t.Fatalf("client-selected group %d", got.Code)
	}
}

// The report and the accounts list tell a group administrator which models its
// accounts get a weaker one for. An account outside the group proves the full
// value but is neither counted nor named (R18).
func TestGroupAdminSeesSubstitutedModelsOfItsAccounts(t *testing.T) {
	f := newGroupAdminFixture(t)
	f.markGroupAdmin(t, "a")
	cookie := ownerLogin(t, f.handler, "synthetic-a")
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	observe := func(account, model string, topP float64, after time.Duration) {
		t.Helper()
		if err := f.store.RecordModelObservation(t.Context(), domain.ModelObservation{AccountID: account, Model: model, TopP: topP, SentAt: start.Add(after)}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step, wantGroup, wantAccount string) {
		t.Helper()
		var summary struct {
			Group struct {
				SubstitutedModels json.RawMessage `json:"substitutedModels"`
			} `json:"group"`
		}
		var list struct {
			Accounts []struct {
				Label             string          `json:"label"`
				SubstitutedModels json.RawMessage `json:"substitutedModels"`
			} `json:"accounts"`
		}
		report := f.call("GET", "/api/key-reports/group?timezone=UTC", "", cookie)
		accounts := f.call("GET", "/api/key-reports/group/accounts", "", cookie)
		if report.Code != 200 || accounts.Code != 200 || json.Unmarshal(report.Body.Bytes(), &summary) != nil || json.Unmarshal(accounts.Body.Bytes(), &list) != nil || len(list.Accounts) != 1 {
			t.Fatalf("%s: %d %s, %d %s", step, report.Code, report.Body.String(), accounts.Code, accounts.Body.String())
		}
		if got := string(summary.Group.SubstitutedModels); got != wantGroup {
			t.Errorf("%s: report %s, want %s", step, got, wantGroup)
		}
		if got := string(list.Accounts[0].SubstitutedModels); got != wantAccount || list.Accounts[0].Label != "sh…@example.invalid" {
			t.Errorf("%s: account %s %s, want %s", step, list.Accounts[0].Label, got, wantAccount)
		}
		if strings.Contains(accounts.Body.String(), "acct-") || strings.Contains(report.Body.String(), "acct-") {
			t.Errorf("%s: an account id is exposed", step)
		}
	}
	observe("acct-shared", "gpt-6.3-astra", 0.98, 0)
	check("no full value anywhere", `[]`, `[]`)
	observe("acct-secret", "gpt-6.3-astra", 1, 0)
	observe("acct-shared", "gpt-6.3-astra", 0.98, 30*time.Minute)
	if got := f.call("PUT", "/api/settings", `{"avoidSubstitutedModels":false}`, f.admin); got.Code != 200 {
		t.Fatalf("settings %d %s", got.Code, got.Body.String())
	}
	check("substituted", `[{"model":"gpt-6.3-astra","substituted":1,"genuine":0,"unknown":0}]`,
		fmt.Sprintf(`[{"model":"gpt-6.3-astra","since":%q,"checkedAt":%q}]`, start.Format(time.RFC3339), start.Add(30*time.Minute).Format(time.RFC3339)))
	observe("acct-shared", "gpt-6.3-astra", 1, 40*time.Minute)
	check("genuine again", `[]`, `[]`)
}

// A group administrator creates, changes, rotates and deletes only plain
// keys of its group, within the group's limits and with whitelisted fields
// (R9-R13).
func TestGroupAdminManagesPlainKeys(t *testing.T) {
	f := newGroupAdminFixture(t)
	ctx := context.Background()
	if got := f.call("PATCH", "/api/api-keys/a", `{"groupAdmin":true,"usageSections":"upstream_limits"}`, f.admin); got.Code != 200 {
		t.Fatalf("mark a: %d %s", got.Code, got.Body.String())
	}
	cookie := ownerLogin(t, f.handler, "synthetic-a")
	created := f.call("POST", "/api/key-reports/group/keys", `{"name":"New key","allowedModels":["model-a"],
 "limitOverrides":[{"limitType":"cost_usd","limitWindow":"daily","maxValue":10000000}],"requestPool":{"requestsPerMinute":60}}`, cookie)
	var secret groupKeySecret
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &secret) != nil || !strings.HasPrefix(secret.Key, "sk-clb-") ||
		!secret.APIKey.Editable || secret.APIKey.RequestPool == nil || len(secret.APIKey.LimitOverrides) != 1 {
		t.Fatalf("create %d %s", created.Code, created.Body.String())
	}
	stored, err := f.store.GetStoredAPIKey(ctx, secret.APIKey.ID)
	if err != nil || stored.GroupID == nil || *stored.GroupID != "grp-a" || stored.UsageSections != "upstream_limits" ||
		stored.GroupAdmin || len(stored.Limits) != 1 || stored.Limits[0].MaxValue != 10_000_000 {
		t.Fatalf("created key %+v %v", stored, err)
	}
	if state := sessionState(t, f, ownerLogin(t, f.handler, secret.Key)); state.Role != "owner" {
		t.Fatalf("new key session %+v", state)
	}
	for _, body := range []string{`{"name":"x","groupId":"grp-b"}`, `{"name":"x","groupAdmin":true}`, `{"name":"x","isActive":false}`,
		`{"name":"x","enforcedModel":"model-a"}`, `[]`, `{"name":"x","expiresAt":"soon"}`} {
		if got := f.call("POST", "/api/key-reports/group/keys", body, cookie); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_request") {
			t.Fatalf("create %s: %d %s", body, got.Code, got.Body.String())
		}
	}
	above := `{"name":"x","limitOverrides":[{"limitType":"cost_usd","limitWindow":"daily","maxValue":90000000}]}`
	if got := f.call("POST", "/api/key-reports/group/keys", above, cookie); got.Code != 400 || !strings.Contains(got.Body.String(), "limit_above_group") {
		t.Fatalf("create above the group %d %s", got.Code, got.Body.String())
	}
	for id, want := range map[string]int{"a": 403, "f": 403, "d": 404, "b": 404} {
		for _, write := range []struct{ method, path, body string }{
			{"PATCH", "/api/key-reports/group/keys/" + id, `{"isActive":false}`},
			{"POST", "/api/key-reports/group/keys/" + id + "/regenerate", ""},
			{"DELETE", "/api/key-reports/group/keys/" + id, ""},
		} {
			if got := f.call(write.method, write.path, write.body, cookie); got.Code != want {
				t.Fatalf("%s %s: %d %s", write.method, write.path, got.Code, got.Body.String())
			}
		}
	}
	cSession := ownerLogin(t, f.handler, "synthetic-c")
	changed := f.call("PATCH", "/api/key-reports/group/keys/c", `{"name":"Key c2","isActive":false,"allowedReasoningEfforts":["low"]}`, cookie)
	if changed.Code != 200 || !strings.Contains(changed.Body.String(), `"status":"disabled"`) {
		t.Fatalf("update %d %s", changed.Code, changed.Body.String())
	}
	if got := f.call("GET", "/api/key-reports/page", "", cSession); got.Code != 401 {
		t.Fatalf("disabled key's session still reads: %d", got.Code)
	}
	if got := f.call("PATCH", "/api/key-reports/group/keys/c", `{"isActive":true}`, cookie); got.Code != 200 {
		t.Fatalf("enable %d %s", got.Code, got.Body.String())
	}
	rotated := f.call("POST", "/api/key-reports/group/keys/c/regenerate", "", cookie)
	if err := json.Unmarshal(rotated.Body.Bytes(), &secret); rotated.Code != 200 || err != nil || !strings.HasPrefix(secret.Key, "sk-clb-") {
		t.Fatalf("regenerate %d %s", rotated.Code, rotated.Body.String())
	}
	if got := reportSessionRequest(f.handler, "POST", "/api/key-reports/session", "synthetic-c", nil); got.Code == 200 {
		t.Fatal("the old secret still signs in")
	}
	if got := f.call("DELETE", "/api/key-reports/group/keys/c", "", cookie); got.Code != 204 {
		t.Fatalf("delete %d %s", got.Code, got.Body.String())
	}
	if _, err := f.store.GetStoredAPIKey(ctx, "c"); err == nil {
		t.Fatal("deleted key still stored")
	}
}

// interceptedStore runs before once, right after the next stored-key read:
// an administrator change that lands between a group administrator's check
// and its write.
type interceptedStore struct {
	*sqlite.Store
	before func()
}

func (s *interceptedStore) GetStoredAPIKey(ctx context.Context, id string) (domain.APIKey, error) {
	key, err := s.Store.GetStoredAPIKey(ctx, id)
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
	return key, err
}

// A group administrator's write that races an administrator's move, flag or
// new secret is refused in the write transaction and never undoes it (R10).
func TestGroupAdminWritesNeverUndoAConcurrentAdministratorChange(t *testing.T) {
	type change struct{ method, path, body string }
	for _, tc := range []struct {
		name   string
		admin  change
		write  change
		status int
		code   string
	}{
		{"move then change", change{"PATCH", "/api/api-keys/c", `{"groupId":"grp-b"}`}, change{"PATCH", "/api/key-reports/group/keys/c", `{"name":"x"}`}, 404, "key_not_found"},
		{"move then delete", change{"PATCH", "/api/api-keys/c", `{"groupId":"grp-b"}`}, change{"DELETE", "/api/key-reports/group/keys/c", ""}, 404, "key_not_found"},
		{"flag then change", change{"PATCH", "/api/api-keys/c", `{"groupAdmin":true}`}, change{"PATCH", "/api/key-reports/group/keys/c", `{"name":"x"}`}, 403, "key_protected"},
		{"flag then delete", change{"PATCH", "/api/api-keys/c", `{"groupAdmin":true}`}, change{"DELETE", "/api/key-reports/group/keys/c", ""}, 403, "key_protected"},
		{"new secret then change", change{"POST", "/api/api-keys/c/regenerate", ""}, change{"PATCH", "/api/key-reports/group/keys/c", `{"name":"x"}`}, 409, "conflict"},
		{"new secret then new secret", change{"POST", "/api/api-keys/c/regenerate", ""}, change{"POST", "/api/key-reports/group/keys/c/regenerate", ""}, 409, "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGroupAdminFixture(t)
			f.markGroupAdmin(t, "a")
			store := &interceptedStore{Store: f.store}
			handler := New(store, f.server.cipher, Config{BootstrapToken: "synthetic-bootstrap-token-0123456789abcdef"}, nil).Handler(nil, nil)
			cookie := ownerLogin(t, handler, "synthetic-a")
			var adminChange string
			store.before = func() {
				got := f.call(tc.admin.method, tc.admin.path, tc.admin.body, f.admin)
				if got.Code != 200 {
					t.Errorf("administrator change %d %s", got.Code, got.Body.String())
				}
				var secret struct {
					Key string `json:"key"`
				}
				_ = json.Unmarshal(got.Body.Bytes(), &secret)
				adminChange = secret.Key
			}
			r := httptest.NewRequest(tc.write.method, "http://localhost"+tc.write.path, strings.NewReader(tc.write.body))
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(cookie)
			got := serve(handler, r)
			if got.Code != tc.status || !strings.Contains(got.Body.String(), tc.code) {
				t.Fatalf("group admin write %d %s", got.Code, got.Body.String())
			}
			key, err := f.store.GetStoredAPIKey(context.Background(), "c")
			if err != nil || key.Name != "Key c" {
				t.Fatalf("the key was deleted or renamed: %+v %v", key, err)
			}
			switch {
			case strings.Contains(tc.admin.body, "groupId"):
				if key.GroupID == nil || *key.GroupID != "grp-b" {
					t.Fatalf("the move was undone: %+v", key)
				}
			case strings.Contains(tc.admin.body, "groupAdmin"):
				if !key.GroupAdmin {
					t.Fatalf("the flag was undone: %+v", key)
				}
			default:
				if adminChange == "" || key.KeyHash != domain.APIKeyHash(adminChange) {
					t.Fatalf("the administrator's new secret was undone")
				}
				if login := reportSessionRequest(f.handler, "POST", "/api/key-reports/session", "synthetic-c", nil); login.Code == 200 {
					t.Fatal("the old secret signs in again")
				}
			}
		})
	}
}

// After the administrator lowers a group rule below a key's own rule, the
// key can still be disabled, rotated and renamed by both administrators; only
// raising the own rule is refused (R13, R14).
func TestKeySavesAfterTheGroupIsLoweredBelowAnOwnRule(t *testing.T) {
	f := newGroupAdminFixture(t)
	f.markGroupAdmin(t, "a")
	cookie := ownerLogin(t, f.handler, "synthetic-a")
	if got := f.call("PATCH", "/api/api-keys/c", `{"limitOverrides":[{"limitType":"cost_usd","limitWindow":"daily","maxValue":10000000}]}`, f.admin); got.Code != 200 {
		t.Fatalf("own limit %d %s", got.Code, got.Body.String())
	}
	lowered := `{"name":"Team A","accountIds":["acct-shared"],"limits":[{"limitType":"cost_usd","limitWindow":"daily","maxValue":5000000}]}`
	if got := f.call("PUT", "/api/account-groups/grp-a", lowered, f.admin); got.Code != 200 {
		t.Fatalf("lower the group %d %s", got.Code, got.Body.String())
	}
	for _, write := range []struct{ method, path, body string }{
		{"PATCH", "/api/key-reports/group/keys/c", `{"isActive":false}`},
		{"POST", "/api/key-reports/group/keys/c/regenerate", ""},
		{"PATCH", "/api/api-keys/c", `{"name":"Key c renamed","isActive":true}`},
		{"POST", "/api/api-keys/c/regenerate", ""},
	} {
		session := cookie
		if strings.HasPrefix(write.path, "/api/api-keys/") {
			session = f.admin
		}
		if got := f.call(write.method, write.path, write.body, session); got.Code != 200 {
			t.Fatalf("%s %s: %d %s", write.method, write.path, got.Code, got.Body.String())
		}
	}
	key, err := f.store.GetStoredAPIKey(context.Background(), "c")
	if err != nil || len(key.LimitOverrides) != 1 || key.LimitOverrides[0].MaxValue != 10_000_000 ||
		len(key.Limits) != 1 || key.Limits[0].MaxValue != 5_000_000 || key.Name != "Key c renamed" || !key.IsActive {
		t.Fatalf("key after the saves %+v %v", key, err)
	}
	raised := `{"limitOverrides":[{"limitType":"cost_usd","limitWindow":"daily","maxValue":11000000}]}`
	for _, write := range []struct {
		path   string
		cookie *http.Cookie
	}{{"/api/key-reports/group/keys/c", cookie}, {"/api/api-keys/c", f.admin}} {
		if got := f.call("PATCH", write.path, raised, write.cookie); got.Code != 400 || !strings.Contains(got.Body.String(), "limit_above_group") {
			t.Fatalf("raised own limit on %s: %d %s", write.path, got.Code, got.Body.String())
		}
	}
}

// Older code moves a key by changing its group alone (a rollback past the
// additive migration 56). The role and own limits stay with the group they
// were granted for: the key no longer administers any group and still saves
// (R2, R3).
func TestGroupRoleEndsWhenOlderCodeMovesTheKey(t *testing.T) {
	f := newGroupAdminFixture(t)
	f.markGroupAdmin(t, "a")
	if got := f.call("PATCH", "/api/api-keys/a", `{"limitOverrides":[{"limitType":"cost_usd","limitWindow":"daily","maxValue":10000000}]}`, f.admin); got.Code != 200 {
		t.Fatalf("own limit %d %s", got.Code, got.Body.String())
	}
	cookie := ownerLogin(t, f.handler, "synthetic-a")
	if state := sessionState(t, f, cookie); state.Role != "group_admin" {
		t.Fatalf("state before the move %+v", state)
	}
	// What go-v1.20 MoveAPIKeyToGroup writes, unaware of the role.
	if _, err := f.raw.Exec(`UPDATE api_keys SET group_id='grp-b',account_assignment_scope_enabled=1 WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	if state := sessionState(t, f, cookie); state.Role != "owner" || state.Group != nil {
		t.Fatalf("state after the move %+v", state)
	}
	for _, path := range []string{"/api/key-reports/group", "/api/key-reports/group/accounts", "/api/key-reports/group/keys/d/page"} {
		if got := f.call("GET", path, "", cookie); got.Code != 403 || !strings.Contains(got.Body.String(), "group_admin_required") {
			t.Fatalf("%s after the move: %d %s", path, got.Code, got.Body.String())
		}
	}
	read := f.call("GET", "/api/api-keys/a", "", f.admin)
	if read.Code != 200 || !strings.Contains(read.Body.String(), `"groupAdmin":false`) || !strings.Contains(read.Body.String(), `"limitOverrides":[]`) {
		t.Fatalf("moved key %d %s", read.Code, read.Body.String())
	}
	if _, err := f.raw.Exec(`UPDATE api_keys SET group_id=NULL WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	for _, write := range []struct{ method, path, body string }{
		{"PATCH", "/api/api-keys/a", `{"name":"Key a renamed"}`},
		{"POST", "/api/api-keys/a/regenerate", ""},
	} {
		if got := f.call(write.method, write.path, write.body, f.admin); got.Code != 200 {
			t.Fatalf("%s %s on the ungrouped key: %d %s", write.method, write.path, got.Code, got.Body.String())
		}
	}
}

// The summary takes the key page's period: the same ranges open both, and
// its days carry totals only (R5).
func TestGroupSummaryPeriodIsTheKeyPagePeriod(t *testing.T) {
	f := newGroupAdminFixture(t)
	f.markGroupAdmin(t, "a")
	cookie := ownerLogin(t, f.handler, "synthetic-a")
	end := time.Now().UTC()
	period := func(days int) string {
		return fmt.Sprintf("?start_date=%s&end_date=%s&timezone=UTC", end.AddDate(0, 0, 1-days).Format(time.DateOnly), end.Format(time.DateOnly))
	}
	for _, path := range []string{"/api/key-reports/group", "/api/key-reports/group/keys/c/page"} {
		if got := f.call("GET", path+period(730), "", cookie); got.Code != 200 {
			t.Fatalf("%s 730 days: %d %s", path, got.Code, got.Body.String())
		}
		got := f.call("GET", path+period(731), "", cookie)
		if got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_report_date_range") || !strings.Contains(got.Body.String(), "Invalid key page parameters") {
			t.Fatalf("%s 731 days: %d %s", path, got.Code, got.Body.String())
		}
	}
	got := f.call("GET", "/api/key-reports/group?timezone=UTC", "", cookie)
	var summary struct {
		Daily []map[string]json.RawMessage `json:"daily"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &summary) != nil || len(summary.Daily) != 7 {
		t.Fatalf("summary %d %s", got.Code, got.Body.String())
	}
	for _, day := range summary.Daily {
		if _, ok := day["series"]; ok || len(day) != 2 || day["date"] == nil || day["total"] == nil {
			t.Fatalf("summary day %v", day)
		}
	}
}
