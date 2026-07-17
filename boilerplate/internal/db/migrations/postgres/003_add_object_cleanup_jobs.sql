-- +goose Up
-- Keep storage deletions durable after their owning database rows are removed.

CREATE TABLE object_cleanup_jobs (
    id TEXT PRIMARY KEY,
    storage_path TEXT UNIQUE NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ(0) NOT NULL,
    last_attempt_at TIMESTAMPTZ(0),
    created_at TIMESTAMPTZ(0) NOT NULL
);

CREATE INDEX idx_object_cleanup_jobs_ready
ON object_cleanup_jobs(next_attempt_at, created_at, id);

-- +goose Down

DROP INDEX IF EXISTS idx_object_cleanup_jobs_ready;
DROP TABLE IF EXISTS object_cleanup_jobs;
