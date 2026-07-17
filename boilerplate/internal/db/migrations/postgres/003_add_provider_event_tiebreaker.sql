-- +goose Up
ALTER TABLE subscriptions
ADD COLUMN latest_provider_event_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE subscriptions DROP COLUMN latest_provider_event_id;
