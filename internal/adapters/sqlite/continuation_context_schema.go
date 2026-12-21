package sqlite

// schemaV58 finds the oldest stored history without reading the many records
// that only bind a chat to its account, and tells retention which reservations
// those records still name without reading the histories.
const schemaV58 = `
CREATE INDEX idx_continuations_context ON continuations(created_at,response_id,key_id) WHERE context_encrypted IS NOT NULL;
CREATE INDEX idx_continuations_reservation ON continuations(reservation_rowid);
`
