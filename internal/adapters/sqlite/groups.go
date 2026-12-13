package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"codex-lb/internal/domain"
)

func validateRules(rules []domain.LimitRule) error { return domain.ValidateLimitRules(rules) }

func (s *Store) SaveGroup(ctx context.Context, g domain.AccountGroup, now time.Time) error {
	return s.saveGroup(ctx, g, now, false, nil)
}

// UpdateGroup applies a dashboard edit to an existing group. An omitted
// restriction keeps the value current when the writer acquires the lock.
func (s *Store) UpdateGroup(ctx context.Context, g domain.AccountGroup, imagesOnly *bool, now time.Time) error {
	return s.saveGroup(ctx, g, now, true, imagesOnly)
}

func (s *Store) saveGroup(ctx context.Context, g domain.AccountGroup, now time.Time, updateOnly bool, imagesOnly *bool) error {
	g.Name = strings.TrimSpace(g.Name)
	if g.ID == "" || g.Name == "" || len(g.Name) > 128 || now.IsZero() {
		return fmt.Errorf("group: %w", ErrInvalid)
	}
	if err := validateRules(g.Limits); err != nil {
		return err
	}
	seenAccounts := make(map[string]bool, len(g.AccountIDs))
	for _, id := range g.AccountIDs {
		if id == "" || seenAccounts[id] {
			return fmt.Errorf("group account ids: %w", ErrInvalid)
		}
		seenAccounts[id] = true
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = now
	}
	return s.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, id := range g.AccountIDs {
			var exists int
			if err := tx.QueryRowContext(ctx, "SELECT 1 FROM accounts WHERE id=? AND NOT(status='deactivated' AND deactivation_reason='deleted')", id).Scan(&exists); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("unknown group account %q: %w", id, ErrInvalid)
				}
				return err
			}
		}
		if updateOnly {
			result, err := tx.ExecContext(ctx, `UPDATE account_groups SET name=?,images_only=coalesce(?,images_only) WHERE id=?`,
				g.Name, imagesOnly, g.ID)
			if err != nil {
				return fmt.Errorf("update group: %w", err)
			}
			if n, err := result.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				return ErrNotFound
			}
		} else {
			_, err := tx.ExecContext(ctx, `INSERT INTO account_groups(id,name,created_at,images_only) VALUES(?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,images_only=excluded.images_only`,
				g.ID, g.Name, millis(g.CreatedAt), boolInt(g.ImagesOnly))
			if err != nil {
				return fmt.Errorf("save group: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM account_group_accounts WHERE group_id=?", g.ID); err != nil {
			return err
		}
		for _, id := range g.AccountIDs {
			if _, err := tx.ExecContext(ctx, "INSERT INTO account_group_accounts(group_id,account_id) VALUES(?,?)", g.ID, id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM group_limits WHERE group_id=?", g.ID); err != nil {
			return err
		}
		for _, rule := range g.Limits {
			if _, err := tx.ExecContext(ctx, `INSERT INTO group_limits(group_id,limit_type,limit_window,model_filter,max_value)
 VALUES(?,?,?,?,?)`, g.ID, rule.Type, rule.Window, modelFilter(rule.ModelFilter), rule.MaxValue); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, "SELECT id FROM api_keys WHERE group_id=? ORDER BY id", g.ID)
		if err != nil {
			return err
		}
		var keyIDs []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			keyIDs = append(keyIDs, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range keyIDs {
			// A key's own limits stay below the new group rules (R14).
			own, err := ownLimits(ctx, tx, id)
			if err != nil {
				return err
			}
			if err := syncKeyLimitsTx(ctx, tx, id, domain.EffectiveKeyRules(g.Limits, own), now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) GetGroup(ctx context.Context, id string) (domain.AccountGroup, error) {
	g := domain.AccountGroup{ID: id, AccountIDs: []string{}, Limits: []domain.LimitRule{}}
	var created int64
	err := s.readDB.QueryRowContext(ctx, `SELECT name,created_at,images_only,
 (SELECT count(*) FROM api_keys k WHERE `+keysOfGroupCondition+`) FROM account_groups WHERE id=?`, id, id, id).
		Scan(&g.Name, &created, &g.ImagesOnly, &g.KeyCount)
	if errors.Is(err, sql.ErrNoRows) {
		return g, ErrNotFound
	}
	if err != nil {
		return g, err
	}
	g.CreatedAt = fromMillis(created)
	rows, err := s.readDB.QueryContext(ctx, "SELECT account_id FROM account_group_accounts WHERE group_id=? ORDER BY account_id", id)
	if err != nil {
		return g, err
	}
	for rows.Next() {
		var accountID string
		if err := rows.Scan(&accountID); err != nil {
			rows.Close()
			return g, err
		}
		g.AccountIDs = append(g.AccountIDs, accountID)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return g, err
	}
	rows, err = s.readDB.QueryContext(ctx, `SELECT limit_type,limit_window,model_filter,max_value FROM group_limits
 WHERE group_id=? ORDER BY limit_type,limit_window,model_filter`, id)
	if err != nil {
		return g, err
	}
	defer rows.Close()
	for rows.Next() {
		var rule domain.LimitRule
		var model string
		if err := rows.Scan(&rule.Type, &rule.Window, &model, &rule.MaxValue); err != nil {
			return g, err
		}
		rule.ModelFilter = optionalModel(model)
		g.Limits = append(g.Limits, rule)
	}
	return g, rows.Err()
}

func (s *Store) ListGroups(ctx context.Context) ([]domain.AccountGroup, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT id FROM account_groups ORDER BY name,id")
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	groups := make([]domain.AccountGroup, 0, len(ids))
	for _, id := range ids {
		g, err := s.GetGroup(ctx, id)
		if err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	return groups, nil
}

func (s *Store) DeleteGroup(ctx context.Context, id string) error {
	res, err := s.exec(ctx, `DELETE FROM account_groups WHERE id=?
 AND NOT EXISTS(SELECT 1 FROM api_keys WHERE group_id=?)`, id, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var exists int
	if err := s.readDB.QueryRowContext(ctx, "SELECT 1 FROM account_groups WHERE id=?", id).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	return ErrConflict
}

// ResetGroupUsage starts new limit windows for all current, non-deleted member
// keys in one transaction. Historical usage and provider quotas are untouched.
func (s *Store) ResetGroupUsage(ctx context.Context, id string, now time.Time) error {
	if id == "" || now.IsZero() {
		return ErrInvalid
	}
	return s.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM account_groups WHERE id=?", id).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		// A group's keys include their forks.
		rows, err := tx.QueryContext(ctx, `SELECT k.id FROM api_keys k WHERE `+keysOfGroupCondition+` AND k.deleted_at IS NULL
 AND k.id NOT IN (?,?) ORDER BY k.id`, id, id, domain.LocalProxyKeyID, domain.WarmupKeyID)
		if err != nil {
			return err
		}
		var keyIDs []string
		for rows.Next() {
			var keyID string
			if err := rows.Scan(&keyID); err != nil {
				rows.Close()
				return err
			}
			keyIDs = append(keyIDs, keyID)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, keyID := range keyIDs {
			if err := resetAPIKeyUsageTx(ctx, tx, keyID, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func modelFilter(model *string) string {
	if model == nil {
		return ""
	}
	return *model
}
func optionalModel(model string) *string {
	if model == "" {
		return nil
	}
	return &model
}
