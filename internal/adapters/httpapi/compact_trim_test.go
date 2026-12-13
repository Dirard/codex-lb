package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-lb/internal/adapters/httpapi"
	"codex-lb/internal/adapters/provider"
	"codex-lb/internal/adapters/sqlite"
	"codex-lb/internal/application"
)

func compactTrimFixture(t *testing.T, check func([]byte)) (*httptest.Server, *httptest.Server, *sqlite.Store, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "[compact trim]") {
			t.Error("missing omission marker")
		}
		check(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"response.compact","output":[{"type":"compaction","encrypted_content":"opaque"}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
	}))
	t.Cleanup(upstream.Close)
	responses, store, proxy := wireFixtureWithProxy(t, wireProvider(func(context.Context, application.ResponseTarget, json.RawMessage, func(application.ResponseEvent) error) (application.ResponseResult, error) {
		t.Error("compact trigger reached the Responses provider")
		return application.ResponseResult{}, nil
	}))
	adapter := provider.New(store, fixedTokenSource{}, nil, provider.Config{HTTPClient: upstream.Client(), ChatGPTBaseURL: upstream.URL + "/codex"})
	t.Cleanup(func() { adapter.Close() })
	operations := application.NewCodexOperations(store, store, adapter, time.Hour)
	operations.ConfigureAdmission(proxy)
	operations.ConfigureAccountSelection(proxy)
	proxy.ConfigureCompaction(operations)
	mux := http.NewServeMux()
	httpapi.RegisterCodexOperationRoutes(mux, store, operations, nil)
	standalone := httptest.NewServer(mux)
	t.Cleanup(standalone.Close)
	return standalone, responses, store, &calls
}

func TestCompactRoutesTrimBeforeFileOwnershipAndAccounting(t *testing.T) {
	standalone, responses, store, calls := compactTrimFixture(t, func(body []byte) {
		if strings.Contains(string(body), "old-file") || !strings.Contains(string(body), "latest instruction") ||
			!strings.Contains(string(body), `"type":"configuration_update"`) {
			t.Error("upstream did not receive the prepared history")
		}
	})
	head := `{"role":"user","content":"` + strings.Repeat("x", 50_000) + `"}`
	update := `{"type":"configuration_update","reasoning":{"effort":"high"}}`
	old := `{"role":"assistant","content":[{"type":"input_text","text":"` + strings.Repeat("x", 500_000) + `"},{"type":"input_file","file_id":"old-file"}]}`
	for _, path := range []string{"/backend-api/codex/responses/compact", "/v1/responses/compact/", "/backend-api/codex/responses"} {
		base, trigger := standalone.URL, ""
		if path == "/backend-api/codex/responses" {
			base, trigger = responses.URL, `,{"type":"compaction_trigger"}`
		}
		for _, pinned := range []bool{false, true} {
			latest := `{"role":"user","content":"latest instruction"}`
			if pinned {
				latest = `{"role":"user","content":[{"type":"input_text","text":"latest instruction"},{"type":"input_file","file_id":"unknown-required-file"}]}`
			}
			before := calls.Load()
			bodyJSON := `{"model":"gpt-6-sol","stream":true,"input":[` + head + `,` + update + `,` + old + `,` + latest + trigger + `]}`
			if path == "/v1/responses/compact/" && !pinned {
				bodyJSON = strings.Repeat(" ", 32<<20) + bodyJSON
			}
			request, _ := http.NewRequest("POST", base+path, strings.NewReader(bodyJSON))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer synthetic-key")
			response, err := standalone.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if pinned {
				if response.StatusCode != 409 || calls.Load() != before {
					t.Fatalf("required file pin lost: %d %.200s", response.StatusCode, body)
				}
			} else if response.StatusCode != 200 || calls.Load() != before+1 {
				t.Fatalf("discarded history still pinned compact: %s %d %.200s", path, response.StatusCode, body)
			}
		}
	}
	totals, err := store.UsageTotals(context.Background(), "wire-key", "wire-account")
	if err != nil || totals.RequestCount != 3 || totals.Usage.InputTokens != 6 || totals.Usage.OutputTokens != 3 {
		t.Fatalf("compact accounting: %+v %v", totals, err)
	}
}

func TestCompactRoutesKeepLatestCodexSnapshots(t *testing.T) {
	const instruction = "Preserve this developer instruction."
	developer := func(text string) string {
		return `{"type":"message","role":"developer","content":[{"type":"input_text","text":"` + text + `"}]},`
	}
	var history strings.Builder
	start := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	filler := `{"role":"assistant","content":[{"type":"output_text","text":"` + strings.Repeat("x", 800) + `"}]},`
	var clock, sessions string
	for i := range 950 {
		if i == 475 {
			history.WriteString(developer(instruction))
		}
		if i%2 == 0 {
			clock = start.Add(time.Duration(i) * time.Second).Format("<current_time_reminder>It is 2006-01-02 15:04:05 UTC.</current_time_reminder>")
			history.WriteString(developer(clock))
		} else {
			sessions = fmt.Sprintf("<command_sessions>running %d</command_sessions>", i)
			history.WriteString(developer(sessions))
		}
		history.WriteString(filler)
	}
	// Force even the latest snapshots outside the ordinary retained tail.
	history.WriteString(strings.Repeat(filler, 450))
	history.WriteString(`{"role":"user","content":[{"type":"input_text","text":"continue"}]}`)
	standalone, responses, store, calls := compactTrimFixture(t, func(body []byte) {
		var request struct {
			Input []struct {
				Role    string
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Error(err)
			return
		}
		want := []string{instruction, clock, sessions}
		for _, item := range request.Input {
			if item.Role == "developer" && len(item.Content) == 1 && len(want) > 0 && item.Content[0].Text == want[0] {
				want = want[1:]
			}
		}
		if len(want) > 0 {
			t.Errorf("missing or reordered developer state: %v", want)
		}
	})
	for i, route := range []struct{ url, trigger string }{
		{standalone.URL + "/v1/responses/compact", ""},
		{responses.URL + "/backend-api/codex/responses", `,{"type":"compaction_trigger"}`},
	} {
		status, result := liteHTTPPost(t, route.url, `{"model":"gpt-6-sol","stream":true,"input":[`+history.String()+route.trigger+`]}`)
		n := int64(i + 1)
		if status != http.StatusOK || calls.Load() != n {
			t.Errorf("%s returned %d after %d calls: %.200s", route.url, status, calls.Load(), result)
			continue
		}
		totals, err := store.UsageTotals(t.Context(), "wire-key", "wire-account")
		if err != nil || totals.RequestCount != n || totals.Usage.InputTokens != 2*n || totals.Usage.OutputTokens != n {
			t.Errorf("%s compact accounting: %+v %v", route.url, totals, err)
		}
	}
}
