package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"codex-lb/internal/domain"
)

// requireGroupAdminTx authorizes the same active credential and group in the
// write transaction. IsGroupAdmin includes current key and group restrictions.
func requireGroupAdminTx(ctx context.Context, tx *sql.Tx, admin domain.APIKey) error {
	current, err := scanKey(tx.QueryRowContext(ctx, "SELECT "+keyColumns+" FROM api_keys WHERE id=? AND deleted_at IS NULL", admin.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrGroupAdminRequired
	}
	if err != nil {
		return err
	}
	if !current.IsGroupAdmin() || *current.GroupID != *admin.GroupID || current.KeyHash != admin.KeyHash ||
		!current.IsActive || current.ExpiresAt != nil && !current.ExpiresAt.After(time.Now()) {
		return domain.ErrGroupAdminRequired
	}
	return nil
}

// GroupKeySettings reads the settings a group administrator edits for every
// non-deleted, non-internal key whose effective group is groupID, forks
// included, in two statements (specs/group-admin-keys.md R5): allowed models
// and efforts, the request pool and the own limits, keyed by key id. Image
// restrictions are read-only for a group administrator.
func (s *Store) GroupKeySettings(ctx context.Context, groupID string) (map[string]domain.APIKey, error) {
	settings := map[string]domain.APIKey{}
	err := s.readSnapshot(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT k.id,k.allowed_models,k.allowed_reasoning_efforts,
 k.request_pool_rpm,k.request_pool_max_wait_seconds,k.images_only,`+effectiveImagesOnlyColumn+`
 FROM api_keys k LEFT JOIN api_keys p ON p.id=k.parent_key_id AND p.deleted_at IS NULL
 JOIN account_groups g ON g.id=`+effectiveGroupColumn+`
 WHERE k.deleted_at IS NULL AND k.id NOT IN (?,?) AND `+keysOfGroupCondition,
			domain.LocalProxyKeyID, domain.WarmupKeyID, groupID, groupID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var key domain.APIKey
			var models, efforts sql.NullString
			var rpm, wait sql.NullInt64
			if err := rows.Scan(&key.ID, &models, &efforts, &rpm, &wait, &key.ImagesOnly, &key.EffectiveImagesOnly); err != nil {
				rows.Close()
				return err
			}
			if key.AllowedModels, err = decodeList(models); err != nil {
				rows.Close()
				return err
			}
			if key.AllowedReasoningEfforts, err = decodeList(efforts); err != nil {
				rows.Close()
				return err
			}
			if rpm.Valid {
				key.RequestPool = &domain.RequestPool{RequestsPerMinute: int(rpm.Int64), MaxWaitSeconds: int(wait.Int64)}
			}
			key.LimitOverrides = []domain.LimitRule{}
			settings[key.ID] = key
		}
		if err := closeRows(rows); err != nil {
			return err
		}
		rows, err = tx.QueryContext(ctx, `SELECT o.api_key_id,o.limit_type,o.limit_window,o.model_filter,o.max_value
 FROM api_key_limit_overrides o JOIN api_keys k ON k.id=o.api_key_id AND k.group_id=o.group_id
 WHERE k.deleted_at IS NULL AND k.group_id=? ORDER BY o.api_key_id,o.limit_type,o.limit_window,o.model_filter`, groupID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var keyID, model string
			var rule domain.LimitRule
			if err := rows.Scan(&keyID, &rule.Type, &rule.Window, &model, &rule.MaxValue); err != nil {
				rows.Close()
				return err
			}
			rule.ModelFilter = optionalModel(model)
			if key, ok := settings[keyID]; ok {
				key.LimitOverrides = append(key.LimitOverrides, rule)
				settings[keyID] = key
			}
		}
		return closeRows(rows)
	})
	return settings, err
}
