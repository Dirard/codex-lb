package sqlite

// schemaV56 adds group administrator keys and a grouped key's own limits
// (specs/group-admin-keys.md R1, R13). Additive: older code ignores the column
// and the table; it keeps syncing the plain group rules to every key.
const schemaV56 = `
ALTER TABLE api_keys ADD COLUMN group_admin INTEGER NOT NULL DEFAULT 0 CHECK(group_admin IN (0,1));
CREATE TABLE api_key_limit_overrides (
  api_key_id TEXT NOT NULL REFERENCES api_keys(id),
  limit_type TEXT NOT NULL,
  limit_window TEXT NOT NULL,
  model_filter TEXT NOT NULL DEFAULT '',
  max_value INTEGER NOT NULL CHECK(max_value > 0),
  PRIMARY KEY(api_key_id, limit_type, limit_window, model_filter)
) WITHOUT ROWID;
`
