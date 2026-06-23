-- +goose Up
CREATE TABLE IF NOT EXISTS password_reset_grants (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    token_hash TEXT UNIQUE NOT NULL,
    expires_at TIMESTAMP NOT NULL,
    used_at TIMESTAMP NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_password_reset_grants_user_id
ON password_reset_grants(user_id);
CREATE INDEX IF NOT EXISTS idx_password_reset_grants_expires_at
ON password_reset_grants(expires_at);

-- +goose Down
DROP INDEX IF EXISTS idx_password_reset_grants_expires_at;
DROP INDEX IF EXISTS idx_password_reset_grants_user_id;
DROP TABLE IF EXISTS password_reset_grants;
