package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/domain"
)

func (s *overviewServer) imagesSummary(query string) domain.ImagesSummary {
	s.t.Helper()
	result := s.do("GET", "/api/images/summary"+query, nil, nil)
	if result.Code != http.StatusOK || result.Header().Get("Server-Timing") == "" || result.Header().Get("Cache-Control") != "no-store" {
		s.t.Fatalf("image summary %s: %d %v %s", query, result.Code, result.Header(), result.Body)
	}
	var response domain.ImagesSummary
	decoder := json.NewDecoder(result.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&response); err != nil {
		s.t.Fatal(err)
	}
	if response.GeneratedAt.IsZero() || response.Groups == nil || response.Keys == nil {
		s.t.Fatalf("incomplete image summary %+v", response)
	}
	return response
}

func TestImagesSummaryAccessAndFilters(t *testing.T) {
	server := newOverviewServer(t, nil)
	anonymous := *server
	anonymous.cookie = nil
	if got := anonymous.do("GET", "/api/images/summary", nil, nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous image summary %d", got.Code)
	}
	for _, query := range []string{"days=0", "days=2", "days=8", "days=31", "days=a", "days=1&days=7",
		"offset=-1", "offset=0.1", "limit=500", "groupId=" + strings.Repeat("x", 257), "q=" + strings.Repeat("x", 257)} {
		if got := server.do("GET", "/api/images/summary?"+query, nil, nil); got.Code != http.StatusBadRequest {
			t.Errorf("%s returned %d", query, got.Code)
		}
	}
	seedOverviewRoutes(t, server)
	if empty := server.imagesSummary("/"); empty.Days != 7 || empty.Totals != (domain.ImageMetrics{}) ||
		len(empty.Groups) != 0 || empty.TotalKeys != 0 || len(empty.Keys) != 0 {
		t.Fatalf("unrelated traffic in image summary %+v", empty)
	}
	login := anonymous.do("POST", "/api/key-reports/session", nil, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer team")
	})
	if login.Code != http.StatusOK || len(login.Result().Cookies()) != 1 {
		t.Fatalf("key owner login %d", login.Code)
	}
	anonymous.cookie = login.Result().Cookies()[0]
	if got := anonymous.do("GET", "/api/images/summary/", nil, nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("key owner accessed image summary %d", got.Code)
	}
}

func seedImageActivity(t *testing.T, server *overviewServer) {
	t.Helper()
	seedOverviewRoutes(t, server)
	ctx, now := t.Context(), time.Now().UTC()
	images := "images"
	for _, group := range []domain.AccountGroup{
		{ID: "idle", Name: "Empty", ImagesOnly: true},
		{ID: images, Name: "Images", ImagesOnly: true},
	} {
		if err := server.store.SaveGroup(ctx, group, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []domain.APIKey{
		{ID: "child", Name: "Child", IsActive: true, Fork: &domain.KeyFork{ParentID: "key-solo", CreatedBy: domain.KeyActorOwner, UpdatedBy: domain.KeyActorOwner}},
		{ID: "solo", Name: "Only images", ImagesOnly: true},
		{ID: "idle-child", Name: "Idle", IsActive: true, Fork: &domain.KeyFork{ParentID: "solo", CreatedBy: domain.KeyActorAdmin, UpdatedBy: domain.KeyActorAdmin}},
		{ID: "removed", Name: "Removed", IsActive: true},
	} {
		key.KeyHash, key.KeyPrefix = hashHex("image-"+key.ID), "prefix-"+key.ID
		if err := server.store.SaveAPIKey(ctx, key, now); err != nil {
			t.Fatal(err)
		}
	}
	for i, e := range []struct {
		key, kind, status string
		age               time.Duration
		cost              int64
	}{
		{"key-team", "image_generation", "completed", 48 * time.Hour, 1_234_567},
		{"key-team", "image_edit", "cancelled", time.Hour, 10},
		{"child", "image_edit", "quota", time.Hour, 3},
		{"removed", "image_generation", "success", time.Hour, 7},
		{"key-team", "image_edit", "error", 10 * 24 * time.Hour, 9},
	} {
		id := fmt.Sprintf("img-%d", i)
		at := now.Add(-e.age)
		usage := domain.UsageAmount{InputTokens: 1, CostMicrodollars: e.cost}
		if _, err := server.store.ReserveUsage(ctx, domain.ReservationRequest{ID: id, APIKeyID: e.key, AccountID: "acct-a",
			Model: "gpt-test", Budget: usage, Now: at}); err != nil {
			t.Fatal(err)
		}
		if _, err := server.store.SettleUsage(ctx, id, domain.UsageSettlement{Status: "finalized", Event: domain.UsageEvent{
			RequestID: id, RequestKind: e.kind, Model: "gpt-test", RequestedAt: at, Status: e.status, Usage: usage}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.store.DeleteAPIKey(ctx, "removed"); err != nil {
		t.Fatal(err)
	}
	if err := server.store.MoveAPIKeyToGroup(ctx, "key-solo", &images, now); err != nil {
		t.Fatal(err)
	}
	if n, err := server.store.FoldAndPruneRequestLogs(ctx, now.Add(-24*time.Hour), 100); err != nil || n != 2 {
		t.Fatalf("retention fold %d %v", n, err)
	}
}

func TestImagesSummaryRoute(t *testing.T) {
	server := newOverviewServer(t, nil)
	seedImageActivity(t, server)
	report := server.imagesSummary("")
	want := domain.ImageMetrics{Generations: 2, Edits: 2, Failed: 1, Cancelled: 1, CostMicrodollars: 1_234_587}
	if report.Totals != want || report.TotalKeys != 5 || len(report.Keys) != 5 || len(report.Groups) != 4 {
		t.Fatalf("image summary %+v", report)
	}
	child, idle, solo, parent, team := report.Keys[0], report.Keys[1], report.Keys[2], report.Keys[3], report.Keys[4]
	if child.ID != "child" || child.ImagesOnly || !child.EffectiveImagesOnly || child.GroupID == nil || *child.GroupID != "images" ||
		child.GroupName == nil || *child.GroupName != "Images" || child.Usage != (domain.ImageMetrics{Edits: 1, Failed: 1, CostMicrodollars: 3}) ||
		idle.ID != "idle-child" || !idle.EffectiveImagesOnly || idle.ImagesOnly || idle.Status != "disabled" ||
		solo.ID != "solo" || !solo.ImagesOnly || !solo.EffectiveImagesOnly || solo.GroupID != nil || solo.GroupName != nil ||
		parent.ID != "key-solo" || !parent.EffectiveImagesOnly || parent.Usage != (domain.ImageMetrics{}) ||
		team.ID != "key-team" || team.EffectiveImagesOnly || team.Status != "active" ||
		team.Usage != (domain.ImageMetrics{Generations: 1, Edits: 1, Cancelled: 1, CostMicrodollars: 1_234_577}) {
		t.Fatalf("image keys %+v", report.Keys)
	}
	empty, moved, general, ungrouped := report.Groups[0], report.Groups[1], report.Groups[2], report.Groups[3]
	if !empty.ImagesOnly || empty.KeyCount != 0 || !moved.ImagesOnly || moved.KeyCount != 2 || moved.Usage != child.Usage ||
		general.ImagesOnly || general.KeyCount != 1 || general.Usage != team.Usage || ungrouped.ID != nil || ungrouped.KeyCount != 2 {
		t.Fatalf("image groups %+v", report.Groups)
	}
	for _, filter := range []struct {
		query, key string
		total      int
	}{
		{"?q=PREFIX-CHILD", "child", 1},
		{"?q=IMAGES&groupId=", "solo", 1},
		{"?groupId=images&q=solo", "key-solo", 1},
		{"?groupId=images&offset=1", "key-solo", 2},
	} {
		filtered := server.imagesSummary(filter.query)
		if len(filtered.Keys) != 1 || filtered.Keys[0].ID != filter.key || filtered.TotalKeys != filter.total ||
			!reflect.DeepEqual(filtered.Groups, report.Groups) || filtered.Totals != want {
			t.Errorf("filtered summary %s %+v", filter.query, filtered)
		}
	}
	if day := server.imagesSummary("?days=1"); day.Days != 1 || day.Totals != (domain.ImageMetrics{Generations: 1, Edits: 2, Failed: 1, Cancelled: 1, CostMicrodollars: 20}) {
		t.Fatalf("day %+v", day)
	}
	if month := server.imagesSummary("?days=30"); month.Days != 30 || month.Totals != (domain.ImageMetrics{Generations: 2, Edits: 3, Failed: 2, Cancelled: 1, CostMicrodollars: 1_234_596}) {
		t.Fatalf("month %+v", month)
	}
}

func TestImagesSummaryPages(t *testing.T) {
	server := newOverviewServer(t, nil)
	group := domain.AccountGroup{ID: "art", Name: "Art", ImagesOnly: true}
	if err := server.store.SaveGroup(t.Context(), group, time.Now()); err != nil {
		t.Fatal(err)
	}
	ids := seedManyKeys(t, server, "Art", 51, &group.ID)
	for offset, count := range map[int]int{0: 50, 50: 1, 51: 0} {
		result := server.imagesSummary(fmt.Sprintf("?q=art&offset=%d", offset))
		if result.TotalKeys != len(ids) || len(result.Keys) != count || len(result.Groups) != 1 || result.Groups[0].KeyCount != 51 {
			t.Fatalf("offset %d: %+v", offset, result)
		}
		for i, key := range result.Keys {
			if key.ID != ids[offset+i] {
				t.Errorf("key %d at offset %d: %s", i, offset, key.ID)
			}
		}
	}
}
