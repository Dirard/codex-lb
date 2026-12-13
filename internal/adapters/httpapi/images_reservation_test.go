package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

func TestImagesOnlyScopeChangesAfterResponseAdmission(t *testing.T) {
	server, store, proxy := wireFixtureWithProxy(t, func(_ context.Context, _ application.ResponseTarget, _ json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		t.Error("provider reached after key restriction")
		return wireComplete("unexpected", emit)
	})
	group := domain.AccountGroup{ID: "art", Name: "Art", AccountIDs: []string{"wire-account"}}
	if err := store.SaveGroup(t.Context(), group, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.MoveAPIKeyToGroup(t.Context(), "wire-key", &group.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Pricing runs after admission and account selection, before the write.
	// Restrict the group at exactly that point without timing a queue wait.
	resolve := proxy.ResolvePrice
	proxy.ResolvePrice = func(ctx context.Context, account domain.Account, model string) (pricing.Price, error) {
		restricted := group
		restricted.ImagesOnly = true
		if err := store.SaveGroup(ctx, restricted, time.Now()); err != nil {
			return pricing.Price{}, err
		}
		return resolve(ctx, account, model)
	}
	status, body := liteHTTPPost(t, server.URL+"/v1/responses", `{"model":"gpt-6-sol","input":"hello"}`)
	if status != http.StatusForbidden || !strings.Contains(body, `"code":"images_only"`) {
		t.Fatalf("late restriction returned %d", status)
	}
	if totals, err := store.UsageTotals(t.Context(), "wire-key", ""); err != nil || totals.RequestCount != 0 {
		t.Fatalf("unexpected usage: %+v, %v", totals, err)
	}
}
