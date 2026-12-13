package sqlite

import (
	"errors"
	"testing"
	"time"

	"codex-lb/internal/domain"
)

func saveGroupAdminActor(t *testing.T, s *Store, groupID string) domain.APIKey {
	t.Helper()
	admin := testKey("admin-"+groupID, &groupID)
	admin.GroupAdmin = true
	if err := s.SaveAPIKey(t.Context(), admin, fixedTime); err != nil {
		t.Fatal(err)
	}
	stored, err := s.GetAPIKey(t.Context(), admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestGroupKeyWritesRecheckCurrentAdministrator(t *testing.T) {
	for _, change := range []string{"restricted", "disabled", "demoted", "rotated", "expired", "moved", "deleted"} {
		t.Run(change, func(t *testing.T) {
			s, _ := testStore(t)
			ctx := t.Context()
			group := domain.AccountGroup{ID: "g", Name: "Group"}
			if err := s.SaveGroup(ctx, group, fixedTime); err != nil {
				t.Fatal(err)
			}
			if err := s.SaveAPIKey(ctx, testKey("target", &group.ID), fixedTime); err != nil {
				t.Fatal(err)
			}
			target, err := s.GetStoredAPIKey(ctx, "target")
			if err != nil {
				t.Fatal(err)
			}
			admin := saveGroupAdminActor(t, s, group.ID)
			current := admin
			switch change {
			case "restricted":
				current.ImagesOnly = true
			case "disabled":
				current.IsActive = false
			case "demoted":
				current.GroupAdmin = false
			case "rotated":
				current.KeyHash = domain.APIKeyHash("new administrator secret")
			case "expired":
				past := time.Now().Add(-time.Hour)
				current.ExpiresAt = &past
			case "moved":
				other := domain.AccountGroup{ID: "other", Name: "Other"}
				if err := s.SaveGroup(ctx, other, fixedTime); err != nil {
					t.Fatal(err)
				}
				current.GroupID = &other.ID
			case "deleted":
				if err := s.DeleteAPIKey(ctx, admin.ID); err != nil {
					t.Fatal(err)
				}
			}
			if change != "deleted" {
				if err := s.SaveAPIKey(ctx, current, fixedTime); err != nil {
					t.Fatal(err)
				}
			}
			edited := target
			edited.Name = "changed"
			if err := s.CreateGroupKey(ctx, admin, testKey("issued", &group.ID), fixedTime); !errors.Is(err, domain.ErrGroupAdminRequired) {
				t.Errorf("create: %v", err)
			}
			if err := s.SaveGroupKey(ctx, admin, target, edited, fixedTime); !errors.Is(err, domain.ErrGroupAdminRequired) {
				t.Errorf("edit: %v", err)
			}
			if err := s.DeleteGroupKey(ctx, admin, target.ID); !errors.Is(err, domain.ErrGroupAdminRequired) {
				t.Errorf("delete: %v", err)
			}
		})
	}
}
