-- +goose Up
CREATE TABLE users (
    id TEXT PRIMARY KEY,
    email TEXT UNIQUE NOT NULL,
    password_hash TEXT NULL,
    pending_email TEXT NULL,
    onboarded_at TEXT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE auth_identities (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    provider_subject TEXT NOT NULL,
    provider_email TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_used_at TEXT NULL
);
CREATE UNIQUE INDEX idx_auth_identities_provider_subject ON auth_identities(provider, provider_subject);
CREATE UNIQUE INDEX idx_auth_identities_user_provider ON auth_identities(user_id, provider);

CREATE TABLE sessions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT UNIQUE NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    ip_address TEXT NOT NULL DEFAULT '',
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    recent_auth_verified_at TEXT NOT NULL
);
CREATE INDEX idx_sessions_user_id ON sessions(user_id);
CREATE INDEX idx_sessions_expires_at ON sessions(expires_at);

CREATE TABLE email_auth_challenges (
    id TEXT PRIMARY KEY,
    user_id TEXT NULL REFERENCES users(id) ON DELETE CASCADE,
    session_id TEXT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    email TEXT NOT NULL,
    purpose TEXT NOT NULL DEFAULT 'sign_in',
    browser_secret_hash TEXT UNIQUE NOT NULL,
    code_hash TEXT NOT NULL,
    failed_attempts INTEGER NOT NULL DEFAULT 0,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX idx_email_auth_challenges_user_id ON email_auth_challenges(user_id);
CREATE INDEX idx_email_auth_challenges_session_id ON email_auth_challenges(session_id);
CREATE INDEX idx_email_auth_challenges_expires_at ON email_auth_challenges(expires_at);
CREATE INDEX idx_email_auth_challenges_email_purpose ON email_auth_challenges(email, purpose);

CREATE TABLE auth_grants (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    type TEXT NOT NULL,
    token_hash TEXT UNIQUE NOT NULL,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_auth_grants_user_type ON auth_grants(user_id, type);
CREATE INDEX idx_auth_grants_expires_at ON auth_grants(expires_at);

CREATE TABLE profiles (
    id TEXT PRIMARY KEY,
    user_id TEXT UNIQUE NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE api_keys (
    id TEXT PRIMARY KEY,
    key_id TEXT UNIQUE NOT NULL,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    key_prefix TEXT NOT NULL,
    key_hash TEXT UNIQUE NOT NULL,
    hash_version INTEGER NOT NULL DEFAULT 1,
    actions TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    not_before TEXT NULL,
    expires_at TEXT NULL,
    revoked_at TEXT NULL,
    revoked_reason TEXT NOT NULL DEFAULT '',
    last_used_at TEXT NULL,
    last_used_ip TEXT NOT NULL DEFAULT '',
    last_used_user_agent TEXT NOT NULL DEFAULT '',
    ip_allowlist TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (json_valid(actions) AND json_type(actions) = 'array'),
    CHECK (json_valid(ip_allowlist) AND json_type(ip_allowlist) = 'array')
);
CREATE INDEX idx_api_keys_user_status ON api_keys(user_id, status);

CREATE TABLE anchor_settings (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    home_timezone TEXT NOT NULL,
    quiet_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    quiet_start TEXT NOT NULL,
    quiet_end TEXT NOT NULL,
    global_pause_until TEXT NULL,
    default_delivery_policy TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (
        json_valid(default_delivery_policy)
        AND json_type(default_delivery_policy) = 'object'
        AND json_type(default_delivery_policy, '$.version') = 'integer'
        AND json_extract(default_delivery_policy, '$.version') = 1
    )
);

CREATE TABLE delivery_integrations (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    name TEXT NOT NULL,
    state TEXT NOT NULL,
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    configuration_ciphertext BLOB NULL,
    configuration_nonce BLOB NULL,
    encryption_key_version INTEGER NOT NULL DEFAULT 1,
    configuration_version INTEGER NOT NULL DEFAULT 1,
    connection_health TEXT NOT NULL DEFAULT 'untested',
    connection_last_tested_at TEXT NULL,
    disabled_at TEXT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_delivery_integrations_default
ON delivery_integrations(user_id, provider) WHERE is_default = TRUE AND disabled_at IS NULL;
CREATE INDEX idx_delivery_integrations_owner ON delivery_integrations(user_id, provider, state);

CREATE TABLE automations (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    state TEXT NOT NULL,
    delivery_policy TEXT NOT NULL,
    response_requirement TEXT GENERATED ALWAYS AS (json_extract(delivery_policy, '$.response_requirement')) STORED,
    initial_urgency TEXT GENERATED ALWAYS AS (json_extract(delivery_policy, '$.initial_urgency')) STORED,
    title TEXT NOT NULL,
    message TEXT NOT NULL,
    source_metadata TEXT NOT NULL,
    schedule_spec TEXT NOT NULL,
    schedule_kind TEXT GENERATED ALWAYS AS (json_extract(schedule_spec, '$.kind')) STORED,
    next_due_at TEXT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (
        json_valid(delivery_policy)
        AND json_type(delivery_policy) = 'object'
        AND json_type(delivery_policy, '$.version') = 'integer'
        AND json_extract(delivery_policy, '$.version') = 1
    ),
    CHECK (
        json_valid(source_metadata)
        AND json_type(source_metadata) = 'object'
        AND json_type(source_metadata, '$.version') = 'integer'
        AND json_extract(source_metadata, '$.version') = 1
    ),
    CHECK (
        json_valid(schedule_spec)
        AND json_type(schedule_spec) = 'object'
        AND json_type(schedule_spec, '$.version') = 'integer'
        AND json_extract(schedule_spec, '$.version') = 1
    )
);
CREATE INDEX idx_automations_due ON automations(state, next_due_at);
CREATE INDEX idx_automations_owner ON automations(user_id, state, updated_at);
CREATE INDEX idx_automations_owner_due ON automations(user_id, state, next_due_at, name, id);
CREATE INDEX idx_automations_owner_name ON automations(user_id, name, id);
CREATE INDEX idx_automations_owner_response ON automations(user_id, response_requirement);
CREATE INDEX idx_automations_owner_urgency ON automations(user_id, initial_urgency);
CREATE INDEX idx_automations_owner_schedule ON automations(user_id, schedule_kind);

CREATE TABLE automation_exceptions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    automation_id TEXT NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    local_date TEXT NOT NULL,
    action TEXT NOT NULL DEFAULT 'skip',
    details TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE(automation_id, local_date),
    CHECK (
        json_valid(details)
        AND json_type(details) = 'object'
        AND json_type(details, '$.version') = 'integer'
        AND json_extract(details, '$.version') = 1
    )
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
    source_metadata TEXT NOT NULL,
    policy_snapshot TEXT NOT NULL,
    current_urgency TEXT NOT NULL,
    state TEXT NOT NULL,
    state_changed_at TEXT NOT NULL,
    configured_timezone TEXT NOT NULL,
    due_at TEXT NOT NULL,
    deadline_at TEXT NULL,
    snoozed_until TEXT NULL,
    prompt_count INTEGER NOT NULL DEFAULT 0,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    next_prompt_at TEXT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (automation_id IS NOT NULL OR (idempotency_key IS NOT NULL AND canonical_request_hash IS NOT NULL)),
    CHECK (
        json_valid(source_metadata)
        AND json_type(source_metadata) = 'object'
        AND json_type(source_metadata, '$.version') = 'integer'
        AND json_extract(source_metadata, '$.version') = 1
    ),
    CHECK (
        json_valid(policy_snapshot)
        AND json_type(policy_snapshot) = 'object'
        AND json_type(policy_snapshot, '$.version') = 'integer'
        AND json_extract(policy_snapshot, '$.version') = 1
    )
);
CREATE UNIQUE INDEX idx_notifications_direct_idempotency
ON notifications(user_id, idempotency_key) WHERE automation_id IS NULL;
CREATE UNIQUE INDEX idx_notifications_automation_idempotency
ON notifications(automation_id, idempotency_key) WHERE automation_id IS NOT NULL AND idempotency_key IS NOT NULL;
CREATE INDEX idx_notifications_owner_state ON notifications(user_id, state, created_at);
CREATE INDEX idx_notifications_sweep ON notifications(state, next_prompt_at, snoozed_until, deadline_at);

CREATE TABLE notification_events (
    id TEXT PRIMARY KEY,
    notification_id TEXT NOT NULL REFERENCES notifications(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    event_type TEXT NOT NULL,
    actor_type TEXT NOT NULL,
    occurred_at TEXT NOT NULL,
    details TEXT NOT NULL,
    created_at TEXT NOT NULL,
    CHECK (
        json_valid(details)
        AND json_type(details) = 'object'
        AND json_type(details, '$.version') = 'integer'
        AND json_extract(details, '$.version') = 1
    )
);
CREATE INDEX idx_notification_events_timeline ON notification_events(notification_id, occurred_at, id);
CREATE INDEX idx_notification_events_type ON notification_events(notification_id, event_type, occurred_at, id);
CREATE INDEX idx_notification_events_owner ON notification_events(user_id, occurred_at);

CREATE TABLE notification_deliveries (
    id TEXT PRIMARY KEY,
    public_id TEXT UNIQUE NOT NULL,
    notification_id TEXT NOT NULL REFERENCES notifications(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    integration_id TEXT NOT NULL REFERENCES delivery_integrations(id),
    cycle INTEGER NOT NULL,
    provider TEXT NOT NULL,
    provider_options TEXT NOT NULL,
    provider_state TEXT NOT NULL,
    state TEXT NOT NULL,
    lease_owner TEXT NULL,
    lease_expires_at TEXT NULL,
    next_attempt_at TEXT NOT NULL,
    provider_request_id TEXT NULL,
    provider_receipt TEXT NULL,
    callback_credential_hash TEXT NULL,
    accepted_at TEXT NULL,
    expires_at TEXT NULL,
    acknowledged_at TEXT NULL,
    canceled_at TEXT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(notification_id, cycle),
    CHECK (
        json_valid(provider_options)
        AND json_type(provider_options) = 'object'
        AND json_type(provider_options, '$.version') = 'integer'
        AND json_extract(provider_options, '$.version') = 1
    ),
    CHECK (
        json_valid(provider_state)
        AND json_type(provider_state) = 'object'
        AND json_type(provider_state, '$.version') = 'integer'
        AND json_extract(provider_state, '$.version') = 1
    )
);
CREATE INDEX idx_notification_deliveries_claim ON notification_deliveries(state, next_attempt_at, lease_expires_at);
CREATE INDEX idx_notification_deliveries_receipts ON notification_deliveries(provider_receipt, state);

CREATE TABLE notification_delivery_attempts (
    id TEXT PRIMARY KEY,
    delivery_id TEXT NOT NULL REFERENCES notification_deliveries(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    attempt_number INTEGER NOT NULL,
    started_at TEXT NOT NULL,
    finished_at TEXT NULL,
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
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    used_at TEXT NULL,
    revoked_at TEXT NULL
);
CREATE INDEX idx_notification_response_tokens_lookup
ON notification_response_tokens(notification_id, expires_at, revoked_at);

-- +goose Down
DROP TABLE notification_response_tokens;
DROP TABLE notification_delivery_attempts;
DROP TABLE notification_deliveries;
DROP TABLE notification_events;
DROP TABLE notifications;
DROP TABLE automation_exceptions;
DROP TABLE automations;
DROP TABLE delivery_integrations;
DROP TABLE anchor_settings;
DROP TABLE api_keys;
DROP TABLE profiles;
DROP TABLE auth_grants;
DROP TABLE email_auth_challenges;
DROP TABLE sessions;
DROP TABLE auth_identities;
DROP TABLE users;
