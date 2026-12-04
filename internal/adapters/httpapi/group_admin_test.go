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
