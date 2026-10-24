-- +goose Up
CREATE INDEX idx_notification_events_owner_type_time
ON notification_events(user_id, event_type, occurred_at, notification_id);

CREATE INDEX idx_notification_deliveries_owner_accepted
ON notification_deliveries(user_id, accepted_at, id)
WHERE accepted_at IS NOT NULL;

CREATE INDEX idx_notification_deliveries_owner_failed
ON notification_deliveries(user_id, updated_at, id)
WHERE state = 'failed' AND accepted_at IS NULL;

CREATE INDEX idx_notifications_owner_response_changed
ON notifications(
    user_id,
    json_extract(policy_snapshot, '$.response_requirement'),
    state_changed_at,
    id
);

-- +goose Down
DROP INDEX idx_notifications_owner_response_changed;
DROP INDEX idx_notification_deliveries_owner_failed;
DROP INDEX idx_notification_deliveries_owner_accepted;
DROP INDEX idx_notification_events_owner_type_time;
