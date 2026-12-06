-- +goose Up
-- Every refresh token a session has issued stays recognisable, as a hash, until
-- the session ends, so a superseded token is told apart from garbage and its
-- reuse is detected however many rotations ago it was replaced.
--
-- sessions.token_hash is the current token. sessions.previous_token_hash now
-- names the token that was presented to obtain the current one; a token
-- retired without ever being delivered is superseded but never "previous".
-- superseded_refresh_tokens.superseded_at, not sessions.rotated_at, carries the
-- grace-window clock. Rows cascade with their session, so logout, session
-- deletion, password reset, account deletion, and expiry cleanup remove them.
CREATE TABLE IF NOT EXISTS superseded_refresh_tokens (
    token_hash TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    superseded_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_superseded_refresh_tokens_session_id
ON superseded_refresh_tokens(session_id);

INSERT INTO superseded_refresh_tokens (token_hash, session_id, superseded_at)
SELECT previous_token_hash, id, rotated_at
FROM sessions
WHERE previous_token_hash IS NOT NULL AND rotated_at IS NOT NULL;

ALTER TABLE sessions DROP COLUMN rotated_at;

-- +goose Down
ALTER TABLE sessions ADD COLUMN rotated_at TIMESTAMPTZ(0) NULL;

UPDATE sessions
SET rotated_at = (
    SELECT superseded_at
    FROM superseded_refresh_tokens
    WHERE superseded_refresh_tokens.token_hash = sessions.previous_token_hash
)
WHERE previous_token_hash IS NOT NULL;

DROP INDEX IF EXISTS idx_superseded_refresh_tokens_session_id;
DROP TABLE IF EXISTS superseded_refresh_tokens;
