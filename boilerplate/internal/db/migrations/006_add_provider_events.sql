-- +goose Up
ALTER TABLE subscriptions
ADD COLUMN latest_provider_event_at TIMESTAMP NULL;

ALTER TABLE subscriptions
ADD COLUMN latest_provider_event_rank INTEGER NOT NULL DEFAULT 0;

CREATE TABLE provider_events (
    provider TEXT NOT NULL,
    event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    provider_created_at TIMESTAMP NOT NULL,
    processed_at TIMESTAMP NOT NULL,
    subscription_id TEXT NULL,
    PRIMARY KEY (provider, event_id),
    FOREIGN KEY (subscription_id) REFERENCES subscriptions(id) ON DELETE SET NULL
);

CREATE INDEX idx_provider_events_subscription
ON provider_events(subscription_id);

-- +goose Down
DROP INDEX IF EXISTS idx_provider_events_subscription;
DROP TABLE IF EXISTS provider_events;

ALTER TABLE subscriptions DROP COLUMN latest_provider_event_rank;
ALTER TABLE subscriptions DROP COLUMN latest_provider_event_at;
