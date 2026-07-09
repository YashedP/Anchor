-- +goose Up
-- Canonical email identifiers, singleton recovery tokens, and shared rate limits.

DELETE FROM user_emails
WHERE NOT EXISTS (
    SELECT 1
    FROM users
    WHERE users.id = user_emails.user_id
      AND users.primary_email = user_emails.email
);

INSERT INTO user_emails (id, user_id, email, created_at, updated_at)
SELECT 'primary:' || users.id, users.id, users.primary_email, users.created_at, users.created_at
FROM users
WHERE NOT EXISTS (
    SELECT 1 FROM user_emails WHERE user_emails.user_id = users.id
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_user_emails_user_id_unique
ON user_emails(user_id);

UPDATE tokens
SET used_at = created_at
WHERE used_at IS NULL
  AND id NOT IN (
      SELECT id
      FROM (
          SELECT id,
                 ROW_NUMBER() OVER (
                     PARTITION BY user_id, type
                     ORDER BY created_at DESC, id DESC
                 ) AS row_number
          FROM tokens
          WHERE used_at IS NULL
      ) ranked
      WHERE row_number = 1
  );

CREATE UNIQUE INDEX IF NOT EXISTS idx_tokens_active_user_type
ON tokens(user_id, type)
WHERE used_at IS NULL;

CREATE TABLE IF NOT EXISTS rate_limit_keys (
    key_hash TEXT PRIMARY KEY,
    updated_at_unix INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS rate_limit_events (
    id TEXT PRIMARY KEY,
    key_hash TEXT NOT NULL,
    occurred_at_unix INTEGER NOT NULL,
    FOREIGN KEY (key_hash) REFERENCES rate_limit_keys(key_hash) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_rate_limit_events_key_time
ON rate_limit_events(key_hash, occurred_at_unix);

CREATE INDEX IF NOT EXISTS idx_rate_limit_keys_updated_at
ON rate_limit_keys(updated_at_unix);

-- +goose Down
DROP INDEX IF EXISTS idx_rate_limit_keys_updated_at;
DROP INDEX IF EXISTS idx_rate_limit_events_key_time;
DROP TABLE IF EXISTS rate_limit_events;
DROP TABLE IF EXISTS rate_limit_keys;
DROP INDEX IF EXISTS idx_tokens_active_user_type;
DROP INDEX IF EXISTS idx_user_emails_user_id_unique;
