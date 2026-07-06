-- +goose Up
-- Add payment provider column to track which payment service is used.
-- Free subscriptions are provider-neutral until checkout succeeds.

ALTER TABLE subscriptions
ADD COLUMN provider TEXT NOT NULL DEFAULT 'none';

CREATE INDEX IF NOT EXISTS idx_subscriptions_provider ON subscriptions(provider);
CREATE UNIQUE INDEX IF NOT EXISTS idx_subscriptions_provider_customer
ON subscriptions(provider, provider_customer_id)
WHERE provider_customer_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_subscriptions_provider_subscription
ON subscriptions(provider, provider_subscription_id)
WHERE provider_subscription_id IS NOT NULL;

-- +goose Down
-- Remove payment provider column and index

DROP INDEX IF EXISTS idx_subscriptions_provider_customer;
DROP INDEX IF EXISTS idx_subscriptions_provider_subscription;
DROP INDEX IF EXISTS idx_subscriptions_provider;

-- SQLite doesn't support DROP COLUMN directly, so we need to recreate the table
-- PostgreSQL supports DROP COLUMN, so this works for both with goose
ALTER TABLE subscriptions DROP COLUMN provider;
