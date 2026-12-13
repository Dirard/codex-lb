package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"

	"codex-lb/internal/domain"
)

func TestMigration57KeepsExistingAccessAndRaisesReaderFloor(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v56.sqlite")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "_synchronous=0"}).String())
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:56] {
		if _, err := db.ExecContext(ctx, migration); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`INSERT INTO account_groups(id,name,created_at) VALUES('g','Group',0)`,
		`INSERT INTO api_keys(id,name,key_hash,key_prefix,created_at,group_id,group_admin_group_id)
 VALUES('parent','Parent','hash','sk',0,'g','g')`,
		`INSERT INTO api_keys(id,name,key_hash,key_prefix,created_at,parent_key_id,fork_created_by,fork_updated_by,fork_updated_at)
 VALUES('child','Child','childhash','sk',0,'parent','owner','owner',0)`,
		`INSERT INTO schema_compatibility(id,reader_floor) VALUES(1,40)`,
		fmt.Sprintf("PRAGMA application_id=%d", applicationID), "PRAGMA user_version=56",
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openPeerStore(t, path, Options{})
	if state := readSchemaFingerprint(t, path); state.version != SchemaVersion() || state.floor != 57 {
		t.Fatalf("migrated version %d floor %d", state.version, state.floor)
	}
	if group, err := s.GetGroup(ctx, "g"); err != nil || group.ImagesOnly || group.KeyCount != 2 {
		t.Fatalf("migrated group %+v: %v", group, err)
	}
	if key, err := s.FindAPIKeyByHash(ctx, "hash"); err != nil || !key.IsGroupAdmin() || key.OnlyImages() {
		t.Fatalf("group administrator lost access: %v", err)
	}
	if key, err := s.FindAPIKeyByHash(ctx, "childhash"); err != nil || key.Fork == nil || key.OnlyImages() {
		t.Fatalf("fork lost access: %v", err)
	}
}

func checkImageAccess(t *testing.T, s *Store, key domain.APIKey, own, effective bool) {
	t.Helper()
	check := func(got domain.APIKey, err error) {
		t.Helper()
		if err != nil || got.ID != key.ID || got.ImagesOnly != own || got.EffectiveImagesOnly != effective {
			t.Fatalf("%s: own=%t effective=%t, want %t/%t: %v", key.ID,
				got.ImagesOnly, got.EffectiveImagesOnly, own, effective, err)
		}
	}
	check(s.GetStoredAPIKey(t.Context(), key.ID))
	check(s.GetAPIKey(t.Context(), key.ID))
	check(s.FindAPIKeyByHash(t.Context(), key.KeyHash))
}

func TestImagesOnlyFollowsCurrentGroupAndParentAcrossReopenAndMoves(t *testing.T) {
	ctx := t.Context()
	s, path := testStore(t)
	group := domain.AccountGroup{ID: "g", Name: "Group"}
	parent := testKey("parent", &group.ID)
	child := testFork("child", parent.ID)
	saveGroup := func(restricted bool) {
		t.Helper()
		group.ImagesOnly = restricted
		if err := s.SaveGroup(ctx, group, fixedTime); err != nil {
			t.Fatal(err)
		}
	}
	saveGroup(false)
	for _, key := range []domain.APIKey{parent, child} {
		if err := s.SaveAPIKey(ctx, key, fixedTime); err != nil {
			t.Fatal(err)
		}
	}
	saveGroup(true)
	checkImageAccess(t, s, parent, false, true)
	checkImageAccess(t, s, child, false, true)
	if err := s.SaveAPIKey(ctx, testFork("late", parent.ID), fixedTime); !errors.Is(err, domain.ErrImagesOnly) {
		t.Fatalf("fork creation after group restriction: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPeerStore(t, path, Options{})
	if groups, err := s.ListGroups(ctx); err != nil || len(groups) != 1 || !groups[0].ImagesOnly {
		t.Fatalf("group restriction lost after reopening: %v", err)
	}
	if settings, err := s.GroupKeySettings(ctx, group.ID); err != nil || !settings[parent.ID].EffectiveImagesOnly ||
		!settings[child.ID].EffectiveImagesOnly || settings[child.ID].ImagesOnly {
		t.Fatalf("group settings lost inherited access: %v", err)
	}
	// Writing back a key while restricted must not turn inheritance into
	// an independent restriction.
	stored, err := s.GetStoredAPIKey(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAPIKey(ctx, stored, fixedTime); err != nil {
		t.Fatal(err)
	}
	saveGroup(false)
	checkImageAccess(t, s, parent, false, false)
	checkImageAccess(t, s, child, false, false)
	parent.ImagesOnly = true
	if err := s.SaveAPIKey(ctx, parent, fixedTime); err != nil {
		t.Fatal(err)
	}
	checkImageAccess(t, s, child, false, true)
	if err := s.MoveAPIKeyToGroup(ctx, parent.ID, nil, fixedTime); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAPIKeyLimits(ctx, parent.ID, []domain.LimitRule{tokenLimit(100)}, fixedTime); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAPIKeysActive(ctx, []string{parent.ID, child.ID}, false); err != nil {
		t.Fatal(err)
	}
	checkImageAccess(t, s, parent, true, true)
	checkImageAccess(t, s, child, false, true)
	parent.GroupID, parent.ImagesOnly = nil, false
	if err := s.SaveAPIKey(ctx, parent, fixedTime); err != nil {
		t.Fatal(err)
	}
	checkImageAccess(t, s, child, false, false)
	saveGroup(true)
	if err := s.MoveAPIKeyToGroup(ctx, parent.ID, &group.ID, fixedTime); err != nil {
		t.Fatal(err)
	}
	stale := parent
	stale.KeyHash = domain.APIKeyHash("new")
	if err := s.SaveAPIKey(ctx, stale, fixedTime); !errors.Is(err, ErrConflict) {
		t.Fatalf("rotation reverted a move to a restricted group: %v", err)
	}
	checkImageAccess(t, s, parent, false, true)
	checkImageAccess(t, s, child, false, true)
	if err := s.MoveAPIKeyToGroup(ctx, parent.ID, nil, fixedTime); err != nil {
		t.Fatal(err)
	}
	checkImageAccess(t, s, child, false, false)
}

func TestImagesOnlySurvivesDelegatedEditsAndRotations(t *testing.T) {
	ctx := t.Context()
	s, path := testStore(t)
	group := domain.AccountGroup{ID: "g", Name: "Group"}
	if err := s.SaveGroup(ctx, group, fixedTime); err != nil {
		t.Fatal(err)
	}
	parent := testKey("parent", &group.ID)
	child := testFork("child", parent.ID)
	for _, key := range []domain.APIKey{parent, child} {
		if err := s.SaveAPIKey(ctx, key, fixedTime); err != nil {
			t.Fatal(err)
		}
	}
	child.ImagesOnly, child.Fork.UpdatedBy = true, domain.KeyActorAdmin
	if err := s.SaveAPIKey(ctx, child, fixedTime); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAPIKey(ctx, testFork(child.ID, parent.ID), fixedTime); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale owner edit: %v", err)
	}
	child.Name, child.Fork.UpdatedBy = "Renamed", domain.KeyActorOwner
	if err := s.SaveAPIKey(ctx, child, fixedTime); err != nil {
		t.Fatal(err)
	}
	checkImageAccess(t, s, child, true, true)
	checkImageAccess(t, s, parent, false, false)

	prior, err := s.GetStoredAPIKey(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	parent.ImagesOnly = true
	if err := s.SaveAPIKey(ctx, parent, fixedTime); err != nil {
		t.Fatal(err)
	}
	admin := saveGroupAdminActor(t, s, group.ID)
	rotation := prior
	rotation.KeyHash = domain.APIKeyHash("new")
	if err := s.SaveGroupKey(ctx, admin, prior, rotation, fixedTime); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale group administrator rotation: %v", err)
	}
	if err := s.SaveAPIKey(ctx, rotation, fixedTime); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale rotation: %v", err)
	}
	current, err := s.GetStoredAPIKey(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGroupKey(ctx, admin, current, rotation, fixedTime); !errors.Is(err, domain.ErrKeyProtected) {
		t.Fatalf("group administrator changed the restriction: %v", err)
	}
	rotation.ImagesOnly = true
	if err := s.SaveGroupKey(ctx, admin, current, rotation, fixedTime); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FindAPIKeyByHash(ctx, parent.KeyHash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old hash still valid: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPeerStore(t, path, Options{})
	checkImageAccess(t, s, rotation, true, true)
	checkImageAccess(t, s, child, true, true)
}
