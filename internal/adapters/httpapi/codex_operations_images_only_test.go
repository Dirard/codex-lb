package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/adapters/httpapi"
	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

// Change the key after request validation, just before granting capacity.
type restrictAtAdmission struct {
	t        *testing.T
	store    *sqlite.Store
	released int
}

func (a *restrictAtAdmission) Acquire(context.Context) (func(), error) {
	restrictWireKey(a.t, a.store)
	return func() { a.released++ }, nil
}

func TestImagesOnlyContentFreeOperationsRecheckAfterAdmission(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"/backend-api/files", `{"file_name":"a.png","file_size":128}`},
		{"/backend-api/codex/alpha/search", `{}`},
		{"/backend-api/codex/realtime/calls", `{"sdp":"v=offer"}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			f := newImageFixture(t, 1, func(imageCall, int) (int, string) { return 200, `{}` })
			admission := &restrictAtAdmission{t: t, store: f.store}
			f.operations.ConfigureAdmission(admission)
			w := f.postJSON(t, tc.path, tc.body)
			if code, _ := errorParam(t, w.Body.Bytes()); w.Code != http.StatusForbidden || code != "images_only" {
				t.Fatalf("queued operation: %d %s", w.Code, w.Body)
			}
			if admission.released != 1 || len(f.stub.snapshot()) != 0 || len(f.logs(t)) != 0 {
				t.Fatal("late refusal leaked capacity, dispatched or recorded usage")
			}
		})
	}
}

type restrictAtSecretSave struct {
	*sqlite.Store
	t    *testing.T
	hash string
}

func (s *restrictAtSecretSave) SaveRealtimeClientSecret(ctx context.Context, secret domain.RealtimeClientSecret) error {
	s.hash = secret.Hash
	restrictWireKey(s.t, s.Store)
	return s.Store.SaveRealtimeClientSecret(ctx, secret)
}

func TestImagesOnlyRealtimeSecretRechecksAtSave(t *testing.T) {
	_, store, proxy := wireFixtureWithProxy(t, nil)
	change := &restrictAtSecretSave{Store: store, t: t}
	ops := application.NewCodexOperations(change, store, nil, time.Hour)
	ops.ConfigureAccountSelection(proxy)
	handler := httpapi.NewCodexOperationsHandler(store, ops, nil)
	r := httptest.NewRequest(http.MethodPost, "/v1/realtime/client_secrets", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer synthetic-key")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if code, _ := errorParam(t, w.Body.Bytes()); w.Code != http.StatusForbidden || code != "images_only" || change.hash == "" {
		t.Fatalf("secret issuance: %d %q", w.Code, code)
	}
	if _, err := store.RealtimeClientSecret(t.Context(), change.hash, time.Now()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("denied secret was persisted: %v", err)
	}
}
