-- +goose Up
-- Browser-bound login attempts for cross-device magic-link handoff.

CREATE TABLE IF NOT EXISTS login_attempts (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    email TEXT NOT NULL,
    secret_hash TEXT UNIQUE NOT NULL,
    magic_token_hash TEXT UNIQUE NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    expires_at TIMESTAMP NOT NULL,
    approved_at TIMESTAMP NULL,
    completed_at TIMESTAMP NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    CHECK (status IN ('pending', 'approved', 'completed', 'expired'))
);

CREATE INDEX IF NOT EXISTS idx_login_attempts_user_id ON login_attempts(user_id);
CREATE INDEX IF NOT EXISTS idx_login_attempts_secret_hash ON login_attempts(secret_hash);
CREATE INDEX IF NOT EXISTS idx_login_attempts_magic_token_hash ON login_attempts(magic_token_hash);
CREATE INDEX IF NOT EXISTS idx_login_attempts_status_expires_at ON login_attempts(status, expires_at);

-- +goose Down
DROP INDEX IF EXISTS idx_login_attempts_status_expires_at;
DROP INDEX IF EXISTS idx_login_attempts_magic_token_hash;
DROP INDEX IF EXISTS idx_login_attempts_secret_hash;
DROP INDEX IF EXISTS idx_login_attempts_user_id;
DROP TABLE IF EXISTS login_attempts;
