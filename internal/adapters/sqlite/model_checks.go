package sqlite

import (
	"context"
	"database/sql"
	"math"
	"time"

	"codex-lb/internal/domain"
)

// modelCheckInterval is how often an unchanged value is written again.
const modelCheckInterval = 10 * time.Minute

// RecordModelObservation stores one observation by itself; a turn stores its
// own with FinalizeResponse.
func (s *Store) RecordModelObservation(ctx context.Context, observation domain.ModelObservation) error {
	return s.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return recordModelObservationTx(ctx, tx, observation)
	})
}

// recordModelObservationTx keeps the observation unless its request was sent
// before the recorded one, it is of a former incarnation of the account, or it
// repeats a recent value (specs/substituted-model-routing.md R2).
func recordModelObservationTx(ctx context.Context, tx *sql.Tx, o domain.ModelObservation) error {
	if o.AccountID == "" || o.Model == "" || len(o.Model) > 256 || o.SentAt.IsZero() || math.IsNaN(o.TopP) || o.TopP < 0 || o.TopP > 1 {
		return ErrInvalid
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO account_model_checks(account_id,model,generation,top_p,observed_at,changed_at,full_at)
 SELECT id,?2,?3,?4,?5,?5,CASE WHEN ?4>=1 THEN ?5 END FROM accounts WHERE id=?1 AND generation=?3
 ON CONFLICT(account_id,model) DO UPDATE SET generation=excluded.generation,top_p=excluded.top_p,observed_at=excluded.observed_at,
 changed_at=CASE WHEN (top_p>=1)=(excluded.top_p>=1) THEN changed_at ELSE excluded.changed_at END,
 full_at=coalesce(excluded.full_at,full_at)
 WHERE excluded.observed_at>=observed_at AND (excluded.top_p<>top_p OR excluded.generation<>generation OR excluded.observed_at-observed_at>=?6)`,
		o.AccountID, o.Model, o.Generation, o.TopP, millis(o.SentAt), modelCheckInterval.Milliseconds())
	return err
}

// ModelChecks reads the latest observations of a model on every account, or of
// every model when model is empty.
func (s *Store) ModelChecks(ctx context.Context, model string) (domain.ModelChecks, error) {
	return listModelChecks(ctx, s.readDB, model)
}

func listModelChecks(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, model string) (domain.ModelChecks, error) {
	rows, err := db.QueryContext(ctx, `SELECT account_id,model,generation,top_p,observed_at,changed_at,full_at
 FROM account_model_checks WHERE ?1='' OR model=?1 ORDER BY account_id,model`, model)
	if err != nil {
		return nil, err
	}
	var checks domain.ModelChecks
	for rows.Next() {
		var check domain.ModelCheck
		var sent, changed int64
		var full sql.NullInt64
		if err := rows.Scan(&check.AccountID, &check.Model, &check.Generation, &check.TopP, &sent, &changed, &full); err != nil {
			rows.Close()
			return nil, err
		}
		check.SentAt, check.ChangedAt, check.FullAt = fromMillis(sent), fromMillis(changed), optionalTime(full)
		checks = append(checks, check)
	}
	return checks, closeRows(rows)
}
