-- +goose Up
-- Browser sessions now issue signed access tokens and keep a rotating refresh
-- token. token_hash holds the current refresh-token hash; the previous hash and
-- rotation time let a concurrent refresh inside the grace window succeed and a
-- later replay be detected. Opaque session_id cookies are no longer accepted,
-- so existing sessions end and their users sign in again. Deleting sessions
-- also removes their session-bound email challenges; no other data changes.
DELETE FROM sessions;

ALTER TABLE sessions ADD COLUMN previous_token_hash TEXT NULL;
ALTER TABLE sessions ADD COLUMN rotated_at TIMESTAMPTZ(0) NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_sessions_previous_token_hash
ON sessions(previous_token_hash);

-- +goose Down
DROP INDEX IF EXISTS idx_sessions_previous_token_hash;
ALTER TABLE sessions DROP COLUMN rotated_at;
ALTER TABLE sessions DROP COLUMN previous_token_hash;
