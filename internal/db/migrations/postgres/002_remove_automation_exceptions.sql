-- +goose Up
DROP TABLE automation_exceptions;

-- +goose Down
CREATE TABLE automation_exceptions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    automation_id TEXT NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    local_date TEXT NOT NULL,
    action TEXT NOT NULL DEFAULT 'skip',
    details JSONB NOT NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    UNIQUE(automation_id, local_date),
    CHECK (jsonb_typeof(details) = 'object' AND details -> 'version' = '1'::jsonb)
);
