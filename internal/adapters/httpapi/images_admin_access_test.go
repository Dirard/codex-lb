package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"codex-lb/internal/domain"
)

func TestImagesOnlyAdminSettingsAndExistingReportGrant(t *testing.T) {
	f := newGroupAdminFixture(t)
	f.markGroupAdmin(t, "a")
	cookie := ownerLogin(t, f.handler, "synthetic-a")
	if sessionState(t, f, cookie).Role != "group_admin" {
		t.Fatal("expected a group administrator")
	}
	admin := func(method, path, body string, target any) {
		t.Helper()
		got := f.call(method, path, body, f.admin)
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), target) != nil {
			t.Fatalf("%s %s: unexpected response, status %d", method, path, got.Code)
		}
	}
	var group domain.AccountGroup
	admin("PUT", "/api/account-groups/grp-a", `{"name":"Artwork","accountIds":["acct-shared"],"limits":[],"imagesOnly":true}`, &group)
	if !group.ImagesOnly {
		t.Fatal("group restriction not saved")
	}
	admin("PUT", "/api/account-groups/grp-a", `{"name":"Drawing","accountIds":["acct-shared"],"limits":[]}`, &group)
	if !group.ImagesOnly {
		t.Fatal("group rename dropped restriction")
	}
	if state := sessionState(t, f, cookie); !state.Authenticated || state.Role != "owner" || state.Group != nil {
		t.Fatal("existing report session still has delegated access")
	}
	if got := f.call("POST", "/api/key-reports/group/keys", `{"name":"outside"}`, cookie); got.Code != http.StatusForbidden {
		t.Fatalf("delegated key creation: %d", got.Code)
	}
	if got := f.call("GET", "/api/key-reports/page", "", cookie); got.Code != http.StatusOK {
		t.Fatalf("personal report: %d", got.Code)
	}
	var groups domain.GroupsSummary
	admin("GET", "/api/groups/summary", "", &groups)
	found := false
	for _, row := range groups.Groups {
		if row.ID != nil && *row.ID == "grp-a" {
			found = row.ImagesOnly
		}
	}
	if !found {
		t.Fatal("group summary did not expose the saved scope")
	}
	var page domain.KeysPage
	admin("GET", "/api/keys?limit=50", "", &page)
	for _, row := range page.Rows {
		expected := row.ID == "a" || row.ID == "c" || row.ID == "f"
		if row.EffectiveImagesOnly != expected || row.GroupAdmin {
			t.Errorf("incorrect effective access on %q", row.ID)
		}
	}
	var key domain.APIKey
	admin("PATCH", "/api/api-keys/c", `{"imagesOnly":true}`, &key)
	admin("PATCH", "/api/api-keys/c", `{"name":"Artwork","effectiveImagesOnly":false}`, &key)
	if !key.ImagesOnly || !key.EffectiveImagesOnly {
		t.Fatal("renaming a key or supplying a computed field changed its scope")
	}
	admin("PUT", "/api/account-groups/grp-a", `{"name":"Drawing","accountIds":["acct-shared"],"limits":[],"imagesOnly":false}`, &group)
	if group.ImagesOnly || sessionState(t, f, cookie).Role != "group_admin" {
		t.Fatal("clearing the group flag did not restore the original group role")
	}
	for _, id := range []string{"a", "c", "f"} {
		var detail domain.APIKey
		admin("GET", "/api/api-keys/"+id, "", &detail)
		if detail.ImagesOnly != (id == "c") || detail.EffectiveImagesOnly != (id != "a") {
			t.Errorf("editor lost own or inherited access on %s", id)
		}
	}
	if response := f.call("PATCH", "/api/key-reports/group/keys/c", `{"imagesOnly":false}`, cookie); response.Code < 400 {
		t.Fatal("a delegated editor could change the access flag")
	}
}
