-- +goose Up

CREATE TABLE notification_policies (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    timing_strategy TEXT NOT NULL,
    configuration TEXT NOT NULL,
    revision INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, id),
    CHECK (
        json_valid(configuration)
        AND json_type(configuration) = 'object'
        AND json_type(configuration, '$.version') = 'integer'
        AND json_extract(configuration, '$.version') = 1
    )
);
CREATE INDEX idx_notification_policies_owner ON notification_policies(user_id, timing_strategy, id);

CREATE TABLE notification_rules (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    feature_kind TEXT NOT NULL,
    state TEXT NOT NULL,
    policy_id TEXT NOT NULL,
    next_due_at TEXT NULL,
    revision INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, id),
    FOREIGN KEY(user_id, policy_id) REFERENCES notification_policies(user_id, id)
);
CREATE INDEX idx_notification_rules_due ON notification_rules(feature_kind, state, next_due_at, id);
CREATE INDEX idx_notification_rules_owner_kind ON notification_rules(user_id, feature_kind, created_at, id);

INSERT INTO notification_policies (
    id, user_id, timing_strategy, configuration, revision, created_at, updated_at
)
SELECT 'automation-policy:' || id, user_id, 'interval_count', delivery_policy, 1, created_at, updated_at
FROM automations;

INSERT INTO notification_rules (
    id, user_id, feature_kind, state, policy_id, next_due_at, revision, created_at, updated_at
)
SELECT id, user_id, 'automation', state, 'automation-policy:' || id, next_due_at, 1, created_at, updated_at
FROM automations;

ALTER TABLE anchor_settings ADD COLUMN birthday_policy_id TEXT NULL REFERENCES notification_policies(id);

CREATE TABLE one_off_reminders (
    rule_id TEXT PRIMARY KEY REFERENCES notification_rules(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    message TEXT NOT NULL,
    due_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, rule_id),
    FOREIGN KEY(user_id, rule_id) REFERENCES notification_rules(user_id, id)
);
CREATE INDEX idx_one_off_reminders_owner_name ON one_off_reminders(user_id, name, rule_id);

CREATE TABLE birthdays (
    rule_id TEXT PRIMARY KEY REFERENCES notification_rules(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    birth_month INTEGER NOT NULL,
    birth_day INTEGER NOT NULL,
    birth_year INTEGER NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, rule_id),
    FOREIGN KEY(user_id, rule_id) REFERENCES notification_rules(user_id, id)
);
CREATE INDEX idx_birthdays_owner_name ON birthdays(user_id, name, rule_id);

CREATE TABLE reminder_create_idempotency (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    idempotency_key TEXT NOT NULL,
    canonical_request_hash TEXT NOT NULL,
    reminder_id TEXT NULL,
    deleted_at TEXT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY(user_id, idempotency_key),
    FOREIGN KEY(user_id, reminder_id) REFERENCES notification_rules(user_id, id)
);

ALTER TABLE notifications ADD COLUMN rule_id TEXT NULL REFERENCES notification_rules(id) ON DELETE SET NULL;
ALTER TABLE notifications ADD COLUMN occurrence_key TEXT NULL;
ALTER TABLE notifications ADD COLUMN schedule_state TEXT NULL;

UPDATE notifications
SET rule_id = automation_id,
    occurrence_key = CASE
        WHEN idempotency_key IS NULL THEN 'legacy:' || id
        ELSE idempotency_key
    END
WHERE automation_id IS NOT NULL;

DROP INDEX idx_notifications_direct_idempotency;
CREATE UNIQUE INDEX idx_notifications_direct_idempotency
ON notifications(user_id, idempotency_key) WHERE origin = 'api';
CREATE UNIQUE INDEX idx_notifications_rule_occurrence
ON notifications(rule_id, occurrence_key) WHERE rule_id IS NOT NULL AND occurrence_key IS NOT NULL;
CREATE INDEX idx_notifications_rule ON notifications(user_id, rule_id, created_at);

-- +goose StatementBegin
CREATE TRIGGER enforce_anchor_settings_birthday_policy_owner_insert
BEFORE INSERT ON anchor_settings
WHEN NEW.birthday_policy_id IS NOT NULL
    AND NOT EXISTS (
        SELECT 1 FROM notification_policies
        WHERE id = NEW.birthday_policy_id AND user_id = NEW.user_id
    )
BEGIN
    SELECT RAISE(ABORT, 'birthday policy owner mismatch');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER enforce_anchor_settings_birthday_policy_owner_update
BEFORE UPDATE OF birthday_policy_id ON anchor_settings
WHEN NEW.birthday_policy_id IS NOT NULL
    AND NOT EXISTS (
        SELECT 1 FROM notification_policies
        WHERE id = NEW.birthday_policy_id AND user_id = NEW.user_id
    )
BEGIN
    SELECT RAISE(ABORT, 'birthday policy owner mismatch');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER enforce_notification_rule_owner_insert
BEFORE INSERT ON notifications
WHEN NEW.rule_id IS NOT NULL
    AND NOT EXISTS (
        SELECT 1 FROM notification_rules
        WHERE id = NEW.rule_id AND user_id = NEW.user_id
    )
BEGIN
    SELECT RAISE(ABORT, 'notification rule owner mismatch');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER enforce_notification_rule_owner_update
BEFORE UPDATE OF rule_id ON notifications
WHEN NEW.rule_id IS NOT NULL
    AND NOT EXISTS (
        SELECT 1 FROM notification_rules
        WHERE id = NEW.rule_id AND user_id = NEW.user_id
    )
BEGIN
    SELECT RAISE(ABORT, 'notification rule owner mismatch');
END;
-- +goose StatementEnd

-- +goose Down

DROP TRIGGER enforce_notification_rule_owner_update;
DROP TRIGGER enforce_notification_rule_owner_insert;
DROP TRIGGER enforce_anchor_settings_birthday_policy_owner_update;
DROP TRIGGER enforce_anchor_settings_birthday_policy_owner_insert;
DROP INDEX idx_notifications_rule;
DROP INDEX idx_notifications_rule_occurrence;
DROP INDEX idx_notifications_direct_idempotency;
CREATE UNIQUE INDEX idx_notifications_direct_idempotency
ON notifications(user_id, idempotency_key) WHERE automation_id IS NULL;
ALTER TABLE notifications DROP COLUMN schedule_state;
ALTER TABLE notifications DROP COLUMN occurrence_key;
ALTER TABLE notifications DROP COLUMN rule_id;
DROP TABLE reminder_create_idempotency;
DROP TABLE birthdays;
DROP TABLE one_off_reminders;
ALTER TABLE anchor_settings DROP COLUMN birthday_policy_id;
DROP TABLE notification_rules;
DROP TABLE notification_policies;
