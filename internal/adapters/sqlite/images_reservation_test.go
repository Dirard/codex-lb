package sqlite

import (
	"errors"
	"testing"

	"codex-lb/internal/domain"
)

func TestImageReservationRechecksCurrentScopeAndLeavesPriorSettlementIntact(t *testing.T) {
	ctx := t.Context()
	store, _ := testStore(t)
	saveTestAccount(t, store, "acct")
	group := domain.AccountGroup{ID: "g", Name: "G", AccountIDs: []string{"acct"}}
	if err := store.SaveGroup(ctx, group, fixedTime); err != nil {
		t.Fatal(err)
	}
	for _, k := range []domain.APIKey{testKey("parent", &group.ID), testFork("fork", "parent")} {
		if err := store.SaveAPIKey(ctx, k, fixedTime); err != nil {
			t.Fatal(err)
		}
	}
	r := domain.ReservationRequest{ID: "first", APIKeyID: "fork", AccountID: "acct", Model: "gpt-image-2", Now: fixedTime,
		Budget: domain.UsageAmount{InputTokens: 10, OutputTokens: 10, CostMicrodollars: 100}}
	if _, err := store.ReserveUsage(ctx, r); err != nil {
		t.Fatal(err)
	}
	group.ImagesOnly = true
	if err := store.SaveGroup(ctx, group, fixedTime); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteOwnedFork(ctx, testKey("parent", &group.ID), "fork"); !errors.Is(err, domain.ErrImagesOnly) {
		t.Fatalf("fork delete after restriction: %v", err)
	}
	if _, err := store.SettleUsage(ctx, r.ID, domain.UsageSettlement{Status: "finalized", Event: domain.UsageEvent{
		RequestID: r.ID, Model: r.Model, RequestedAt: fixedTime, Status: "success", RequestKind: "normal", Usage: r.Budget,
	}}); err != nil {
		t.Fatal(err)
	}
	r.ID = "next"
	if _, err := store.ReserveUsage(ctx, r); !errors.Is(err, domain.ErrImagesOnly) {
		t.Fatalf("unscoped reservation: %v", err)
	}
	// Reusing the id also verifies that the refused attempt wrote nothing.
	r.ImageOperation = true
	if _, err := store.ReserveUsage(ctx, r); err != nil {
		t.Fatal(err)
	}
}
