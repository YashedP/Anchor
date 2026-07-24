-- +goose Up
-- Preserve historical migrations for deployed databases, then remove the
-- superseded boilerplate product schema once Anchor tables exist.
DROP TABLE IF EXISTS goal_entries;
DROP TABLE IF EXISTS goals;
DROP TABLE IF EXISTS checkout_reservations;
DROP TABLE IF EXISTS provider_events;
DROP TABLE IF EXISTS subscriptions;
DROP TABLE IF EXISTS object_cleanup_jobs;
DROP TABLE IF EXISTS files;

-- +goose Down
-- This specialization migration is intentionally irreversible: restoring the
-- removed product modules requires restoring a pre-Anchor database backup.
SELECT 1;
