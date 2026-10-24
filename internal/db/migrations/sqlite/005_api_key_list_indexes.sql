-- +goose Up
CREATE INDEX IF NOT EXISTS idx_api_keys_user_created
    ON api_keys(user_id, created_at DESC, id);
CREATE INDEX IF NOT EXISTS idx_api_keys_user_status_created
    ON api_keys(user_id, status, created_at DESC, id);
CREATE INDEX IF NOT EXISTS idx_api_keys_user_name
    ON api_keys(user_id, name COLLATE NOCASE, id);
CREATE INDEX IF NOT EXISTS idx_api_keys_user_last_used
    ON api_keys(user_id, last_used_at, id);
CREATE INDEX IF NOT EXISTS idx_api_keys_user_expires
    ON api_keys(user_id, expires_at, id);

-- +goose Down
DROP INDEX IF EXISTS idx_api_keys_user_expires;
DROP INDEX IF EXISTS idx_api_keys_user_last_used;
DROP INDEX IF EXISTS idx_api_keys_user_name;
DROP INDEX IF EXISTS idx_api_keys_user_status_created;
DROP INDEX IF EXISTS idx_api_keys_user_created;
