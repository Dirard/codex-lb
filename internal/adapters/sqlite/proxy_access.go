package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"codex-lb/internal/domain"
)

// checkGeneralKey checks effective permissions for operations outside the
// usage ledger. Pass the writer transaction when creating a job or secret.
func checkGeneralKey(ctx context.Context, q rowQueryer, keyID string, now time.Time) error {
	scope, err := loadKeyServingScope(ctx, q, keyID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !scope.usable(now) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if scope.imagesOnly {
		return domain.ErrImagesOnly
	}
	return nil
}
