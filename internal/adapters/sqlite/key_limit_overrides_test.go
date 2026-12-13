package sqlite

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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

// After the administrator lowers a group rule below a key's stored own rule,
// the key can still be saved (disabled, rotated, renamed) without rewriting
// that rule; only a new or raised rule must stay within the group (R13, R14).
func TestSavingAKeyKeepsAnOwnRuleAboveALoweredGroup(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	weekly := func(max int64) domain.LimitRule {
		return domain.LimitRule{Type: domain.LimitCostUSD, Window: domain.WindowWeekly, MaxValue: max}
	}
	daily := func(max int64) domain.LimitRule {
		return domain.LimitRule{Type: domain.LimitCostUSD, Window: domain.WindowDaily, MaxValue: max}
	}
	group := "grp-a"
	if err := s.SaveGroup(ctx, domain.AccountGroup{ID: group, Name: "A", Limits: []domain.LimitRule{weekly(50), daily(50)}}, now); err != nil {
		t.Fatal(err)
	}
	key := domain.APIKey{ID: "k", Name: "K", KeyHash: strings.Repeat("1", 64), KeyPrefix: "sk", IsActive: true, GroupID: &group,
		LimitOverrides: []domain.LimitRule{weekly(10)}}
	if err := s.SaveAPIKey(ctx, key, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGroup(ctx, domain.AccountGroup{ID: group, Name: "A", Limits: []domain.LimitRule{weekly(5), daily(50)}}, now); err != nil {
		t.Fatal(err)
	}
	stored, err := s.GetStoredAPIKey(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	disabled := stored
	disabled.IsActive = false
	if err := s.SaveAPIKey(ctx, disabled, now); err != nil {
		t.Fatalf("disable after the group was lowered: %v", err)
	}
	rotated := disabled
	rotated.KeyHash, rotated.Name = strings.Repeat("2", 64), "K renamed"
	if err := s.SaveAPIKey(ctx, rotated, now); err != nil {
		t.Fatalf("rotate after the group was lowered: %v", err)
	}
	if stored, _ := s.GetStoredAPIKey(ctx, "k"); len(stored.LimitOverrides) != 1 || stored.LimitOverrides[0].MaxValue != 10 || stored.IsActive {
		t.Fatalf("own rule rewritten or save lost: %+v", stored)
	}
	if got := effectiveCostLimit(t, s, "k", domain.WindowWeekly); got != 5 {
		t.Fatalf("the lowered group limit does not apply: %d", got)
	}
	lowered := rotated
	lowered.LimitOverrides = []domain.LimitRule{weekly(8)}
	if err := s.SaveAPIKey(ctx, lowered, now); err != nil {
		t.Fatalf("lowering a kept rule: %v", err)
	}
	for name, rules := range map[string][]domain.LimitRule{
		"raised":   {weekly(9)},
		"new rule": {weekly(8), daily(60)},
	} {
		changed := rotated
		changed.LimitOverrides = rules
		if err := s.SaveAPIKey(ctx, changed, now); !errors.Is(err, domain.ErrLimitAboveGroup) {
			t.Fatalf("%s own rule above the group: %v", name, err)
		}
	}
	// Another group checks every rule against its own ceiling.
	other := "grp-b"
	if err := s.SaveGroup(ctx, domain.AccountGroup{ID: other, Name: "B", Limits: []domain.LimitRule{weekly(5)}}, now); err != nil {
		t.Fatal(err)
	}
	moved := lowered
	moved.GroupID = &other
	if err := s.SaveAPIKey(ctx, moved, now); !errors.Is(err, domain.ErrLimitAboveGroup) {
		t.Fatalf("own rule above the new group: %v", err)
	}
}

// The group role and the own rules belong to the group they were granted
// for. Older code (a rollback, or the previous version during an additive
// migration) moves a key by changing group_id alone; the key must then
// neither administer the new group nor carry the old group's rules, and it
// must still save (R2).
func TestGroupRoleAndOwnRulesStayWithTheirGroup(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	weekly := func(max int64) domain.LimitRule {
		return domain.LimitRule{Type: domain.LimitCostUSD, Window: domain.WindowWeekly, MaxValue: max}
	}
	for _, group := range []domain.AccountGroup{{ID: "grp-a", Name: "A", Limits: []domain.LimitRule{weekly(50)}}, {ID: "grp-b", Name: "B", Limits: []domain.LimitRule{weekly(40)}}} {
		if err := s.SaveGroup(ctx, group, now); err != nil {
			t.Fatal(err)
		}
	}
	group := "grp-a"
	key := domain.APIKey{ID: "k", Name: "K", KeyHash: strings.Repeat("1", 64), KeyPrefix: "sk", IsActive: true, GroupID: &group,
		LimitOverrides: []domain.LimitRule{weekly(10)}, GroupAdmin: true}
	for _, move := range []struct {
		name  string
		group any
	}{{"another group", "grp-b"}, {"no group", nil}} {
		if err := s.SaveAPIKey(ctx, key, now); err != nil {
			t.Fatal(err)
		}
		if stored, err := s.GetStoredAPIKey(ctx, "k"); err != nil || !stored.IsGroupAdmin() || len(stored.LimitOverrides) != 1 {
			t.Fatalf("%s: the key does not administer grp-a: %+v %v", move.name, stored, err)
		}
		if _, err := s.db.Exec(`UPDATE api_keys SET group_id=?,account_assignment_scope_enabled=1 WHERE id='k'`, move.group); err != nil {
			t.Fatal(err)
		}
		stored, err := s.GetStoredAPIKey(ctx, "k")
		if err != nil || stored.GroupAdmin || stored.IsGroupAdmin() || len(stored.LimitOverrides) != 0 {
			t.Fatalf("%s: the old group's role or rules apply: %+v %v", move.name, stored, err)
		}
		if move.group != nil {
			settings, err := s.GroupKeySettings(ctx, "grp-b")
			if err != nil || len(settings["k"].LimitOverrides) != 0 {
				t.Fatalf("%s: group settings carry the old rules: %+v %v", move.name, settings, err)
			}
			if err := s.SaveGroup(ctx, domain.AccountGroup{ID: "grp-b", Name: "B", Limits: []domain.LimitRule{weekly(40)}}, now); err != nil {
				t.Fatal(err)
			}
			if got := effectiveCostLimit(t, s, "k", domain.WindowWeekly); got != 40 {
				t.Fatalf("%s: the old group's own rule applies: %d", move.name, got)
			}
			entities, err := s.OverviewEntities(ctx, now)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range entities.Keys {
				if row.ID == "k" && row.GroupAdmin {
					t.Fatalf("%s: the overview reports the old role", move.name)
				}
			}
		}
		stored.Name = "K " + move.name
		if err := s.SaveAPIKey(ctx, stored, now); err != nil {
			t.Fatalf("%s: saving the moved key: %v", move.name, err)
		}
	}
}

// A group administrator's write checks the key again in the write
// transaction: a stale copy never undoes the administrator's concurrent
// move, group-admin flag or new secret, and a delete never reaches a key that
// left the group or became protected (R10).
func TestGroupKeyWritesRecheckTheKeyInTheTransaction(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	hashOf := func(secret string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(secret))) }
	for _, group := range []domain.AccountGroup{{ID: "grp-a", Name: "A"}, {ID: "grp-b", Name: "B"}} {
		if err := s.SaveGroup(ctx, group, now); err != nil {
			t.Fatal(err)
		}
	}
	groupA, groupB := "grp-a", "grp-b"
	save := func(id string) domain.APIKey {
		t.Helper()
		key := domain.APIKey{ID: id, Name: id, KeyHash: hashOf(id), KeyPrefix: "sk", IsActive: true, GroupID: &groupA}
		if err := s.SaveAPIKey(ctx, key, now); err != nil {
			t.Fatal(err)
		}
		stored, err := s.GetStoredAPIKey(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	renamed := func(prior domain.APIKey) domain.APIKey {
		key := prior
		key.Name = "renamed by the group admin"
		return key
	}

	adminA := saveGroupAdminActor(t, s, groupA)
	adminB := saveGroupAdminActor(t, s, groupB)
	moved := save("moved")
	if err := s.MoveAPIKeyToGroup(ctx, "moved", &groupB, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGroupKey(ctx, adminA, moved, renamed(moved), now); !errors.Is(err, domain.ErrKeyNotInGroup) {
		t.Fatalf("stale write after a move: %v", err)
	}
	if err := s.DeleteGroupKey(ctx, adminA, "moved"); !errors.Is(err, domain.ErrKeyNotInGroup) {
		t.Fatalf("delete after a move: %v", err)
	}
	if got, err := s.GetStoredAPIKey(ctx, "moved"); err != nil || got.GroupID == nil || *got.GroupID != groupB || got.Name != "moved" {
		t.Fatalf("moved key changed: %+v %v", got, err)
	}

	promoted := save("promoted")
	flagged := promoted
	flagged.GroupAdmin = true
	if err := s.SaveAPIKey(ctx, flagged, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGroupKey(ctx, adminA, promoted, renamed(promoted), now); !errors.Is(err, domain.ErrKeyProtected) {
		t.Fatalf("stale write after the flag: %v", err)
	}
	if err := s.DeleteGroupKey(ctx, adminA, "promoted"); !errors.Is(err, domain.ErrKeyProtected) {
		t.Fatalf("delete after the flag: %v", err)
	}
	if got, err := s.GetStoredAPIKey(ctx, "promoted"); err != nil || !got.GroupAdmin || got.Name != "promoted" {
		t.Fatalf("promoted key changed: %+v %v", got, err)
	}

	rotated := save("rotated")
	fresh := rotated
	fresh.KeyHash = hashOf("rotated again")
	if err := s.SaveAPIKey(ctx, fresh, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGroupKey(ctx, adminA, rotated, renamed(rotated), now); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale write after a new secret: %v", err)
	}
	if got, err := s.GetStoredAPIKey(ctx, "rotated"); err != nil || got.KeyHash != fresh.KeyHash || got.Name != "rotated" {
		t.Fatalf("rotated key changed: %+v %v", got, err)
	}

	plain := save("plain")
	fork := domain.APIKey{ID: "fork", Name: "fork", KeyHash: hashOf("fork"), KeyPrefix: "sk", IsActive: true,
		Fork: &domain.KeyFork{ParentID: "plain", CreatedBy: domain.KeyActorOwner, UpdatedBy: domain.KeyActorOwner}}
	if err := s.SaveAPIKey(ctx, fork, now); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteGroupKey(ctx, adminA, "fork"); !errors.Is(err, domain.ErrKeyProtected) {
		t.Fatalf("delete of a fork: %v", err)
	}
	if err := s.DeleteGroupKey(ctx, adminB, "plain"); !errors.Is(err, domain.ErrKeyNotInGroup) {
		t.Fatalf("delete from another group: %v", err)
	}
	if err := s.SaveGroupKey(ctx, adminA, plain, renamed(plain), now); err != nil {
		t.Fatalf("current write: %v", err)
	}
	if err := s.DeleteGroupKey(ctx, adminA, "plain"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	for _, id := range []string{"plain", "fork"} {
		if _, err := s.GetStoredAPIKey(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s not deleted: %v", id, err)
		}
	}
}
