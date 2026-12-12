package application_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"codex-lb/internal/adapters/chatgpt"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

type providerRecoveryTokenSource struct{}

func (providerRecoveryTokenSource) AccessToken(context.Context, domain.Account, domain.AccountCredential) (string, error) {
	return "usage-token", nil
}

func (providerRecoveryTokenSource) ForceRefresh(_ context.Context, _ domain.Account, rejected string) (string, error) {
	return rejected, nil
}

func TestProviderPermissionRefreshRecoversSQLiteStatusAndSelection(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	primary := map[string]any{"used_percent": 0, "reset_at": reset.Unix(), "limit_window_seconds": 18000}
	weekly := map[string]any{"used_percent": 0, "reset_at": reset.Unix(), "limit_window_seconds": 604800}
	monthly := []domain.AccountQuota{{Window: "monthly", WindowMinutes: new(43200), UsedPercent: 100}}
	for _, test := range []struct {
		name, oldPlan, paidPlan string
		status                  domain.AccountStatus
		before                  []domain.AccountQuota
		partial                 bool
		rateLimit               map[string]any
		wantMinutes             map[string]int
	}{
		{
			name: "same deadlines", oldPlan: "plus", paidPlan: "plus", status: domain.AccountRateLimited,
			before:      []domain.AccountQuota{{Window: "primary"}, {Window: "secondary"}},
			rateLimit:   map[string]any{"allowed": true, "limit_reached": false, "primary_window": primary, "secondary_window": weekly},
			wantMinutes: map[string]int{"primary": 300, "secondary": 10080},
		},
		{
			name: "Pro with stale daily and unused weekly", oldPlan: "pro", paidPlan: "pro", status: domain.AccountQuotaExceeded,
			before:      []domain.AccountQuota{{Window: "primary", WindowMinutes: new(1439)}, {Window: "secondary", WindowMinutes: new(10080)}},
			rateLimit:   map[string]any{"allowed": true, "limit_reached": false, "primary_window": weekly},
			wantMinutes: map[string]int{"secondary": 10080},
		},
		{
			name: "weekly reset supersedes stale daily", oldPlan: "pro", paidPlan: "pro", status: domain.AccountQuotaExceeded,
			before: []domain.AccountQuota{{Window: "primary", WindowMinutes: new(1439)}, {
				Window: "secondary", WindowMinutes: new(10080), UsedPercent: 100, ResetAt: new(now.Add(-time.Minute)),
			}},
			rateLimit:   map[string]any{"primary_window": weekly},
			wantMinutes: map[string]int{"secondary": 10080},
		},
		{
			name: "Free to dual paid windows", oldPlan: "free", paidPlan: "plus", status: domain.AccountQuotaExceeded,
			before: monthly, rateLimit: map[string]any{"primary_window": primary, "secondary_window": weekly},
			wantMinutes: map[string]int{"primary": 300, "secondary": 10080},
		},
		{
			name: "Free to weekly only", oldPlan: "free", paidPlan: "pro", status: domain.AccountQuotaExceeded,
			before: monthly, rateLimit: map[string]any{"primary_window": weekly},
			wantMinutes: map[string]int{"secondary": 10080},
		},
		{
			name: "Free to weekly only after partial paid poll", oldPlan: "free", paidPlan: "pro", status: domain.AccountQuotaExceeded,
			before: monthly, partial: true, rateLimit: map[string]any{"primary_window": weekly},
			wantMinutes: map[string]int{"secondary": 10080},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			proxy, store, upstream := proxyFixture(t)
			ctx := context.Background()

			account, err := store.GetAccount(ctx, "account-a")
			if err != nil {
				t.Fatal(err)
			}
			account.ChatGPTAccountID, account.PlanType, account.Status = "chatgpt-account-a", test.oldPlan, test.status
			if err := store.SaveAccount(ctx, account); err != nil {
				t.Fatal(err)
			}
			other, err := store.GetAccount(ctx, "account-b")
			if err != nil {
				t.Fatal(err)
			}
			other.Status = domain.AccountPaused
			if err := store.SaveAccount(ctx, other); err != nil {
				t.Fatal(err)
			}
			for _, quota := range test.before {
				quota.AccountID, quota.ObservedAt = account.ID, now.Add(-2*time.Minute)
				if quota.ResetAt == nil {
					quota.ResetAt = &reset
				}
				if err := store.SaveAccountQuota(ctx, quota); err != nil {
					t.Fatal(err)
				}
			}
			before, err := store.ListAccountQuota(ctx, account.ID)
			if err != nil {
				t.Fatal(err)
			}
			if status := application.EffectiveAccountQuotaStatus(account, before, nil, nil, now); status != test.status {
				t.Fatalf("before status = %s", status)
			}

			partial := test.partial
			usageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if partial {
					partial = false
					_ = json.NewEncoder(w).Encode(map[string]any{"plan_type": test.paidPlan, "rate_limit": map[string]any{"primary_window": primary}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"plan_type": test.paidPlan, "rate_limit": test.rateLimit,
				})
			}))
			defer usageServer.Close()
			usage := application.NewAccountUsageService(store, providerRecoveryTokenSource{},
				chatgpt.NewUsageClient(chatgpt.UsageConfig{BaseURL: usageServer.URL, HTTPClient: usageServer.Client()}),
				store, func() time.Time { return now })
			usage.ConfigureQuotaRecovery(store)
			if test.partial {
				if err := usage.RefreshAccountUsage(ctx, account.ID); err != nil {
					t.Fatal(err)
				}
				saved, err := store.GetAccount(ctx, account.ID)
				if err != nil || saved.Status != test.status || saved.PlanType != test.paidPlan {
					t.Fatalf("partial poll: status=%s plan=%s error=%v", saved.Status, saved.PlanType, err)
				}
			}
			if err := usage.RefreshAccountUsage(ctx, account.ID); err != nil {
				t.Fatal(err)
			}

			saved, err := store.GetAccount(ctx, account.ID)
			if err != nil || saved.Status != domain.AccountActive || saved.PlanType != test.paidPlan {
				t.Fatalf("saved status = %s plan = %s error = %v", saved.Status, saved.PlanType, err)
			}
			quotas, err := store.ListAccountQuota(ctx, account.ID)
			if err != nil || len(quotas) != len(test.wantMinutes) {
				t.Fatalf("current windows = %+v want = %v error = %v", quotas, test.wantMinutes, err)
			}
			for _, quota := range quotas {
				minutes, ok := test.wantMinutes[quota.Window]
				if !ok || quota.WindowMinutes == nil || *quota.WindowMinutes != minutes ||
					quota.UsedPercent != 0 || quota.ObservedAt.UnixMilli() != now.UnixMilli() {
					t.Fatalf("unexpected current window = %+v want = %v", quota, test.wantMinutes)
				}
			}
			if status := application.EffectiveAccountQuotaStatus(saved, quotas, nil, nil, now); status != domain.AccountActive {
				t.Fatalf("effective status = %s quotas = %+v", status, quotas)
			}
			if _, err := proxy.Respond(ctx, application.ResponseOptions{KeyID: "key-test"},
				json.RawMessage(`{"model":"gpt-6-sol","input":"provider recovery"}`), nil); err != nil {
				t.Fatal(err)
			}
			if len(upstream.accounts) != 1 || upstream.accounts[0] != account.ID {
				t.Fatalf("recovered account was not selected: %+v", upstream.accounts)
			}
		})
	}
}

func TestProviderPermissionMissingSiblingStaysBlockedOnLaterPoll(t *testing.T) {
	_, store, _ := proxyFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	account, err := store.GetAccount(ctx, "account-a")
	if err != nil {
		t.Fatal(err)
	}
	account.ChatGPTAccountID, account.Status = "chatgpt-account-a", domain.AccountRateLimited
	if err := store.SaveAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	for window, minutes := range map[string]int{"primary": 300, "secondary": 10080} {
		if err := store.SaveAccountQuota(ctx, domain.AccountQuota{
			AccountID: account.ID, Window: window, WindowMinutes: &minutes, UsedPercent: 100,
			ResetAt: &reset, ObservedAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}

	var calls int
	usageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rateLimit := map[string]any{"allowed": true, "limit_reached": false}
		calls++
		if calls != 3 {
			rateLimit["primary_window"] = map[string]any{"used_percent": 0, "reset_at": reset.Unix(), "limit_window_seconds": 18000}
		}
		if calls >= 3 {
			rateLimit["secondary_window"] = map[string]any{"used_percent": 0, "reset_at": reset.Unix(), "limit_window_seconds": 604800}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"plan_type": "plus", "rate_limit": rateLimit})
	}))
	defer usageServer.Close()
	current := now
	usage := application.NewAccountUsageService(store, providerRecoveryTokenSource{},
		chatgpt.NewUsageClient(chatgpt.UsageConfig{BaseURL: usageServer.URL, HTTPClient: usageServer.Client()}),
		store, func() time.Time { return current })
	usage.ConfigureQuotaRecovery(store)
	for poll := 1; poll <= 4; poll++ {
		if err := usage.RefreshAccountUsage(ctx, account.ID); err != nil {
			t.Fatal(err)
		}
		current = current.Add(time.Second)
		saved, err := store.GetAccount(ctx, account.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := domain.AccountRateLimited
		if poll == 4 {
			want = domain.AccountActive
		}
		if saved.Status != want {
			t.Fatalf("poll %d status = %s want = %s", poll, saved.Status, want)
		}
		quotas, err := store.ListAccountQuota(ctx, account.ID)
		if err != nil || len(quotas) != 2 {
			t.Fatalf("poll %d governing windows = %+v error = %v", poll, quotas, err)
		}
		if poll == 3 && (quotas[0].Window != "primary" || quotas[0].WindowMinutes == nil || *quotas[0].WindowMinutes != 300) {
			t.Fatalf("secondary alone erased the five-hour primary: %+v", quotas)
		}
	}
}
