package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/domain"
)

// Commit a competing change after authentication, as the body is read.
type adminUpload struct {
	*strings.Reader
	restrict func()
}

func (b *adminUpload) Read(p []byte) (int, error) {
	if b.restrict != nil {
		b.restrict()
		b.restrict = nil
	}
	return b.Reader.Read(p)
}

func TestImagesOnlyLateKeyPatchPreservesAccess(t *testing.T) {
	f := newGroupAdminFixture(t)
	if got := f.call("PUT", "/api/account-groups/grp-b", `{"name":"Artwork","imagesOnly":true}`, f.admin); got.Code != http.StatusOK {
		t.Fatalf("restrict destination: %d", got.Code)
	}
	for _, tc := range []struct {
		id, change, group string
		own               bool
	}{
		{"c", `{"imagesOnly":true}`, "grp-a", true},
		{"a", `{"groupId":"grp-b"}`, "grp-b", false},
		{"b", `{"groupId":"grp-b"}`, "grp-b", false},
	} {
		path := "/api/api-keys/" + tc.id
		body := &adminUpload{strings.NewReader(`{"name":"late rename"}`), func() {
			if got := f.call("PATCH", path, tc.change, f.admin); got.Code != http.StatusOK {
				t.Fatalf("restrict %s during upload: %d", tc.id, got.Code)
			}
		}}
		r := httptest.NewRequest("PATCH", "http://localhost"+path, body)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(f.admin)
		if got := serve(f.handler, r); got.Code != http.StatusConflict || body.restrict != nil {
			t.Fatalf("late PATCH of %s: %d", tc.id, got.Code)
		}
		key, err := f.store.GetAPIKey(t.Context(), tc.id)
		if err != nil || key.ImagesOnly != tc.own || !key.OnlyImages() || key.GroupID == nil || *key.GroupID != tc.group {
			t.Fatalf("late PATCH reverted access for %s: %v", tc.id, err)
		}
	}
}

// A group restriction commits just before the queued rename reaches SQLite.
type interceptedGroupUpdate struct {
	Repository
	before func()
}

func (s interceptedGroupUpdate) UpdateGroup(ctx context.Context, group domain.AccountGroup, flag *bool, now time.Time) error {
	s.before()
	return s.Repository.UpdateGroup(ctx, group, flag, now)
}

func TestImagesOnlyQueuedGroupRenamePreservesAccess(t *testing.T) {
	f := newGroupAdminFixture(t)
	f.server.store = interceptedGroupUpdate{f.store, func() {
		group, err := f.store.GetGroup(t.Context(), "grp-a")
		if err != nil {
			t.Fatal(err)
		}
		group.ImagesOnly = true
		if err := f.store.SaveGroup(t.Context(), group, time.Now()); err != nil {
			t.Fatal(err)
		}
	}}
	got := f.call("PUT", "/api/account-groups/grp-a", `{"name":"late rename"}`, f.admin)
	var group domain.AccountGroup
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &group) != nil || !group.ImagesOnly || group.Name != "late rename" {
		t.Fatalf("queued rename lost restriction: %d", got.Code)
	}
}

func TestImagesOnlyDelegatedWriteLosesPermissionDuringUpload(t *testing.T) {
	for _, tc := range []struct{ method, suffix, restrictMethod, restrictPath, restriction string }{
		{"POST", "", "PATCH", "/api/api-keys/a", `{"imagesOnly":true}`},
		{"POST", "", "PUT", "/api/account-groups/grp-a", `{"name":"Team A","imagesOnly":true}`},
		{"PATCH", "/c", "PATCH", "/api/api-keys/a", `{"imagesOnly":true}`},
	} {
		t.Run(tc.method+" after "+tc.restrictPath, func(t *testing.T) {
			f := newGroupAdminFixture(t)
			f.markGroupAdmin(t, "a")
			cookie := ownerLogin(t, f.handler, "synthetic-a")
			body := &adminUpload{strings.NewReader(`{"name":"forbidden"}`), func() {
				if got := f.call(tc.restrictMethod, tc.restrictPath, tc.restriction, f.admin); got.Code != http.StatusOK {
					t.Fatalf("restrict administrator: %d", got.Code)
				}
			}}
			r := httptest.NewRequest(tc.method, "http://localhost/api/key-reports/group/keys"+tc.suffix, body)
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(cookie)
			got := serve(f.handler, r)
			if body.restrict != nil || got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "group_admin_required") {
				t.Fatalf("late delegated write: %d", got.Code)
			}
			keys, err := f.store.ListAPIKeys(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range keys {
				if key.Name == "forbidden" {
					t.Fatal("late delegated write persisted")
				}
			}
		})
	}
}

func TestImagesOnlyDelegatedWriteLosesPermissionAfterTargetRead(t *testing.T) {
	for _, tc := range []struct{ method, suffix string }{{"POST", "/regenerate"}, {"DELETE", ""}} {
		t.Run(tc.method, func(t *testing.T) {
			f := newGroupAdminFixture(t)
			f.markGroupAdmin(t, "a")
			store := &interceptedStore{Store: f.store}
			handler := New(store, f.server.cipher, f.server.config, nil).Handler(nil, nil)
			cookie := ownerLogin(t, handler, "synthetic-a")
			store.before = func() {
				got := f.call("PATCH", "/api/api-keys/a", `{"imagesOnly":true}`, f.admin)
				if got.Code != http.StatusOK {
					t.Fatalf("restrict administrator: %d", got.Code)
				}
			}
			got := serve(handler, httptestRequest(tc.method, "/api/key-reports/group/keys/c"+tc.suffix, cookie))
			if store.before != nil || got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "group_admin_required") {
				t.Fatalf("late delegated write: %d", got.Code)
			}
			if key, err := f.store.GetAPIKey(t.Context(), "c"); err != nil || key.KeyHash != domain.APIKeyHash("synthetic-c") {
				t.Fatalf("target deleted or rotated: %v", err)
			}
		})
	}
}
