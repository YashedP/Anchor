-- +goose Up

CREATE TABLE expirations (
    rule_id TEXT PRIMARY KEY REFERENCES notification_rules(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    expiration_date DATE NOT NULL,
    occurrence_generation INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    UNIQUE(user_id, rule_id),
    FOREIGN KEY(user_id, rule_id) REFERENCES notification_rules(user_id, id)
);
CREATE INDEX idx_expirations_owner_name ON expirations(user_id, name, rule_id);

-- +goose Down

DROP TABLE expirations;
