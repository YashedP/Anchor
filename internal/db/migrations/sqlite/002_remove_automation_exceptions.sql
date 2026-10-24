-- +goose Up
DROP TABLE automation_exceptions;

-- +goose Down
CREATE TABLE automation_exceptions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    automation_id TEXT NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    local_date TEXT NOT NULL,
    action TEXT NOT NULL DEFAULT 'skip',
    details TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE(automation_id, local_date),
    CHECK (
        json_valid(details)
        AND json_type(details) = 'object'
        AND json_type(details, '$.version') = 'integer'
        AND json_extract(details, '$.version') = 1
    )
);
