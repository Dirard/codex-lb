package sqlite

import (
	"errors"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

func TestImagesSummaryFirstHourSurvivesRetention(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	start := fixedTime.UTC().Truncate(time.Hour)
	now := start.Add(30*24*time.Hour + 30*time.Minute)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO usage_events
 (request_id,requested_at,model,request_kind,status,cost_microdollars)
 VALUES('first',?,'gpt-image-2','image_generation','success',123)`, millis(start.Add(45*time.Minute))); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		report, err := application.ImagesSummary(ctx, s, application.ImagesSummaryParams{Days: 30}, now)
		if err != nil || !report.Since.Equal(start) || report.Totals.Generations != 1 || report.Totals.CostMicrodollars != 123 {
			t.Fatalf("first hour: %+v %v", report, err)
		}
	}
	check()
	if n, err := s.FoldAndPruneRequestLogs(ctx, start.Add(time.Hour), 100); err != nil || n != 1 {
		t.Fatalf("retention: %d %v", n, err)
	}
	check()
}

func TestImagesSummaryRetentionAndImportWatermark(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	start, end := fixedTime, fixedTime.Add(24*time.Hour)
	watermark := start.Add(2 * time.Hour)
	setRollupWatermark(t, s, watermark)
	const key = "\x1fkey"
	insert := func(id string, at time.Time, keyID, imported any, kind, status string, cost int64) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO usage_events
 (request_id,requested_at,api_key_id,legacy_request_id,model,request_kind,status,cost_microdollars)
 VALUES(?,?,?,?,'test',?,?,?)`, id, millis(at), keyID, imported, kind, status, cost); err != nil {
			t.Fatal(err)
		}
	}
	insert("first", start, key, nil, "image_generation", "error", 1)
	insert("second", start, key, nil, "image_generation", "cancelled", 2)
	insert("keyless", start, nil, nil, "image_edit", "completed", 4)
	insert("other", start, key, nil, "normal", "error", 100)
	if n, err := s.FoldAndPruneRequestLogs(ctx, watermark, 100); err != nil || n != 4 {
		t.Fatalf("folded %d: %v", n, err)
	}
	insert("duplicate", start, key, "legacy-1", "image_edit", "error", 100)
	insert("boundary", watermark, key, "legacy-2", "image_edit", "completed", 8)
	insert("native", start, key, nil, "image_edit", "success", 16)
	insert("before", start.Add(-time.Millisecond), key, nil, "image_edit", "error", 100)
	insert("after", end, key, nil, "image_generation", "error", 100)
	data, err := s.ImagesSummaryData(ctx, start, end)
	if err != nil {
		t.Fatal(err)
	}
	want := domain.ImageMetrics{Generations: 2, Edits: 2, Failed: 1, Cancelled: 1, CostMicrodollars: 27}
	if len(data.Usage) != 1 || data.Usage[key] != want {
		t.Fatalf("folded and raw events %+v", data.Usage)
	}
	want.Edits++
	want.CostMicrodollars += 4
	if data.Totals != want {
		t.Fatalf("totals including keyless requests %+v", data.Totals)
	}
	if _, err := s.ImagesSummaryData(ctx, start, start.Add(31*24*time.Hour)); !errors.Is(err, ErrInvalid) {
		t.Errorf("unbounded period: %v", err)
	}
}

func TestImagesSummaryReadsOnlyGroupsKeysAndUsage(t *testing.T) {
	s, counter := countingStore(t)
	seedDashboardScale(t, s, dashboardScale{keys: 30, groups: 5, accounts: 4, days: 1, eventsPerKeyHour: 1})
	before := counter.count()
	data, err := s.ImagesSummaryData(t.Context(), dashboardNow.Add(-24*time.Hour), dashboardNow)
	if err != nil || len(data.Groups) != 5 || len(data.Keys) != 30 || data.Totals != (domain.ImageMetrics{}) {
		t.Fatalf("snapshot: %d groups, %d keys, %+v, %v", len(data.Groups), len(data.Keys), data.Totals, err)
	}
	queries := counter.since(before)
	if len(queries) != 3 {
		t.Errorf("got %d statements, want 3", len(queries))
	}
	for _, query := range queries {
		for _, unrelated := range []string{"key_hash", "api_key_limits", "account_quotas", "account_credentials"} {
			if strings.Contains(query, unrelated) {
				t.Errorf("read %s: %s", unrelated, query)
			}
		}
	}
}
