package sqlite

// schemaV56 adds group administrator keys and a grouped key's own limits
// (specs/group-admin-keys.md R1, R13). Additive: older code ignores the column
// and the table; it keeps syncing the plain group rules to every key.
//
// The role and the own rules name the group they were granted for. A key
// administers its group, and its own rules apply, only while that group is the
// key's current group_id. Older code that moves a key changes only group_id,
// so it voids both without knowing them (R2).
const schemaV56 = `
ALTER TABLE api_keys ADD COLUMN group_admin_group_id TEXT;
CREATE TABLE api_key_limit_overrides (
  api_key_id TEXT NOT NULL REFERENCES api_keys(id),
  group_id TEXT NOT NULL,
  limit_type TEXT NOT NULL,
  limit_window TEXT NOT NULL,
  model_filter TEXT NOT NULL DEFAULT '',
  max_value INTEGER NOT NULL CHECK(max_value > 0),
  PRIMARY KEY(api_key_id, limit_type, limit_window, model_filter)
) WITHOUT ROWID;
`

// groupAdminColumn is 1 when a key administers its current group: the group
// the role was granted for is still the key's group (R1, R2).
const groupAdminColumn = `coalesce(group_admin_group_id=group_id,0)`
