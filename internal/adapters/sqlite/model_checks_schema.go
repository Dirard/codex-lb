package sqlite

// schemaV59 stores which model the accounts get for a model name, and the
// option to avoid accounts that get a substitute. Additive: older code neither
// reads nor writes the table and the column, and adding a column with a
// constant default rewrites no table.
const schemaV59 = `
CREATE TABLE account_model_checks (
 account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
 model TEXT NOT NULL,
 generation INTEGER NOT NULL,
 top_p REAL NOT NULL,
 observed_at INTEGER NOT NULL,
 changed_at INTEGER NOT NULL,
 full_at INTEGER,
 PRIMARY KEY (account_id, model)
) WITHOUT ROWID;
ALTER TABLE runtime_settings ADD COLUMN avoid_substituted_models INTEGER NOT NULL DEFAULT 1 CHECK(avoid_substituted_models IN (0,1));
`
