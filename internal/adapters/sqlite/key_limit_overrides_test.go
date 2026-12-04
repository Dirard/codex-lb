package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/domain"
)

func effectiveCostLimit(t *testing.T, s *Store, keyID string, window domain.LimitWindow) int64 {
	t.Helper()
	key, err := s.GetStoredAPIKey(context.Background(), keyID)
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range key.Limits {
		if rule.Type == domain.LimitCostUSD && rule.Window == window && rule.ModelFilter == nil {
			return rule.MaxValue
		}
	}
	return -1
}

// A grouped key's own limits stay below the group's, follow later group
// changes without being rewritten and leave with the group
// (specs/group-admin-keys.md R1, R2, R13, R14).
func TestOwnLimitsStayBelowTheGroup(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	weekly := func(max int64) domain.LimitRule {
		return domain.LimitRule{Type: domain.LimitCostUSD, Window: domain.WindowWeekly, MaxValue: max}
	}
	for _, group := range []domain.AccountGroup{{ID: "grp-a", Name: "A", Limits: []domain.LimitRule{weekly(50)}}, {ID: "grp-b", Name: "B"}} {
		if err := s.SaveGroup(ctx, group, now); err != nil {
			t.Fatal(err)
		}
	}
	group := "grp-a"
	key := domain.APIKey{ID: "k", Name: "K", KeyHash: strings.Repeat("1", 64), KeyPrefix: "sk", IsActive: true, GroupID: &group,
		LimitOverrides: []domain.LimitRule{weekly(10)}, GroupAdmin: true}
	if err := s.SaveAPIKey(ctx, key, now); err != nil {
		t.Fatal(err)
	}
	if got := effectiveCostLimit(t, s, "k", domain.WindowWeekly); got != 10 {
		t.Fatalf("own limit not applied: %d", got)
	}
	stored, err := s.GetStoredAPIKey(ctx, "k")
	if err != nil || !stored.GroupAdmin || len(stored.LimitOverrides) != 1 || stored.LimitOverrides[0].MaxValue != 10 {
		t.Fatalf("stored key %+v %v", stored, err)
	}
	if err := s.SaveGroup(ctx, domain.AccountGroup{ID: "grp-a", Name: "A", Limits: []domain.LimitRule{weekly(5)}}, now); err != nil {
		t.Fatal(err)
	}
	if got := effectiveCostLimit(t, s, "k", domain.WindowWeekly); got != 5 {
		t.Fatalf("lower group limit not applied: %d", got)
	}
	if stored, _ := s.GetStoredAPIKey(ctx, "k"); len(stored.LimitOverrides) != 1 || stored.LimitOverrides[0].MaxValue != 10 {
		t.Fatalf("own limit rewritten: %+v", stored.LimitOverrides)
	}
	if err := s.SaveGroup(ctx, domain.AccountGroup{ID: "grp-a", Name: "A", Limits: []domain.LimitRule{weekly(50)}}, now); err != nil {
		t.Fatal(err)
	}
	if got := effectiveCostLimit(t, s, "k", domain.WindowWeekly); got != 10 {
		t.Fatalf("raised group limit lifted the own limit: %d", got)
	}
	key.LimitOverrides = []domain.LimitRule{weekly(80)}
	if err := s.SaveAPIKey(ctx, key, now); !errors.Is(err, domain.ErrLimitAboveGroup) {
		t.Fatalf("own limit above the group: %v", err)
	}
	ungrouped := domain.APIKey{ID: "u", Name: "U", KeyHash: strings.Repeat("2", 64), KeyPrefix: "sk", IsActive: true,
		LimitOverrides: []domain.LimitRule{weekly(1)}}
	if err := s.SaveAPIKey(ctx, ungrouped, now); !errors.Is(err, domain.ErrOwnLimitsUngrouped) {
		t.Fatalf("own limits on an ungrouped key: %v", err)
	}
	ungrouped.LimitOverrides, ungrouped.GroupAdmin = nil, true
	if err := s.SaveAPIKey(ctx, ungrouped, now); !errors.Is(err, domain.ErrInvalidGroupAdmin) {
		t.Fatalf("group admin without a group: %v", err)
	}
	// Moving to the same group keeps the role and own limits; another group
	// clears both.
	if err := s.MoveAPIKeyToGroup(ctx, "k", &group, now); err != nil {
		t.Fatal(err)
	}
	if stored, _ := s.GetStoredAPIKey(ctx, "k"); !stored.GroupAdmin || len(stored.LimitOverrides) != 1 {
		t.Fatalf("same-group move cleared the key: %+v", stored)
	}
	other := "grp-b"
	if err := s.MoveAPIKeyToGroup(ctx, "k", &other, now); err != nil {
		t.Fatal(err)
	}
	if stored, _ := s.GetStoredAPIKey(ctx, "k"); stored.GroupAdmin || len(stored.LimitOverrides) != 0 {
		t.Fatalf("move to another group kept the role or own limits: %+v", stored)
	}
	settings, err := s.GroupKeySettings(ctx, "grp-b")
	if err != nil || len(settings) != 1 || settings["k"].LimitOverrides == nil {
		t.Fatalf("group key settings %+v %v", settings, err)
	}
}
