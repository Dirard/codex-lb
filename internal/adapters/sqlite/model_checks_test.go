package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"codex-lb/internal/domain"
)

func modelCheckOf(t *testing.T, s *Store, account string) domain.ModelCheck {
	t.Helper()
	checks, err := s.ModelChecks(t.Context(), "gpt-6.3-astra")
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		if check.AccountID == account {
			return check
		}
	}
	return domain.ModelCheck{}
}

// Only a later request changes the record, a repeated value is rewritten at
// most every ten minutes, and the time of the change survives both
// (specs/substituted-model-routing.md R2).
func TestModelChecksKeepTheLatestAnswer(t *testing.T) {
	s, _ := testStore(t)
	saveTestAccount(t, s, "acct")
	at := func(minutes int) time.Time { return fixedTime.Add(time.Duration(minutes) * time.Minute) }
	record := func(minutes int, topP float64, generation int64) {
		t.Helper()
		if err := s.RecordModelObservation(t.Context(), domain.ModelObservation{AccountID: "acct", Generation: generation, Model: "gpt-6.3-astra", TopP: topP, SentAt: at(minutes)}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(topP float64, sent, changed int, full *int) {
		t.Helper()
		got := modelCheckOf(t, s, "acct")
		if got.TopP != topP || !got.SentAt.Equal(at(sent)) || !got.ChangedAt.Equal(at(changed)) ||
			(full == nil) != (got.FullAt == nil) || full != nil && !got.FullAt.Equal(at(*full)) {
			t.Fatalf("%+v, want %g sent at %d, changed at %d, full at %v", got, topP, sent, changed, full)
		}
	}
	full := func(minutes int) *int { return &minutes }
	record(0, 1, 0)
	want(1, 0, 0, full(0))
	record(5, 1, 0)
	want(1, 0, 0, full(0))
	record(10, 1, 0)
	want(1, 10, 0, full(10))
	record(12, 0.98, 0)
	want(0.98, 12, 12, full(10))
	record(11, 1, 0) // A long answer to an earlier request.
	want(0.98, 12, 12, full(10))
	record(60, 0.98, 0)
	want(0.98, 60, 12, full(10))
	record(70, 1, 7) // Of an incarnation that does not exist.
	want(0.98, 60, 12, full(10))
	if _, err := s.db.Exec(`UPDATE accounts SET generation=1 WHERE id='acct'`); err != nil {
		t.Fatal(err)
	}
	record(80, 1, 0) // Of the former incarnation.
	want(0.98, 60, 12, full(10))
	record(61, 0.98, 1)
	want(0.98, 61, 12, full(10))
	if got := modelCheckOf(t, s, "acct"); got.Generation != 1 {
		t.Fatalf("generation %d", got.Generation)
	}
	for name, observation := range map[string]domain.ModelObservation{
		"no model":   {AccountID: "acct", Generation: 1, TopP: 1, SentAt: at(90)},
		"no time":    {AccountID: "acct", Generation: 1, Model: "m", TopP: 1},
		"no account": {Model: "m", TopP: 1, SentAt: at(90)},
		"above one":  {AccountID: "acct", Generation: 1, Model: "m", TopP: 1.5, SentAt: at(90)},
	} {
		if err := s.RecordModelObservation(t.Context(), observation); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
}

// The observation is stored with the settlement and cannot undo it (R2).
func TestFinalizeResponseStoresTheObservationBesideTheSettlement(t *testing.T) {
	store, plan := finalizeFixture(t)
	good := plan("good")
	good.Observation = &domain.ModelObservation{AccountID: "acct", Model: "gpt-6.3-astra", TopP: 0.98, SentAt: fixedTime}
	if result, err := store.FinalizeResponse(t.Context(), good); err != nil || result.OutcomeErr != nil || result.ContinuationErr != nil {
		t.Fatalf("%+v %v", result, err)
	}
	if got := modelCheckOf(t, store, "acct"); got.TopP != 0.98 {
		t.Fatalf("%+v", got)
	}
	bad := plan("bad")
	bad.Observation = &domain.ModelObservation{AccountID: "acct", Model: "gpt-6.3-astra", TopP: 7, SentAt: fixedTime.Add(time.Hour)}
	if result, err := store.FinalizeResponse(t.Context(), bad); err != nil || result.OutcomeErr != nil || result.ContinuationErr != nil {
		t.Fatalf("%+v %v", result, err)
	}
	if reservation, err := store.GetReservation(t.Context(), "bad"); err != nil || reservation.Status != "finalized" {
		t.Fatalf("settlement: %+v %v", reservation, err)
	}
	if owner, err := store.GetContinuation(t.Context(), "key", "resp-bad", time.Now()); err != nil || owner.AccountID != "acct" {
		t.Fatalf("ownership: %+v %v", owner, err)
	}
	if got := modelCheckOf(t, store, "acct"); got.TopP != 0.98 {
		t.Fatalf("%+v", got)
	}
}

// Schema 59 keeps the settings of schema 58, turns the option on, and lets the
// previous version keep serving beside it.
func TestMigration59AddsModelChecksBesideAnOlderWriter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v58.sqlite")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "_synchronous=0"}).String())
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:58] {
		if _, err := db.ExecContext(ctx, migration); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`UPDATE runtime_settings SET prefer_earlier_reset_accounts=1,version=7 WHERE id=1`,
		`INSERT INTO accounts(id,kind,provider,email,status,created_at) VALUES('acct','chatgpt','openai','a@example.invalid','active',0)`,
		`INSERT INTO schema_compatibility(id,reader_floor) VALUES(1,57)`,
		fmt.Sprintf("PRAGMA application_id=%d", applicationID), "PRAGMA user_version=58",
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
	settings, err := s.LoadSettings(ctx)
	if err != nil || !settings.AvoidSubstitutedModels || !settings.PreferEarlierResetAccounts || settings.Version != 7 {
		t.Fatalf("settings %+v: %v", settings, err)
	}
	settings.AvoidSubstitutedModels = false
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	// The previous version saves its own columns only.
	if _, err := s.db.ExecContext(ctx, `UPDATE runtime_settings SET prohibit_fast_mode=1,version=version+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if settings, err = s.LoadSettings(ctx); err != nil || settings.AvoidSubstitutedModels || !settings.ProhibitFastMode {
		t.Fatalf("saved settings %+v: %v", settings, err)
	}
	if err := s.RecordModelObservation(ctx, domain.ModelObservation{AccountID: "acct", Model: "gpt-6.3-astra", TopP: 1, SentAt: fixedTime}); err != nil || modelCheckOf(t, s, "acct").TopP != 1 {
		t.Fatalf("observation: %v", err)
	}
}
