-- +goose Up
CREATE TABLE anchor_settings (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    home_timezone TEXT NOT NULL,
    quiet_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    quiet_start TEXT NOT NULL,
    quiet_end TEXT NOT NULL,
    global_pause_until TIMESTAMPTZ(0) NULL,
    pushover_token_ciphertext BYTEA NULL,
    pushover_token_nonce BYTEA NULL,
    pushover_user_ciphertext BYTEA NULL,
    pushover_user_nonce BYTEA NULL,
    encryption_key_version INTEGER NOT NULL DEFAULT 1,
    connection_health TEXT NOT NULL DEFAULT 'untested',
    connection_last_tested_at TIMESTAMPTZ(0) NULL,
    default_repeat_seconds INTEGER NOT NULL DEFAULT 300,
    default_completion_grace_seconds INTEGER NOT NULL DEFAULT 300,
    default_escalation_threshold INTEGER NOT NULL DEFAULT 10,
    default_maximum_prompts INTEGER NOT NULL DEFAULT 20,
    default_catch_up_grace_seconds INTEGER NOT NULL DEFAULT 900,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL
);

CREATE TABLE automations (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    state TEXT NOT NULL,
    response_requirement TEXT NOT NULL,
    initial_urgency TEXT NOT NULL,
    maximum_urgency TEXT NOT NULL,
    emergency_escalation_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    skip_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    snooze_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    repeat_seconds INTEGER NOT NULL,
    completion_grace_seconds INTEGER NOT NULL,
    escalation_threshold INTEGER NOT NULL,
    maximum_prompts INTEGER NOT NULL,
    deadline_seconds INTEGER NULL,
    delivery_window_start TEXT NULL,
    delivery_window_end TEXT NULL,
    overlap_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    title TEXT NOT NULL,
    message TEXT NOT NULL,
    source_url TEXT NULL,
    source_label TEXT NULL,
    schedule_spec JSONB NOT NULL,
    next_due_at TIMESTAMPTZ(0) NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL
);
CREATE INDEX idx_automations_due
ON automations(state, next_due_at);
CREATE INDEX idx_automations_owner
ON automations(user_id, state, updated_at);

CREATE TABLE automation_exceptions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    automation_id TEXT NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    local_date TEXT NOT NULL,
    action TEXT NOT NULL DEFAULT 'skip',
    created_at TIMESTAMPTZ(0) NOT NULL,
    UNIQUE(automation_id, local_date)
);

CREATE TABLE notifications (
    id TEXT PRIMARY KEY,
    public_id TEXT UNIQUE NOT NULL,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    origin TEXT NOT NULL,
    automation_id TEXT NULL REFERENCES automations(id) ON DELETE CASCADE,
    is_test BOOLEAN NOT NULL DEFAULT FALSE,
    idempotency_key TEXT NULL,
    canonical_request_hash TEXT NULL,
    title TEXT NOT NULL,
    message TEXT NOT NULL,
    source_url TEXT NULL,
    source_label TEXT NULL,
    external_reference JSONB NULL,
    response_requirement TEXT NOT NULL,
    initial_urgency TEXT NOT NULL,
    current_urgency TEXT NOT NULL,
    maximum_urgency TEXT NOT NULL,
    delivery_window_start TEXT NULL,
    delivery_window_end TEXT NULL,
    skip_enabled BOOLEAN NOT NULL,
    snooze_enabled BOOLEAN NOT NULL,
    repeat_seconds INTEGER NOT NULL,
    completion_grace_seconds INTEGER NOT NULL,
    escalation_threshold INTEGER NOT NULL,
    maximum_prompts INTEGER NOT NULL,
    state TEXT NOT NULL,
    configured_timezone TEXT NOT NULL,
    due_at TIMESTAMPTZ(0) NOT NULL,
    deadline_at TIMESTAMPTZ(0) NULL,
    snoozed_until TIMESTAMPTZ(0) NULL,
    acknowledged_at TIMESTAMPTZ(0) NULL,
    completed_at TIMESTAMPTZ(0) NULL,
    skipped_at TIMESTAMPTZ(0) NULL,
    skip_note TEXT NULL,
    missed_at TIMESTAMPTZ(0) NULL,
    suppressed_at TIMESTAMPTZ(0) NULL,
    prompt_count INTEGER NOT NULL DEFAULT 0,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    next_prompt_at TIMESTAMPTZ(0) NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    CHECK (
        (origin = 'automation' AND automation_id IS NOT NULL) OR
        (origin = 'api' AND automation_id IS NULL)
    ),
    CHECK (
        origin != 'api' OR
        (idempotency_key IS NOT NULL AND canonical_request_hash IS NOT NULL)
    )
);
CREATE UNIQUE INDEX idx_notifications_api_idempotency
ON notifications(user_id, idempotency_key)
WHERE origin = 'api' AND idempotency_key IS NOT NULL;
CREATE UNIQUE INDEX idx_notifications_automation_idempotency
ON notifications(automation_id, idempotency_key)
WHERE origin = 'automation' AND automation_id IS NOT NULL AND idempotency_key IS NOT NULL;
CREATE INDEX idx_notifications_owner_state
ON notifications(user_id, state, created_at);
CREATE INDEX idx_notifications_sweep
ON notifications(state, next_prompt_at, snoozed_until, deadline_at);

CREATE TABLE notification_deliveries (
    id TEXT PRIMARY KEY,
    public_id TEXT UNIQUE NOT NULL,
    notification_id TEXT NOT NULL REFERENCES notifications(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    cycle INTEGER NOT NULL,
    provider TEXT NOT NULL DEFAULT 'pushover',
    priority INTEGER NOT NULL,
    sound TEXT NULL,
    state TEXT NOT NULL,
    lease_owner TEXT NULL,
    lease_expires_at TIMESTAMPTZ(0) NULL,
    next_attempt_at TIMESTAMPTZ(0) NOT NULL,
    provider_request_id TEXT NULL,
    provider_receipt TEXT NULL,
    callback_credential_hash TEXT NULL,
    accepted_at TIMESTAMPTZ(0) NULL,
    expires_at TIMESTAMPTZ(0) NULL,
    acknowledged_at TIMESTAMPTZ(0) NULL,
    canceled_at TIMESTAMPTZ(0) NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    UNIQUE(notification_id, cycle)
);
CREATE INDEX idx_notification_deliveries_claim
ON notification_deliveries(state, next_attempt_at, lease_expires_at);
CREATE INDEX idx_notification_deliveries_receipts
ON notification_deliveries(provider_receipt, state);

CREATE TABLE notification_delivery_attempts (
    id TEXT PRIMARY KEY,
    delivery_id TEXT NOT NULL REFERENCES notification_deliveries(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    attempt_number INTEGER NOT NULL,
    started_at TIMESTAMPTZ(0) NOT NULL,
    finished_at TIMESTAMPTZ(0) NULL,
    outcome TEXT NOT NULL,
    http_status INTEGER NULL,
    provider_request_id TEXT NULL,
    safe_error_code TEXT NULL,
    UNIQUE(delivery_id, attempt_number)
);

CREATE TABLE notification_response_tokens (
    id TEXT PRIMARY KEY,
    notification_id TEXT NOT NULL REFERENCES notifications(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT UNIQUE NOT NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    expires_at TIMESTAMPTZ(0) NOT NULL,
    used_at TIMESTAMPTZ(0) NULL,
    revoked_at TIMESTAMPTZ(0) NULL
);
CREATE INDEX idx_notification_response_tokens_lookup
ON notification_response_tokens(notification_id, expires_at, revoked_at);

-- +goose Down
DROP TABLE notification_response_tokens;
DROP TABLE notification_delivery_attempts;
DROP TABLE notification_deliveries;
DROP TABLE notifications;
DROP TABLE automation_exceptions;
DROP TABLE automations;
DROP TABLE anchor_settings;
