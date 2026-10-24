-- +goose Up
CREATE INDEX idx_notifications_owner_state_changed
ON notifications(user_id, state_changed_at, id);

CREATE INDEX idx_notifications_owner_due
ON notifications(user_id, due_at, id);

-- +goose Down
DROP INDEX idx_notifications_owner_due;
DROP INDEX idx_notifications_owner_state_changed;
