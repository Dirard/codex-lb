package sqlite

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"codex-lb/internal/domain"
)

// A key's own setting and its current group's restriction are read together.
// A fork stores no group and takes the parent's restriction when we read it.
const keyImagesOnlyColumn = `images_only OR EXISTS(
 SELECT 1 FROM account_groups g WHERE g.id=api_keys.group_id AND g.images_only=1)`

const keyColumns = `id,name,key_hash,key_prefix,group_id,allowed_models,apply_to_codex_model,
 enforced_model,allowed_reasoning_efforts,enforced_reasoning_effort,enforced_service_tier,
 traffic_class,transport_policy_override,usage_sections,account_assignment_scope_enabled,
 source_assignment_scope_enabled,expires_at,is_active,created_at,last_used_at,
 request_pool_rpm,request_pool_max_wait_seconds,parent_key_id,fork_created_by,fork_updated_by,fork_updated_at,
 ` + groupAdminColumn + `,images_only,` + keyImagesOnlyColumn

func encodeList(values []string) (any, error) {
	if values == nil {
		return nil, nil
	}
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if v == "" || seen[v] {
			return nil, fmt.Errorf("duplicate or empty list item: %w", ErrInvalid)
		}
		seen[v] = true
	}
	b, err := json.Marshal(values)
	return string(b), err
}

func decodeList(raw sql.NullString) ([]string, error) {
	if !raw.Valid {
		return nil, nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw.String), &values); err != nil {
		return nil, err
	}
	return values, nil
}

func nullableString(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func optionalString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func scanKey(row scanner) (domain.APIKey, error) {
	var k domain.APIKey
	var group, allowed, enforcedModel, efforts, enforcedEffort, tier, transport, parent, createdBy, updatedBy sql.NullString
	var expires, lastUsed, poolRPM, poolWait, updatedAt sql.NullInt64
	var created int64
	err := row.Scan(&k.ID, &k.Name, &k.KeyHash, &k.KeyPrefix, &group, &allowed,
		&k.ApplyToCodexModel, &enforcedModel, &efforts, &enforcedEffort, &tier,
		&k.TrafficClass, &transport, &k.UsageSections, &k.AccountAssignmentScopeEnabled,
		&k.SourceAssignmentScopeEnabled, &expires, &k.IsActive, &created, &lastUsed,
		&poolRPM, &poolWait, &parent, &createdBy, &updatedBy, &updatedAt, &k.GroupAdmin,
		&k.ImagesOnly, &k.EffectiveImagesOnly)
	if err != nil {
		return k, err
	}
	if poolRPM.Valid {
		k.RequestPool = &domain.RequestPool{RequestsPerMinute: int(poolRPM.Int64), MaxWaitSeconds: int(poolWait.Int64)}
	}
	if parent.Valid {
		k.Fork = &domain.KeyFork{ParentID: parent.String, CreatedBy: domain.KeyActor(createdBy.String),
			UpdatedBy: domain.KeyActor(updatedBy.String), UpdatedAt: fromMillis(updatedAt.Int64)}
	}
	k.GroupID = optionalString(group)
	k.AllowedModels, err = decodeList(allowed)
	if err != nil {
		return k, err
	}
	k.AllowedReasoningEfforts, err = decodeList(efforts)
	if err != nil {
		return k, err
	}
	k.EnforcedModel = optionalString(enforcedModel)
	k.EnforcedReasoningEffort = optionalString(enforcedEffort)
	k.EnforcedServiceTier = optionalString(tier)
	k.TransportPolicyOverride = optionalString(transport)
	k.ExpiresAt = optionalTime(expires)
	k.CreatedAt = fromMillis(created)
	k.LastUsedAt = optionalTime(lastUsed)
	return k, nil
}

func (s *Store) SaveAPIKey(ctx context.Context, k domain.APIKey, now time.Time) error {
	return s.saveAPIKey(ctx, k, now, nil)
}

// UpdateAPIKey commits a dashboard edit or rotation only while the access
// settings read before decoding the request still apply. In particular a
// rename cannot restore an old secret, group or image restriction.
func (s *Store) UpdateAPIKey(ctx context.Context, prior, k domain.APIKey, now time.Time) error {
	if prior.ID != k.ID {
		return ErrInvalid
	}
	return s.saveAPIKey(ctx, k, now, func(ctx context.Context, tx *sql.Tx) error {
		var matches bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM api_keys
 WHERE id=? AND deleted_at IS NULL AND key_hash=? AND group_id IS ? AND images_only=? AND is_active=?
 AND `+groupAdminColumn+`=?)`, prior.ID, prior.KeyHash, nullableString(prior.GroupID), boolInt(prior.ImagesOnly),
			boolInt(prior.IsActive), boolInt(prior.GroupAdmin)).Scan(&matches)
		if err != nil {
			return err
		}
		if !matches {
			return ErrConflict
		}
		return nil
	})
}

// CreateGroupKey checks the actor again after the upload and writer queue,
// before any new credential can be persisted.
func (s *Store) CreateGroupKey(ctx context.Context, admin, k domain.APIKey, now time.Time) error {
	if !admin.IsGroupAdmin() || k.GroupID == nil || *k.GroupID != *admin.GroupID {
		return domain.ErrGroupAdminRequired
	}
	if k.GroupAdmin || k.ImagesOnly || k.Fork != nil {
		return domain.ErrKeyProtected
	}
	return s.saveAPIKey(ctx, k, now, func(ctx context.Context, tx *sql.Tx) error {
		if err := requireGroupAdminTx(ctx, tx, admin); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM api_keys WHERE id=?)", k.ID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrConflict
		}
		return nil
	})
}

// SaveGroupKey is a group administrator's write of an existing key of its
// group (specs/group-admin-keys.md R10). In the write transaction the key
// must still be a plain key of groupID, or the write answers
// domain.ErrKeyNotInGroup or domain.ErrKeyProtected. Its settings must also
// still be prior's, the stored copy the change was applied to, or the write
// answers ErrConflict. A stale copy therefore never undoes a concurrent
// administrator change such as a move, the group-admin flag or a new secret.
func (s *Store) SaveGroupKey(ctx context.Context, admin, prior, k domain.APIKey, now time.Time) error {
	if !admin.IsGroupAdmin() {
		return domain.ErrGroupAdminRequired
	}
	if k.ID == "" || k.ID != prior.ID || k.GroupID == nil || *k.GroupID != *admin.GroupID {
		return domain.ErrKeyNotInGroup
	}
	if k.GroupAdmin || k.ImagesOnly != prior.ImagesOnly {
		return domain.ErrKeyProtected
	}
	return s.saveAPIKey(ctx, k, now, func(ctx context.Context, tx *sql.Tx) error {
		if err := requireGroupAdminTx(ctx, tx, admin); err != nil {
			return err
		}
		current, err := editableGroupKeyTx(ctx, tx, *admin.GroupID, k.ID)
		if err != nil {
			return err
		}
		if current.AssignedAccountIDs, err = keyAssignments(ctx, tx, "api_key_accounts", k.ID); err != nil {
			return err
		}
		if current.AssignedSourceIDs, err = keyAssignments(ctx, tx, "api_key_sources", k.ID); err != nil {
			return err
		}
		if current.LimitOverrides, err = ownLimits(ctx, tx, k.ID); err != nil {
			return err
		}
		if !sameKeySettings(current, prior) {
			return ErrConflict
		}
		return nil
	})
}

// DeleteGroupKey is a group administrator's delete (R9, R10): in one write
// transaction the key must still be a plain key of groupID; it then goes
// with its forks, as DeleteAPIKey.
func (s *Store) DeleteGroupKey(ctx context.Context, admin domain.APIKey, id string) error {
	if !admin.IsGroupAdmin() {
		return domain.ErrGroupAdminRequired
	}
	if id == "" || domain.IsInternalKey(id) {
		return domain.ErrKeyNotInGroup
	}
	deletedAt := time.Now().UTC().UnixMilli()
	return s.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := requireGroupAdminTx(ctx, tx, admin); err != nil {
			return err
		}
		if _, err := editableGroupKeyTx(ctx, tx, *admin.GroupID, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE api_keys SET is_active=0,deleted_at=?
 WHERE (id=? OR parent_key_id=?) AND deleted_at IS NULL`, deletedAt, id, id)
		return err
	})
}

// editableGroupKeyTx reads a key in the write transaction and checks that a
// group administrator of groupID may change it (R10): a non-deleted key of
// the group that is neither a fork nor a group administrator.
func editableGroupKeyTx(ctx context.Context, tx *sql.Tx, groupID, id string) (domain.APIKey, error) {
	key, err := scanKey(tx.QueryRowContext(ctx, "SELECT "+keyColumns+" FROM api_keys WHERE id=? AND deleted_at IS NULL", id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.APIKey{}, domain.ErrKeyNotInGroup
	}
	if err != nil {
		return domain.APIKey{}, err
	}
	if key.Fork != nil {
		var parentGroup sql.NullString
		err := tx.QueryRowContext(ctx, "SELECT group_id FROM api_keys WHERE id=? AND deleted_at IS NULL", key.Fork.ParentID).Scan(&parentGroup)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return domain.APIKey{}, err
		}
		if parentGroup.Valid && parentGroup.String == groupID {
			return domain.APIKey{}, domain.ErrKeyProtected
		}
		return domain.APIKey{}, domain.ErrKeyNotInGroup
	}
	if key.GroupID == nil || *key.GroupID != groupID {
		return domain.APIKey{}, domain.ErrKeyNotInGroup
	}
	if key.GroupAdmin {
		return domain.APIKey{}, domain.ErrKeyProtected
	}
	return key, nil
}

// sameKeySettings compares two stored copies of a key as an editor writes
// them back: every setting, the secret, the group role, the assignments and
// the own limits, but not the last use or the limit counters, which serving
// changes all the time.
func sameKeySettings(a, b domain.APIKey) bool {
	a.LastUsedAt, b.LastUsedAt = nil, nil
	a.Limits, b.Limits = nil, nil
	return reflect.DeepEqual(a, b)
}

// saveAPIKey validates and upserts a key; precondition, when set, runs first
// in the write transaction and refuses the write with its error.
func (s *Store) saveAPIKey(ctx context.Context, k domain.APIKey, now time.Time, precondition func(context.Context, *sql.Tx) error) error {
	if domain.IsInternalKey(k.ID) {
		return ErrInvalid
	}
	k.Name = strings.TrimSpace(k.Name)
	hash, hashErr := hex.DecodeString(k.KeyHash)
	if k.ID == "" || k.Name == "" || len(k.Name) > 128 || len(hash) != 32 || hashErr != nil ||
		k.KeyPrefix == "" || now.IsZero() || (k.GroupID != nil && *k.GroupID == "") ||
		(k.AllowedReasoningEfforts != nil && k.EnforcedReasoningEffort != nil) {
		return fmt.Errorf("API key: %w", ErrInvalid)
	}
	if k.TrafficClass == "" {
		k.TrafficClass = "foreground"
	}
	allowed, err := encodeList(k.AllowedModels)
	if err != nil {
		return err
	}
	efforts, err := encodeList(k.AllowedReasoningEfforts)
	if err != nil {
		return err
	}
	if err := validateRules(k.Limits); err != nil {
		return err
	}
	if err := validateRules(k.LimitOverrides); err != nil {
		return err
	}
	var poolRPM, poolWait any
	if k.RequestPool != nil {
		if err := k.RequestPool.Validate(); err != nil {
			return err
		}
		poolRPM, poolWait = k.RequestPool.RequestsPerMinute, k.RequestPool.MaxWaitSeconds
	}
	if k.CreatedAt.IsZero() {
		k.CreatedAt = now
	}
	var parentID, forkCreatedBy, forkUpdatedBy, forkUpdatedAt any
	if k.Fork != nil {
		if k.Fork.ParentID == "" || k.Fork.ParentID == k.ID || !validActor(k.Fork.CreatedBy) || !validActor(k.Fork.UpdatedBy) {
			return fmt.Errorf("API key fork: %w", ErrInvalid)
		}
		// A fork's scope and inherited settings are its parent's, read with it.
		k.GroupID, k.AccountAssignmentScopeEnabled, k.SourceAssignmentScopeEnabled = nil, false, false
		k.AssignedAccountIDs, k.AssignedSourceIDs = nil, nil
		k.TrafficClass, k.TransportPolicyOverride, k.UsageSections = "foreground", nil, ""
		parentID, forkCreatedBy, forkUpdatedBy, forkUpdatedAt = k.Fork.ParentID, string(k.Fork.CreatedBy), string(k.Fork.UpdatedBy), millis(now)
	}
	// Only a grouped key that is not a fork administers its group or has own
	// limits (specs/group-admin-keys.md R1, R13).
	if k.GroupAdmin && !k.CanAdministerGroup() {
		return domain.ErrInvalidGroupAdmin
	}
	if len(k.LimitOverrides) != 0 && k.GroupID == nil {
		return domain.ErrOwnLimitsUngrouped
	}
	// The role is stored with the group it was granted for (schemaV56).
	var groupAdminGroup any
	if k.GroupAdmin {
		groupAdminGroup = *k.GroupID
	}
	return s.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if precondition != nil {
			if err := precondition(ctx, tx); err != nil {
				return err
			}
		}
		var priorGroup, priorParent sql.NullString
		var priorImagesOnly, rotating bool
		err := tx.QueryRowContext(ctx, `SELECT group_id,parent_key_id,images_only,key_hash<>?
 FROM api_keys WHERE id=? AND deleted_at IS NULL`, k.KeyHash, k.ID).Scan(&priorGroup, &priorParent, &priorImagesOnly, &rotating)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		inserting := errors.Is(err, sql.ErrNoRows)
		// Neither a rotation nor an owner's fork edit can change the image
		// restriction, even with a copy read before an administrator's update.
		ownerEdit := k.Fork != nil && k.Fork.UpdatedBy == domain.KeyActorOwner
		if (rotating || ownerEdit) && priorImagesOnly != k.ImagesOnly {
			return ErrConflict
		}
		// The own rules stored for the key's unchanged group: a save may keep
		// them although the group was lowered below them since (R14).
		var priorOwn []domain.LimitRule
		sameGroup := !inserting && k.GroupID != nil && priorGroup.Valid && priorGroup.String == *k.GroupID
		if rotating && !sameGroup && (priorGroup.Valid || k.GroupID != nil) {
			return ErrConflict
		}
		if sameGroup {
			if priorOwn, err = ownLimits(ctx, tx, k.ID); err != nil {
				return err
			}
		}
		// No key changes its parent, becomes a fork or stops being one.
		if !inserting && (priorParent.Valid != (k.Fork != nil) || k.Fork != nil && priorParent.String != k.Fork.ParentID) {
			return fmt.Errorf("API key parent cannot change: %w", ErrInvalid)
		}
		if k.Fork != nil {
			if err := checkForkTx(ctx, tx, k, inserting); err != nil {
				return err
			}
		}
		if k.GroupID != nil {
			var exists int
			if err := tx.QueryRowContext(ctx, "SELECT 1 FROM account_groups WHERE id=?", *k.GroupID).Scan(&exists); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("unknown group: %w", ErrInvalid)
				}
				return err
			}
		}
		if err := validateAssignedAccounts(ctx, tx, k.AssignedAccountIDs, false); err != nil {
			return err
		}
		if err := validateAssignedAccounts(ctx, tx, k.AssignedSourceIDs, true); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO api_keys (
 id,name,key_hash,key_prefix,group_id,allowed_models,apply_to_codex_model,enforced_model,
 allowed_reasoning_efforts,enforced_reasoning_effort,enforced_service_tier,traffic_class,
 transport_policy_override,usage_sections,account_assignment_scope_enabled,
 source_assignment_scope_enabled,expires_at,is_active,created_at,last_used_at,
 request_pool_rpm,request_pool_max_wait_seconds,parent_key_id,fork_created_by,fork_updated_by,fork_updated_at,
 group_admin_group_id,images_only
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
 name=excluded.name,key_hash=excluded.key_hash,key_prefix=excluded.key_prefix,group_id=excluded.group_id,
 allowed_models=excluded.allowed_models,apply_to_codex_model=excluded.apply_to_codex_model,
 enforced_model=excluded.enforced_model,allowed_reasoning_efforts=excluded.allowed_reasoning_efforts,
 enforced_reasoning_effort=excluded.enforced_reasoning_effort,
 enforced_service_tier=excluded.enforced_service_tier,traffic_class=excluded.traffic_class,
 transport_policy_override=excluded.transport_policy_override,usage_sections=excluded.usage_sections,
 account_assignment_scope_enabled=excluded.account_assignment_scope_enabled,
 source_assignment_scope_enabled=excluded.source_assignment_scope_enabled,
 expires_at=excluded.expires_at,is_active=excluded.is_active,last_used_at=excluded.last_used_at,
 request_pool_rpm=excluded.request_pool_rpm,request_pool_max_wait_seconds=excluded.request_pool_max_wait_seconds,
 fork_updated_by=excluded.fork_updated_by,fork_updated_at=excluded.fork_updated_at,
 group_admin_group_id=excluded.group_admin_group_id,images_only=excluded.images_only
 WHERE api_keys.deleted_at IS NULL`, k.ID, k.Name, k.KeyHash, k.KeyPrefix, nullableString(k.GroupID),
			allowed, boolInt(k.ApplyToCodexModel), nullableString(k.EnforcedModel), efforts,
			nullableString(k.EnforcedReasoningEffort), nullableString(k.EnforcedServiceTier), k.TrafficClass,
			nullableString(k.TransportPolicyOverride), k.UsageSections,
			boolInt(k.AccountAssignmentScopeEnabled), boolInt(k.SourceAssignmentScopeEnabled),
			optionalMillis(k.ExpiresAt), boolInt(k.IsActive), millis(k.CreatedAt), optionalMillis(k.LastUsedAt),
			poolRPM, poolWait, parentID, forkCreatedBy, forkUpdatedBy, forkUpdatedAt, groupAdminGroup, boolInt(k.ImagesOnly))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrConflict
		}
		if err := replaceAssignments(ctx, tx, "api_key_accounts", k.ID, k.AssignedAccountIDs); err != nil {
			return err
		}
		if err := replaceAssignments(ctx, tx, "api_key_sources", k.ID, k.AssignedSourceIDs); err != nil {
			return err
		}
		if k.Fork == nil {
			if err := disableExceedingForksTx(ctx, tx, k, now); err != nil {
				return err
			}
		}
		if k.GroupID != nil {
			rules, err := groupRulesTx(ctx, tx, *k.GroupID)
			if err != nil {
				return err
			}
			// In the same group only a new or raised own rule meets the
			// ceiling; a new group checks every rule (R13, R14).
			check := domain.CheckOwnLimits(rules, k.LimitOverrides)
			if sameGroup {
				check = domain.CheckOwnLimitsChange(rules, priorOwn, k.LimitOverrides)
			}
			if check != nil {
				return check
			}
			if err := replaceOwnLimitsTx(ctx, tx, k.ID, *k.GroupID, k.LimitOverrides); err != nil {
				return err
			}
			return syncKeyLimitsTx(ctx, tx, k.ID, domain.EffectiveKeyRules(rules, k.LimitOverrides), now)
		}
		// Own limits are relative to a group; an ungrouped key has none.
		if err := replaceOwnLimitsTx(ctx, tx, k.ID, "", nil); err != nil {
			return err
		}
		if priorGroup.Valid { // Leaving a group keeps its last effective per-key limits.
			return nil
		}
		if k.Limits != nil {
			return syncKeyLimitsTx(ctx, tx, k.ID, k.Limits, now)
		}
		return nil
	})
}

func validateAssignedAccounts(ctx context.Context, tx *sql.Tx, ids []string, external bool) error {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			return fmt.Errorf("duplicate or empty account assignment: %w", ErrInvalid)
		}
		seen[id] = true
		var kind domain.AccountKind
		if err := tx.QueryRowContext(ctx, "SELECT kind FROM accounts WHERE id=? AND NOT(status='deactivated' AND deactivation_reason='deleted')", id).Scan(&kind); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("unknown assigned account %q: %w", id, ErrInvalid)
			}
			return err
		}
		if external && kind != domain.AccountExternal {
			return fmt.Errorf("assigned source %q is not external: %w", id, ErrInvalid)
		}
	}
	return nil
}

func replaceAssignments(ctx context.Context, tx *sql.Tx, table, keyID string, ids []string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE api_key_id=?", keyID); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+"(api_key_id,account_id) VALUES(?,?)", keyID, id); err != nil {
			return err
		}
	}
	return nil
}

// GetAPIKey returns the key as it serves; a fork carries its parent's state,
// expiry, scope and enforcement (domain.InheritFromParent).
func (s *Store) GetAPIKey(ctx context.Context, id string) (domain.APIKey, error) {
	k, err := s.storedKey(ctx, id)
	if err != nil || k.Fork == nil {
		return k, err
	}
	parent, err := s.storedKey(ctx, k.Fork.ParentID)
	if err != nil {
		return domain.APIKey{}, err
	}
	return domain.InheritFromParent(k, parent), nil
}

// GetStoredAPIKey returns the key's own settings and reports the effective
// image restriction separately, including a fork's parent and current group.
func (s *Store) GetStoredAPIKey(ctx context.Context, id string) (domain.APIKey, error) {
	k, err := s.storedKey(ctx, id)
	if err != nil || k.Fork == nil {
		return k, err
	}
	var parentImagesOnly bool
	if err := s.readDB.QueryRowContext(ctx, "SELECT name,"+keyImagesOnlyColumn+" FROM api_keys WHERE id=? AND deleted_at IS NULL",
		k.Fork.ParentID).Scan(&k.Fork.ParentName, &parentImagesOnly); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.APIKey{}, ErrNotFound
		}
		return domain.APIKey{}, err
	}
	k.EffectiveImagesOnly = k.ImagesOnly || parentImagesOnly
	return k, nil
}

func (s *Store) storedKey(ctx context.Context, id string) (domain.APIKey, error) {
	k, err := scanKey(s.readDB.QueryRowContext(ctx, "SELECT "+keyColumns+" FROM api_keys WHERE id=? AND deleted_at IS NULL", id))
	if errors.Is(err, sql.ErrNoRows) {
		return k, ErrNotFound
	}
	if err != nil {
		return k, err
	}
	k.AssignedAccountIDs, err = s.keyAssignments(ctx, "api_key_accounts", id)
	if err != nil {
		return k, err
	}
	k.AssignedSourceIDs, err = s.keyAssignments(ctx, "api_key_sources", id)
	if err != nil {
		return k, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT id,limit_type,limit_window,model_filter,max_value,current_value,reset_at
 FROM api_key_limits WHERE api_key_id=? AND is_active=1 ORDER BY limit_type,limit_window,model_filter`, id)
	if err != nil {
		return k, err
	}
	defer rows.Close()
	k.Limits = make([]domain.LimitRule, 0)
	for rows.Next() {
		var rule domain.LimitRule
		var model string
		var reset int64
		if err := rows.Scan(&rule.ID, &rule.Type, &rule.Window, &model, &rule.MaxValue, &rule.CurrentValue, &reset); err != nil {
			return k, err
		}
		rule.ModelFilter = optionalModel(model)
		rule.ResetAt = fromMillis(reset)
		k.Limits = append(k.Limits, rule)
	}
	if err := rows.Err(); err != nil {
		return k, err
	}
	k.LimitOverrides, err = ownLimits(ctx, s.readDB, id)
	return k, err
}

// queryer is a database or a transaction.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// ownLimits reads a grouped key's own rules (R13) in rule order: only those
// stored for the key's current group, so rules left behind by a move that
// did not clear them never apply to another group (R2).
func ownLimits(ctx context.Context, db queryer, keyID string) ([]domain.LimitRule, error) {
	rows, err := db.QueryContext(ctx, `SELECT o.limit_type,o.limit_window,o.model_filter,o.max_value
 FROM api_key_limit_overrides o JOIN api_keys k ON k.id=o.api_key_id AND k.group_id=o.group_id
 WHERE o.api_key_id=? ORDER BY o.limit_type,o.limit_window,o.model_filter`, keyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := make([]domain.LimitRule, 0)
	for rows.Next() {
		var rule domain.LimitRule
		var model string
		if err := rows.Scan(&rule.Type, &rule.Window, &model, &rule.MaxValue); err != nil {
			return nil, err
		}
		rule.ModelFilter = optionalModel(model)
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

// replaceOwnLimitsTx stores a key's own rules for groupID, replacing the
// previous ones; no rules clears them.
func replaceOwnLimitsTx(ctx context.Context, tx *sql.Tx, keyID, groupID string, rules []domain.LimitRule) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM api_key_limit_overrides WHERE api_key_id=?", keyID); err != nil {
		return err
	}
	for _, rule := range rules {
		if _, err := tx.ExecContext(ctx, `INSERT INTO api_key_limit_overrides(api_key_id,group_id,limit_type,limit_window,model_filter,max_value)
 VALUES(?,?,?,?,?,?)`, keyID, groupID, rule.Type, rule.Window, modelFilter(rule.ModelFilter), rule.MaxValue); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) keyAssignments(ctx context.Context, table, id string) ([]string, error) {
	return keyAssignments(ctx, s.readDB, table, id)
}

// keyAssignments reads a key's assigned accounts or sources in id order.
func keyAssignments(ctx context.Context, db queryer, table, id string) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT account_id FROM "+table+" WHERE api_key_id=? ORDER BY account_id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var accountID string
		if err := rows.Scan(&accountID); err != nil {
			return nil, err
		}
		ids = append(ids, accountID)
	}
	return ids, rows.Err()
}

func (s *Store) FindAPIKeyByHash(ctx context.Context, hash string) (domain.APIKey, error) {
	var id string
	err := s.readDB.QueryRowContext(ctx, "SELECT id FROM api_keys WHERE key_hash=? AND deleted_at IS NULL AND id NOT IN (?,?)", hash, domain.LocalProxyKeyID, domain.WarmupKeyID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.APIKey{}, ErrNotFound
	}
	if err != nil {
		return domain.APIKey{}, err
	}
	k, err := s.GetAPIKey(ctx, id)
	if err == nil && k.KeyHash != hash {
		return domain.APIKey{}, ErrNotFound // rotated between the two reads
	}
	return k, err
}

func (s *Store) ListAPIKeys(ctx context.Context) ([]domain.APIKey, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT id FROM api_keys WHERE deleted_at IS NULL AND id NOT IN (?,?) ORDER BY created_at,id", domain.LocalProxyKeyID, domain.WarmupKeyID)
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
	keys := make([]domain.APIKey, 0, len(ids))
	for _, id := range ids {
		k, err := s.GetAPIKey(ctx, id)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func (s *Store) DeleteAPIKey(ctx context.Context, id string) error {
	if domain.IsInternalKey(id) {
		return ErrInvalid
	}
	// A parent takes its forks with it.
	res, err := s.exec(ctx, `UPDATE api_keys SET is_active=0,deleted_at=?
 WHERE (id=? OR parent_key_id=?) AND deleted_at IS NULL`, time.Now().UTC().UnixMilli(), id, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ResetAPIKeyUsage starts new key limit windows; old reservations remain settleable
// against their original reset timestamp and cannot charge the new windows.
func (s *Store) ResetAPIKeyUsage(ctx context.Context, id string, now time.Time) error {
	if domain.IsInternalKey(id) {
		return ErrInvalid
	}
	if id == "" || now.IsZero() {
		return ErrInvalid
	}
	return s.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM api_keys WHERE id=? AND deleted_at IS NULL`, id).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		return resetAPIKeyUsageTx(ctx, tx, id, now)
	})
}

func (s *Store) EligibleAccounts(ctx context.Context, keyID string) ([]domain.Account, error) {
	return s.eligibleAccounts(ctx, keyID, false)
}

// QuotaCandidateAccounts retains quota-exceeded ChatGPT accounts for the
// proxy's credit-aware check. Other consumers keep the active-only contract.
func (s *Store) QuotaCandidateAccounts(ctx context.Context, keyID string) ([]domain.Account, error) {
	return s.eligibleAccounts(ctx, keyID, true)
}

func (s *Store) eligibleAccounts(ctx context.Context, keyID string, includeQuotaExceeded bool) ([]domain.Account, error) {
	scope, err := loadKeyServingScope(ctx, s.readDB, keyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !scope.active || (scope.expires.Valid && scope.expires.Int64 < time.Now().UTC().UnixMilli()) {
		return nil, ErrNoAccounts
	}
	// A fork's accounts are its parent's.
	group, accountScoped, sourceScoped, keyID := scope.group, scope.accountScoped, scope.sourceScoped, scope.scopeID
	statusGate := "a.status='active'"
	if includeQuotaExceeded {
		statusGate = "(a.status='active' OR (a.status='quota_exceeded' AND a.kind='chatgpt'))"
	}
	query := "SELECT " + accountColumns + " FROM accounts a WHERE " + statusGate + " AND a.requires_egress_decision=0 AND EXISTS(SELECT 1 FROM account_credentials c WHERE c.account_id=a.id)"
	args := make([]any, 0, 3)
	if group.Valid {
		query += " AND (a.kind!='chatgpt' OR EXISTS(SELECT 1 FROM account_group_accounts g WHERE g.group_id=? AND g.account_id=a.id))"
		args = append(args, group.String)
	}
	if accountScoped && !group.Valid {
		query += " AND EXISTS(SELECT 1 FROM api_key_accounts ka WHERE ka.api_key_id=? AND ka.account_id=a.id)"
		args = append(args, keyID)
	}
	if sourceScoped {
		query += " AND (a.kind='chatgpt' OR EXISTS(SELECT 1 FROM api_key_sources ks WHERE ks.api_key_id=? AND ks.account_id=a.id))"
		args = append(args, keyID)
	}
	query += " ORDER BY a.id"
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	accounts := make([]domain.Account, 0)
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, ErrNoAccounts
	}
	return accounts, nil
}

// ScopedAccountForOwner checks current authorization for a previously pinned
// account. Telemetry exhaustion is not an authorization failure for that owner.
func (s *Store) ScopedAccountForOwner(ctx context.Context, keyID, accountID string, now time.Time) (domain.Account, error) {
	var account domain.Account
	if keyID == "" || accountID == "" || now.IsZero() {
		return account, ErrNoAccounts
	}
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return account, err
	}
	defer tx.Rollback()
	scope, err := loadKeyServingScope(ctx, tx, keyID)
	if errors.Is(err, sql.ErrNoRows) {
		return account, ErrNoAccounts
	}
	if err != nil {
		return account, err
	}
	if !scope.usable(now) {
		return account, ErrNoAccounts
	}
	group, accountScoped, sourceScoped, keyID := scope.group, scope.accountScoped, scope.sourceScoped, scope.scopeID
	account, err = scanAccount(tx.QueryRowContext(ctx, "SELECT "+accountColumns+" FROM accounts WHERE id=?", accountID))
	if errors.Is(err, sql.ErrNoRows) {
		return account, ErrNoAccounts
	}
	if err != nil {
		return account, err
	}
	if account.RequiresEgressDecision || (account.Status != domain.AccountActive &&
		account.Status != domain.AccountRateLimited && account.Status != domain.AccountQuotaExceeded) {
		return domain.Account{}, ErrNoAccounts
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM account_credentials WHERE account_id=?", accountID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Account{}, ErrNoAccounts
		}
		return domain.Account{}, err
	}
	if group.Valid && account.Kind == domain.AccountChatGPT {
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM account_group_accounts
		 WHERE group_id=? AND account_id=?`, group.String, accountID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.Account{}, ErrNoAccounts
			}
			return domain.Account{}, err
		}
	} else if accountScoped && !group.Valid {
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM api_key_accounts
 WHERE api_key_id=? AND account_id=?`, keyID, accountID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.Account{}, ErrNoAccounts
			}
			return domain.Account{}, err
		}
	}
	if sourceScoped && account.Kind == domain.AccountExternal {
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM api_key_sources
 WHERE api_key_id=? AND account_id=?`, keyID, accountID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.Account{}, ErrNoAccounts
			}
			return domain.Account{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.Account{}, err
	}
	return account, nil
}
