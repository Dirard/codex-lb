package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-lb/internal/adapters/chatgpt"
	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

func TestManualProbeQuotaRecovery(t *testing.T) {
	const paid = `{"input_tokens":20,"output_tokens":10}`
	for _, test := range []struct {
		name, usage, flags               string
		used                             int
		unpriced, newerRefusal           bool
		renewal, newerProbe, newerDenial bool
		before, want                     domain.AccountStatus
	}{
		{name: "settled", usage: paid, used: 3, want: domain.AccountActive},
		{name: "confirmed_zero", usage: `{"input_tokens":0,"output_tokens":0}`, before: domain.AccountRateLimited, want: domain.AccountActive},
		{name: "denied", usage: paid, flags: `"allowed":false,`, used: 3, want: domain.AccountQuotaExceeded},
		{name: "exhausted", usage: paid, used: 100, want: domain.AccountQuotaExceeded},
		{name: "unknown_usage", usage: "null", used: 3, want: domain.AccountQuotaExceeded},
		{name: "failed_probe_during_renewal", renewal: true, usage: "null", used: 3, want: domain.AccountQuotaExceeded},
		{name: "unpriced", usage: paid, used: 3, unpriced: true, want: domain.AccountQuotaExceeded},
		{name: "newer_refusal", usage: paid, used: 3, newerRefusal: true, want: domain.AccountQuotaExceeded},
		{name: "newer_probe_refused", usage: paid, used: 3, newerProbe: true, want: domain.AccountQuotaExceeded},
		{name: "intervening_usage_denial", usage: paid, used: 3, newerDenial: true, want: domain.AccountQuotaExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, store, cookie := newAccountsListServer(t, nil)
			ctx := context.Background()
			now := time.Now().UTC()
			account := domain.Account{ID: "probe-account", Kind: domain.AccountChatGPT, ChatGPTAccountID: "synthetic-probe",
				Email: "probe@example.invalid", PlanType: "plus", Status: domain.AccountQuotaExceeded, CreatedAt: now}
			if test.before != "" {
				account.Status = test.before
			}
			if test.renewal {
				account.PlanType = "free"
			}
			if err := store.SaveAccount(ctx, account); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveAccountCredential(ctx, encryptHTTPTestToken(t, server, account.ID)); err != nil {
				t.Fatal(err)
			}
			minutes, reset := 1439, now.Add(time.Hour)
			if err := store.SaveAccountQuota(ctx, domain.AccountQuota{AccountID: account.ID, Window: "primary",
				WindowMinutes: &minutes, UsedPercent: 100, ResetAt: &reset, ObservedAt: now.Add(-time.Minute)}); err != nil {
				t.Fatal(err)
			}
			if test.newerRefusal {
				if err := store.EnsureLocalProxyKey(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := store.ReserveUsage(ctx, domain.ReservationRequest{ID: "continuation", APIKeyID: domain.LocalProxyKeyID,
					AccountID: account.ID, Continuation: true, Model: "gpt-6-sol", Now: now}); err != nil {
					t.Fatal(err)
				}
			}

			var probes, polls atomic.Int64
			var otherProbe *application.WarmupService
			var usage *application.AccountUsageService
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/responses":
					if probes.Add(1) == 2 && test.newerProbe {
						w.WriteHeader(http.StatusTooManyRequests)
						fmt.Fprint(w, `{"error":{"code":"usage_limit_reached"}}`)
						return
					}
					if test.newerProbe {
						if _, err := otherProbe.ProbeAccount(r.Context(), account.ID, ""); err != nil {
							t.Error(err)
						}
					}
					if test.newerDenial {
						if err := usage.RefreshAccountUsage(r.Context(), account.ID); err != nil {
							t.Error(err)
						}
					}
					if test.newerRefusal {
						event := domain.UsageEvent{RequestID: "continuation", AccountID: account.ID, Model: "gpt-6-sol",
							Status: "error", ErrorCode: "quota_exceeded", RequestedAt: now}
						if _, err := store.SettleUsage(r.Context(), event.RequestID, domain.UsageSettlement{Status: "failed", Event: event}); err != nil {
							t.Error(err)
						}
						if err := store.RecordAccountOutcome(r.Context(), account.ID, event.RequestID, true, false); err != nil {
							t.Error(err)
						}
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, `data: {"type":"response.completed","response":{"id":"probe","status":"completed","output":[],"usage":%s}}`+"\n\n", test.usage)
				case "/backend-api/wham/usage":
					if polls.Add(1) == 1 && test.newerDenial {
						fmt.Fprint(w, `{"plan_type":"plus","rate_limit":{"allowed":false,"limit_reached":true}}`)
						return
					}
					if saved, err := store.GetAccount(r.Context(), account.ID); err != nil || saved.Status != account.Status {
						t.Errorf("account reopened before fresh usage: %s %v", saved.Status, err)
					}
					if test.want == domain.AccountActive {
						totals, err := store.UsageTotals(r.Context(), "", account.ID)
						if err != nil || totals.RequestCount != 1 || (totals.Usage.CostMicrodollars > 0) != (test.usage == paid) {
							t.Errorf("probe not settled before usage refresh: %+v %v", totals, err)
						}
					}
					fmt.Fprintf(w, `{"plan_type":"plus","rate_limit":{%s"primary_window":{"used_percent":%d,"limit_window_seconds":604800,"reset_at":%d}}}`,
						test.flags, test.used, reset.Unix())
				default:
					t.Errorf("unexpected upstream operation: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer upstream.Close()
			tokens := cipherTokenSource{cipher: server.cipher}
			client := chatgpt.NewUsageClient(chatgpt.UsageConfig{BaseURL: upstream.URL, HTTPClient: upstream.Client()})
			clock := func() time.Time { return now }
			usage = application.NewAccountUsageService(store, tokens, client, store, clock)
			usage.ConfigureQuotaRecovery(store)
			adapter := provider.New(store, tokens, server.cipher, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL})
			defer adapter.Close()
			otherProbe = application.NewWarmupService(store, adapter, store, nativeAdmission{}, nil, clock)
			server.ConfigureWarmups(application.NewWarmupService(store, adapter, store, nativeAdmission{}, usage, clock))
			body := `{}`
			if test.unpriced {
				body = `{"model":"synthetic-unpriced"}`
			}
			request := httptest.NewRequest(http.MethodPost, "http://localhost/api/accounts/probe-account/probe", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.AddCookie(cookie)
			response := serve(server.Handler(nil, nil), request)
			wantProbes, wantPolls := int64(1), int64(1)
			if test.newerProbe {
				wantProbes++
			}
			if test.newerDenial {
				wantPolls++
			}
			if probes.Load() != wantProbes || polls.Load() != wantPolls {
				t.Fatalf("probe calls=%d usage polls=%d: %d %s", probes.Load(), polls.Load(), response.Code, response.Body.String())
			}
			saved, err := store.GetAccount(ctx, account.ID)
			if err != nil || saved.Status != test.want {
				t.Fatalf("saved status = %s want %s: %v", saved.Status, test.want, err)
			}
			if test.renewal {
				if err := usage.RefreshAccountUsage(ctx, account.ID); err != nil {
					t.Fatal(err)
				}
				saved, err := store.GetAccount(ctx, account.ID)
				if err != nil || saved.Status != domain.AccountActive || saved.PlanType != "plus" {
					t.Fatalf("poll after failed probe: status=%s plan=%s err=%v", saved.Status, saved.PlanType, err)
				}
			}
			if test.usage == "null" || test.unpriced {
				pending, err := store.ListReservationsNeedingReconciliation(ctx, "", 10)
				if response.Code != http.StatusBadGateway || err != nil || len(pending) != 1 {
					t.Fatalf("unknown usage: status=%d pending=%d err=%v", response.Code, len(pending), err)
				}
				return
			}
			var result struct {
				AccountStatusBefore, AccountStatusAfter            domain.AccountStatus
				PrimaryUsedPercentAfter, SecondaryUsedPercentAfter *float64
			}
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil ||
				result.AccountStatusBefore != account.Status || result.AccountStatusAfter != test.want {
				t.Fatalf("probe status: %d %s", response.Code, response.Body.String())
			}
			if test.want == domain.AccountActive && (result.PrimaryUsedPercentAfter != nil ||
				result.SecondaryUsedPercentAfter == nil || *result.SecondaryUsedPercentAfter != float64(test.used)) {
				t.Fatalf("weekly-only quota did not replace daily primary: %s", response.Body.String())
			}
		})
	}
}

func TestManualProbePreservesWarmupAccounting(t *testing.T) {
	for _, test := range []struct {
		name, response                  string
		upstreamStatus, status, pending int
		tokens                          int64
	}{
		{"zero", `{"type":"response.completed","response":{"id":"probe","status":"completed","output":[],"usage":{"input_tokens":0,"output_tokens":0}}}`, 200, 200, 0, 0},
		{"missing_content_type", `{"type":"response.completed","response":{"id":"probe","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1}}}`, 200, 200, 0, 3},
		{"missing", `{"type":"response.completed","response":{"id":"probe","status":"completed","output":[]}}`, 200, 502, 1, 0},
		{"partial", `{"type":"response.completed","response":{"id":"probe","status":"completed","output":[],"usage":{"input_tokens":2}}}`, 200, 502, 1, 0},
		{"charged_quota", `{"type":"response.failed","response":{"id":"probe","status":"failed","error":{"code":"usage_limit_reached"},"usage":{"input_tokens":2,"output_tokens":1}}}`, 200, 200, 0, 3},
		{"partial_quota", `{"error":{"code":"usage_limit_reached"},"usage":{"input_tokens":2}}`, 429, 200, 1, 0},
		{"free_quota", `{"error":{"code":"usage_limit_reached"}}`, 429, 200, 0, 0},
		{"unsupported_model", `{"detail":"The 'gpt-6-luna' model is not supported when using Codex with a ChatGPT account."}`, 400, 502, 1, 0},
		{"truncated", `{"type":"response.output_text.delta","delta":"partial"}`, 200, 502, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int64
			expectedVersion := "0.156.0"
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Version") != expectedVersion || r.Header.Get("User-Agent") != "codex_cli_rs/"+expectedVersion {
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"detail":"The 'gpt-6-luna' model is not supported when using Codex with a ChatGPT account."}`)
					return
				}
				var request struct {
					Model           string            `json:"model"`
					MaxOutputTokens json.RawMessage   `json:"max_output_tokens"`
					Stream          bool              `json:"stream"`
					Store           bool              `json:"store"`
					Instructions    *string           `json:"instructions"`
					Input           []json.RawMessage `json:"input"`
				}
				if json.NewDecoder(r.Body).Decode(&request) != nil || request.Model != "gpt-6-luna" {
					t.Error("default probe did not select gpt-6-luna")
				}
				if request.MaxOutputTokens != nil {
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"detail":"Unsupported parameter: max_output_tokens"}`)
					return
				}
				if !request.Stream || request.Store || request.Instructions == nil || len(request.Input) != 1 {
					t.Error("probe did not use the subscription request shape")
				}
				if test.upstreamStatus != 200 {
					w.WriteHeader(test.upstreamStatus)
					fmt.Fprint(w, test.response)
					return
				}
				if test.name == "missing_content_type" {
					w.Header()["Content-Type"] = nil // Suppress net/http's automatic MIME sniffing.
				} else {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				fmt.Fprint(w, "data: "+test.response+"\n\n")
			}))
			defer upstream.Close()
			server, store, _ := newAccountsTestServer(t, &httpStubOAuth{})
			ctx := context.Background()
			account := domain.Account{ID: "probe-account", Kind: domain.AccountChatGPT, Email: "probe@example.invalid", PlanType: "plus", Status: domain.AccountPaused, CreatedAt: time.Now()}
			if err := store.SaveAccount(ctx, account); err != nil {
				t.Fatal(err)
			}
			ciphertext, err := server.cipher.Encrypt([]byte("synthetic-probe-token"))
			if err != nil {
				t.Fatal(err)
			}
			if err := store.SaveAccountCredential(ctx, domain.AccountCredential{AccountID: account.ID, AccessTokenEncrypted: ciphertext, RefreshTokenEncrypted: ciphertext, IDTokenEncrypted: ciphertext}); err != nil {
				t.Fatal(err)
			}
			adapter := provider.New(store, nativeTokenSource{}, server.cipher, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL, ResolveClientVersion: store.LoadCodexClientVersion})
			defer adapter.Close()
			warmups := application.NewWarmupService(store, adapter, store, nativeAdmission{}, nil, time.Now)
			admin := http.NewServeMux()
			server.registerAdmin(admin)
			server.registerWarmupRoutes(admin, warmups)
			root := http.NewServeMux()
			server.registerAuth(root)
			root.Handle("/api/", server.requireAdmin(admin))
			unauth := httptest.NewRecorder()
			root.ServeHTTP(unauth, httptest.NewRequest(http.MethodPost, "/api/accounts/probe-account/probe", strings.NewReader(`{}`)))
			if unauth.Code != 401 || calls.Load() != 0 {
				t.Fatal("probe dispatched before admin authorization")
			}
			setup := httptest.NewRequest(http.MethodPost, "http://localhost/api/dashboard-auth/password/setup", strings.NewReader(`{"password":"synthetic-probe-password","bootstrapToken":"synthetic-bootstrap-token-0123456789abcdef"}`))
			setup.RemoteAddr = "127.0.0.1:5678"
			setup.Header.Set("Content-Type", "application/json")
			setupRec := httptest.NewRecorder()
			root.ServeHTTP(setupRec, setup)
			if setupRec.Code != 200 {
				t.Fatalf("admin setup: %d", setupRec.Code)
			}
			if test.name == "zero" {
				settings, err := store.LoadSettings(ctx)
				if err != nil {
					t.Fatal(err)
				}
				expectedVersion = "0.157.0"
				update := httptest.NewRequest(http.MethodPut, "http://localhost/api/settings", strings.NewReader(fmt.Sprintf(`{"expectedVersion":%d,"codexClientVersion":%q}`, settings.Version, expectedVersion)))
				update.Header.Set("Content-Type", "application/json")
				update.AddCookie(setupRec.Result().Cookies()[0])
				saved := httptest.NewRecorder()
				root.ServeHTTP(saved, update)
				if saved.Code != 200 || calls.Load() != 0 {
					t.Fatalf("version save failed or generated traffic: %d calls=%d", saved.Code, calls.Load())
				}
			}
			request := httptest.NewRequest(http.MethodPost, "http://localhost/api/accounts/probe-account/probe", strings.NewReader(`{}`))
			request.Header.Set("Content-Type", "application/json")
			request.AddCookie(setupRec.Result().Cookies()[0])
			response := httptest.NewRecorder()
			root.ServeHTTP(response, request)
			if response.Code != test.status || calls.Load() != 1 {
				t.Fatalf("probe outcome: %d %s calls=%d", response.Code, response.Body.String(), calls.Load())
			}
			pending, err := store.ListReservationsNeedingReconciliation(ctx, "", 10)
			totals, totalsErr := store.UsageTotals(ctx, "", account.ID)
			if err != nil || totalsErr != nil || len(pending) != test.pending || totals.RequestCount != int64(1-test.pending) || totals.Usage.InputTokens+totals.Usage.OutputTokens != test.tokens {
				t.Fatalf("probe accounting: totals=%+v pending=%d err=%v/%v", totals, len(pending), err, totalsErr)
			}
			logs, err := store.ListRequestLogs(ctx, domain.RequestLogFilter{Limit: 10})
			if err != nil || len(logs.Requests) != 1 || logs.Requests[0].RequestKind != "warmup" || logs.Requests[0].APIKeyID != nil {
				t.Fatalf("warmup identity: %+v %v", logs, err)
			}
			if test.pending != 0 && (logs.Requests[0].Tokens != nil || logs.Requests[0].CostUSD != nil) {
				t.Fatal("unknown warmup billing was shown as free")
			}
			updated, err := store.GetAccount(ctx, account.ID)
			if err != nil || updated.Status != domain.AccountPaused {
				t.Fatalf("probe changed operator state: %s %v", updated.Status, err)
			}
		})
	}
}
