-- +goose Up
-- Initial database schema for Boilerplate
-- PostgreSQL schema

-- ============================================================================
-- USERS TABLE
-- Core user accounts with optional password (supports OAuth/magic link)
-- ============================================================================
CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    primary_email TEXT UNIQUE NOT NULL,
    password_hash TEXT NULL,  -- Explicitly nullable for passwordless authentication
    pending_email TEXT NULL,
    onboarded_at TIMESTAMPTZ(0) NULL,
    created_at TIMESTAMPTZ(0) NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_users_primary_email ON users(primary_email);
CREATE INDEX IF NOT EXISTS idx_users_passwordless ON users(id) WHERE password_hash IS NULL;

-- ============================================================================
-- USER EMAILS TABLE
-- Primary and alias email identifiers for account sign-in
-- ============================================================================
CREATE TABLE IF NOT EXISTS user_emails (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    email TEXT UNIQUE NOT NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_user_emails_user_id_unique
ON user_emails(user_id);

-- ============================================================================
-- AUTH IDENTITIES TABLE
-- Explicit connected OAuth identities for account sign-in methods
-- ============================================================================
CREATE TABLE IF NOT EXISTS auth_identities (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    provider TEXT NOT NULL,
    provider_subject TEXT NOT NULL,
    provider_email TEXT NOT NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    last_used_at TIMESTAMPTZ(0) NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_identities_provider_subject
ON auth_identities(provider, provider_subject);
CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_identities_user_provider
ON auth_identities(user_id, provider);
CREATE INDEX IF NOT EXISTS idx_auth_identities_user_id
ON auth_identities(user_id);

-- ============================================================================
-- TOKENS TABLE
-- Verification tokens, password reset tokens, magic links
-- ============================================================================
CREATE TABLE IF NOT EXISTS tokens (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    session_id TEXT NULL,
    type TEXT NOT NULL,
    token_hash TEXT UNIQUE NOT NULL,
    expires_at TIMESTAMPTZ(0) NOT NULL,
    used_at TIMESTAMPTZ(0),
    created_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_tokens_token_hash ON tokens(token_hash);
CREATE INDEX IF NOT EXISTS idx_tokens_expires_at ON tokens(expires_at);
CREATE INDEX IF NOT EXISTS idx_tokens_user_id ON tokens(user_id);
CREATE INDEX IF NOT EXISTS idx_tokens_session_id ON tokens(session_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_tokens_active_user_type
ON tokens(user_id, type)
WHERE used_at IS NULL;

-- ============================================================================
-- SESSIONS TABLE
-- Server-side browser sessions with hashed opaque tokens
-- ============================================================================
CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    token_hash TEXT UNIQUE NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    ip_address TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ(0) NOT NULL,
    revoked_at TIMESTAMPTZ(0) NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    last_seen_at TIMESTAMPTZ(0) NOT NULL,
    recent_auth_verified_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_token_hash ON sessions(token_hash);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);

-- ============================================================================
-- LOGIN ATTEMPTS TABLE
-- Browser-bound login attempts for cross-device magic-link handoff
-- ============================================================================
CREATE TABLE IF NOT EXISTS login_attempts (
    id TEXT PRIMARY KEY,
    user_id TEXT NULL,
    session_id TEXT NULL,
    email TEXT NOT NULL,
    purpose TEXT NOT NULL DEFAULT 'sign_in',
    secret_hash TEXT UNIQUE NOT NULL,
    magic_token_hash TEXT UNIQUE NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    expires_at TIMESTAMPTZ(0) NOT NULL,
    approved_at TIMESTAMPTZ(0) NULL,
    completed_at TIMESTAMPTZ(0) NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_login_attempts_user_id ON login_attempts(user_id);
CREATE INDEX IF NOT EXISTS idx_login_attempts_session_id ON login_attempts(session_id);
CREATE INDEX IF NOT EXISTS idx_login_attempts_secret_hash ON login_attempts(secret_hash);
CREATE INDEX IF NOT EXISTS idx_login_attempts_magic_token_hash ON login_attempts(magic_token_hash);
CREATE INDEX IF NOT EXISTS idx_login_attempts_status_expires_at ON login_attempts(status, expires_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_login_attempts_email_purpose
ON login_attempts(email, purpose);

-- ============================================================================
-- AUTH GRANTS TABLE
-- Short-lived, one-time permissions created after a proof step
-- ============================================================================
CREATE TABLE IF NOT EXISTS auth_grants (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    type TEXT NOT NULL,
    token_hash TEXT UNIQUE NOT NULL,
    expires_at TIMESTAMPTZ(0) NOT NULL,
    used_at TIMESTAMPTZ(0) NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_auth_grants_user_id
ON auth_grants(user_id);
CREATE INDEX IF NOT EXISTS idx_auth_grants_user_type
ON auth_grants(user_id, type);
CREATE INDEX IF NOT EXISTS idx_auth_grants_expires_at
ON auth_grants(expires_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_grants_active_user_type
ON auth_grants(user_id, type)
WHERE used_at IS NULL;

-- ============================================================================
-- PROFILES TABLE
-- User profile information (name, bio, etc.)
-- ============================================================================
CREATE TABLE IF NOT EXISTS profiles (
    id TEXT PRIMARY KEY,
    user_id TEXT UNIQUE NOT NULL,
    name TEXT NOT NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_profiles_user_id ON profiles(user_id);

-- ============================================================================
-- FILES TABLE
-- File uploads (avatars, documents, etc.)
-- user_id: Who owns/created the file (enables "all user files" queries)
-- owner_type + owner_id: Polymorphic relationship (what entity it belongs to)
-- ============================================================================
CREATE TABLE IF NOT EXISTS files (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    owner_type TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    type TEXT NOT NULL,
    filename TEXT NOT NULL,
    original_name TEXT,
    mime_type TEXT,
    size INTEGER,
    storage_path TEXT NOT NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_files_user_id ON files(user_id);
CREATE INDEX IF NOT EXISTS idx_files_owner ON files(owner_type, owner_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_files_owner_type ON files(owner_type, owner_id, type) WHERE type IN ('avatar');

-- ============================================================================
-- SUBSCRIPTIONS TABLE
-- Subscription plans and billing information
-- ============================================================================
CREATE TABLE IF NOT EXISTS subscriptions (
    id TEXT PRIMARY KEY,
    user_id TEXT UNIQUE NOT NULL,
    plan_id TEXT NOT NULL DEFAULT 'free',
    status TEXT NOT NULL DEFAULT 'active',
    provider_customer_id TEXT,
    provider_subscription_id TEXT,
    current_period_end TIMESTAMPTZ(0),
    amount INTEGER,
    currency TEXT,
    interval TEXT,
    latest_provider_event_at TIMESTAMPTZ(0) NULL,
    latest_provider_event_rank INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_subscriptions_user_id ON subscriptions(user_id);
CREATE INDEX IF NOT EXISTS idx_subscriptions_status ON subscriptions(status);

-- ============================================================================
-- PROVIDER EVENTS TABLE
-- Payment provider webhook idempotency and audit trail
-- ============================================================================
CREATE TABLE IF NOT EXISTS provider_events (
    provider TEXT NOT NULL,
    event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    provider_created_at TIMESTAMPTZ(0) NOT NULL,
    processed_at TIMESTAMPTZ(0) NOT NULL,
    subscription_id TEXT NULL,
    PRIMARY KEY (provider, event_id),
    FOREIGN KEY (subscription_id) REFERENCES subscriptions(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_provider_events_subscription
ON provider_events(subscription_id);

-- ============================================================================
-- GOALS TABLE
-- User goals and progress tracking
-- ============================================================================
CREATE TABLE IF NOT EXISTS goals (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    title TEXT NOT NULL,
    description TEXT,
    status TEXT NOT NULL DEFAULT 'active',
    current_step INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_goals_user_id ON goals(user_id);
CREATE INDEX IF NOT EXISTS idx_goals_status ON goals(status);
CREATE INDEX IF NOT EXISTS idx_goals_user_status ON goals(user_id, status);

-- ============================================================================
-- GOAL ENTRIES TABLE
-- Individual steps/entries for goals
-- ============================================================================
CREATE TABLE IF NOT EXISTS goal_entries (
    id TEXT PRIMARY KEY,
    goal_id TEXT NOT NULL,
    step INTEGER NOT NULL,
    completed BOOLEAN NOT NULL DEFAULT FALSE,
    note TEXT,
    completed_at TIMESTAMPTZ(0),
    created_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (goal_id) REFERENCES goals(id) ON DELETE CASCADE,
    UNIQUE(goal_id, step)
);

CREATE INDEX IF NOT EXISTS idx_goal_entries_goal_id ON goal_entries(goal_id);
CREATE INDEX IF NOT EXISTS idx_goal_entries_completed ON goal_entries(goal_id, completed);
CREATE INDEX IF NOT EXISTS idx_goal_entries_step ON goal_entries(goal_id, step);

-- ============================================================================
-- API KEYS TABLE
-- User-owned server-to-server API keys
-- ============================================================================
CREATE TABLE IF NOT EXISTS api_keys (
    id TEXT PRIMARY KEY,
    key_id TEXT UNIQUE NOT NULL,
    user_id TEXT NOT NULL,
    name TEXT NOT NULL,
    key_prefix TEXT NOT NULL,
    key_hash TEXT UNIQUE NOT NULL,
    hash_version INTEGER NOT NULL DEFAULT 1,
    actions TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    not_before TIMESTAMPTZ(0) NULL,
    expires_at TIMESTAMPTZ(0) NULL,
    revoked_at TIMESTAMPTZ(0) NULL,
    revoked_reason TEXT NOT NULL DEFAULT '',
    last_used_at TIMESTAMPTZ(0) NULL,
    last_used_ip TEXT NOT NULL DEFAULT '',
    last_used_user_agent TEXT NOT NULL DEFAULT '',
    ip_allowlist TEXT NOT NULL DEFAULT '[]',
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_api_keys_user_id ON api_keys(user_id);
CREATE INDEX IF NOT EXISTS idx_api_keys_key_id ON api_keys(key_id);
CREATE INDEX IF NOT EXISTS idx_api_keys_status ON api_keys(status);
CREATE INDEX IF NOT EXISTS idx_api_keys_expires_at ON api_keys(expires_at);

-- ============================================================================
-- RATE LIMIT TABLES
-- Shared rolling-window rate-limit state
-- ============================================================================
CREATE TABLE IF NOT EXISTS rate_limit_keys (
    key_hash TEXT PRIMARY KEY,
    updated_at_unix BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS rate_limit_events (
    id TEXT PRIMARY KEY,
    key_hash TEXT NOT NULL,
    occurred_at_unix BIGINT NOT NULL,
    FOREIGN KEY (key_hash) REFERENCES rate_limit_keys(key_hash) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_rate_limit_events_key_time
ON rate_limit_events(key_hash, occurred_at_unix);
CREATE INDEX IF NOT EXISTS idx_rate_limit_keys_updated_at
ON rate_limit_keys(updated_at_unix);

-- +goose Down
-- Drop all tables in reverse order (respecting foreign keys)
DROP INDEX IF EXISTS idx_rate_limit_keys_updated_at;
DROP INDEX IF EXISTS idx_rate_limit_events_key_time;
DROP TABLE IF EXISTS rate_limit_events;
DROP TABLE IF EXISTS rate_limit_keys;

DROP INDEX IF EXISTS idx_api_keys_expires_at;
DROP INDEX IF EXISTS idx_api_keys_status;
DROP INDEX IF EXISTS idx_api_keys_key_id;
DROP INDEX IF EXISTS idx_api_keys_user_id;
DROP TABLE IF EXISTS api_keys;

DROP INDEX IF EXISTS idx_goal_entries_step;
DROP INDEX IF EXISTS idx_goal_entries_completed;
DROP INDEX IF EXISTS idx_goal_entries_goal_id;
DROP TABLE IF EXISTS goal_entries;

DROP INDEX IF EXISTS idx_goals_user_status;
DROP INDEX IF EXISTS idx_goals_status;
DROP INDEX IF EXISTS idx_goals_user_id;
DROP TABLE IF EXISTS goals;

DROP INDEX IF EXISTS idx_provider_events_subscription;
DROP TABLE IF EXISTS provider_events;

DROP INDEX IF EXISTS idx_subscriptions_status;
DROP INDEX IF EXISTS idx_subscriptions_user_id;
DROP TABLE IF EXISTS subscriptions;

DROP INDEX IF EXISTS idx_files_owner_type;
DROP INDEX IF EXISTS idx_files_owner;
DROP INDEX IF EXISTS idx_files_user_id;
DROP TABLE IF EXISTS files;

DROP INDEX IF EXISTS idx_profiles_user_id;
DROP TABLE IF EXISTS profiles;

DROP INDEX IF EXISTS idx_auth_grants_active_user_type;
DROP INDEX IF EXISTS idx_auth_grants_expires_at;
DROP INDEX IF EXISTS idx_auth_grants_user_type;
DROP INDEX IF EXISTS idx_auth_grants_user_id;
DROP TABLE IF EXISTS auth_grants;

DROP INDEX IF EXISTS idx_login_attempts_status_expires_at;
DROP INDEX IF EXISTS idx_login_attempts_email_purpose;
DROP INDEX IF EXISTS idx_login_attempts_magic_token_hash;
DROP INDEX IF EXISTS idx_login_attempts_secret_hash;
DROP INDEX IF EXISTS idx_login_attempts_session_id;
DROP INDEX IF EXISTS idx_login_attempts_user_id;
DROP TABLE IF EXISTS login_attempts;

DROP INDEX IF EXISTS idx_tokens_user_id;
DROP INDEX IF EXISTS idx_tokens_session_id;
DROP INDEX IF EXISTS idx_tokens_expires_at;
DROP INDEX IF EXISTS idx_tokens_token_hash;
DROP INDEX IF EXISTS idx_tokens_active_user_type;
DROP TABLE IF EXISTS tokens;

DROP INDEX IF EXISTS idx_sessions_expires_at;
DROP INDEX IF EXISTS idx_sessions_token_hash;
DROP INDEX IF EXISTS idx_sessions_user_id;
DROP TABLE IF EXISTS sessions;

DROP INDEX IF EXISTS idx_users_passwordless;
DROP INDEX IF EXISTS idx_users_primary_email;
DROP INDEX IF EXISTS idx_auth_identities_user_id;
DROP INDEX IF EXISTS idx_auth_identities_user_provider;
DROP INDEX IF EXISTS idx_auth_identities_provider_subject;
DROP TABLE IF EXISTS auth_identities;
DROP INDEX IF EXISTS idx_user_emails_user_id_unique;
DROP TABLE IF EXISTS user_emails;
DROP TABLE IF EXISTS users;
