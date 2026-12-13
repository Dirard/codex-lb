package sqlite

// schemaV57 preserves existing access by default. It is not additive:
// older readers would serve a restricted key without checking its scope.
const schemaV57 = `
ALTER TABLE account_groups ADD COLUMN images_only INTEGER NOT NULL DEFAULT 0 CHECK(images_only IN (0,1));
ALTER TABLE api_keys ADD COLUMN images_only INTEGER NOT NULL DEFAULT 0 CHECK(images_only IN (0,1));
CREATE INDEX idx_usage_events_images
 ON usage_events(requested_at,api_key_id,request_kind,status,cost_microdollars,legacy_request_id)
 WHERE request_kind IN ('image_generation','image_edit');
`
