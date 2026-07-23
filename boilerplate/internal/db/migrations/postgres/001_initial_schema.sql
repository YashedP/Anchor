-- +goose Up
-- Initial database schema for Boilerplate
-- PostgreSQL schema

-- ============================================================================
-- USERS TABLE
-- Core user accounts with optional password (supports OAuth/email codes)
-- ============================================================================
CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    email TEXT UNIQUE NOT NULL,
    password_hash TEXT NULL,  -- Explicitly nullable for passwordless authentication
    pending_email TEXT NULL,
    onboarded_at TIMESTAMPTZ(0) NULL,
    created_at TIMESTAMPTZ(0) NOT NULL
);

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
    created_at TIMESTAMPTZ(0) NOT NULL,
    last_seen_at TIMESTAMPTZ(0) NOT NULL,
    recent_auth_verified_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);

-- ============================================================================
-- EMAIL AUTH CHALLENGES TABLE
-- Browser-bound code challenges for sign-in, recent authentication, password
-- reset, and email changes
-- ============================================================================
CREATE TABLE IF NOT EXISTS email_auth_challenges (
    id TEXT PRIMARY KEY,
    user_id TEXT NULL,
    session_id TEXT NULL,
    email TEXT NOT NULL,
    purpose TEXT NOT NULL DEFAULT 'sign_in',
    browser_secret_hash TEXT UNIQUE NOT NULL,
    code_hash TEXT NOT NULL,
    failed_attempts INTEGER NOT NULL DEFAULT 0,
    expires_at TIMESTAMPTZ(0) NOT NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_email_auth_challenges_user_id ON email_auth_challenges(user_id);
CREATE INDEX IF NOT EXISTS idx_email_auth_challenges_session_id ON email_auth_challenges(session_id);
CREATE INDEX IF NOT EXISTS idx_email_auth_challenges_expires_at ON email_auth_challenges(expires_at);
CREATE INDEX IF NOT EXISTS idx_email_auth_challenges_email_purpose
ON email_auth_challenges(email, purpose);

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
    created_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_grants_user_type
ON auth_grants(user_id, type);
CREATE INDEX IF NOT EXISTS idx_auth_grants_expires_at
ON auth_grants(expires_at);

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
-- OBJECT CLEANUP JOBS TABLE
-- Durable storage deletion work that survives deletion of its owning rows
-- ============================================================================
CREATE TABLE IF NOT EXISTS object_cleanup_jobs (
    id TEXT PRIMARY KEY,
    storage_path TEXT UNIQUE NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ(0) NOT NULL,
    last_attempt_at TIMESTAMPTZ(0),
    created_at TIMESTAMPTZ(0) NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_object_cleanup_jobs_ready
ON object_cleanup_jobs(next_attempt_at, created_at, id);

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
    cancel_at_period_end BOOLEAN NOT NULL DEFAULT FALSE,
    amount INTEGER,
    currency TEXT,
    interval TEXT,
    latest_provider_event_at TIMESTAMPTZ(0) NULL,
    latest_provider_event_rank INTEGER NOT NULL DEFAULT 0,
    latest_provider_event_id TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

-- ============================================================================
-- CHECKOUT RESERVATIONS TABLE
-- Durable, single-slot Stripe Checkout creation state
-- ============================================================================
CREATE TABLE IF NOT EXISTS checkout_reservations (
    id TEXT PRIMARY KEY,
    subscription_id TEXT UNIQUE NOT NULL,
    provider TEXT NOT NULL,
    plan_id TEXT NOT NULL,
    interval TEXT NOT NULL,
    provider_price_id TEXT NOT NULL,
    customer_email TEXT NOT NULL,
    success_url TEXT NOT NULL,
    cancel_url TEXT NOT NULL,
    status TEXT NOT NULL,
    provider_session_id TEXT NULL,
    provider_subscription_id TEXT NULL,
    checkout_url TEXT NULL,
    expires_at TIMESTAMPTZ(0) NOT NULL,
    created_at TIMESTAMPTZ(0) NOT NULL,
    updated_at TIMESTAMPTZ(0) NOT NULL,
    FOREIGN KEY (subscription_id) REFERENCES subscriptions(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_checkout_reservations_provider_session
ON checkout_reservations(provider, provider_session_id)
WHERE provider_session_id IS NOT NULL;

-- ============================================================================
-- PROVIDER EVENTS TABLE
-- Payment provider webhook idempotency keys
-- ============================================================================
CREATE TABLE IF NOT EXISTS provider_events (
    provider TEXT NOT NULL,
    event_id TEXT NOT NULL,
    subscription_id TEXT NOT NULL,
    PRIMARY KEY (provider, event_id),
    FOREIGN KEY (subscription_id) REFERENCES subscriptions(id) ON DELETE CASCADE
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

CREATE INDEX IF NOT EXISTS idx_goal_entries_completed ON goal_entries(goal_id, completed);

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

CREATE INDEX IF NOT EXISTS idx_api_keys_user_status ON api_keys(user_id, status);

-- +goose Down
-- Drop all tables in reverse order (respecting foreign keys)
DROP INDEX IF EXISTS idx_api_keys_user_status;
DROP TABLE IF EXISTS api_keys;

DROP INDEX IF EXISTS idx_goal_entries_completed;
DROP TABLE IF EXISTS goal_entries;

DROP INDEX IF EXISTS idx_goals_user_status;
DROP TABLE IF EXISTS goals;

DROP INDEX IF EXISTS idx_provider_events_subscription;
DROP TABLE IF EXISTS provider_events;

DROP INDEX IF EXISTS idx_checkout_reservations_provider_session;
DROP TABLE IF EXISTS checkout_reservations;

DROP TABLE IF EXISTS subscriptions;

DROP INDEX IF EXISTS idx_object_cleanup_jobs_ready;
DROP TABLE IF EXISTS object_cleanup_jobs;

DROP INDEX IF EXISTS idx_files_owner_type;
DROP INDEX IF EXISTS idx_files_owner;
DROP INDEX IF EXISTS idx_files_user_id;
DROP TABLE IF EXISTS files;

DROP TABLE IF EXISTS profiles;

DROP INDEX IF EXISTS idx_auth_grants_expires_at;
DROP INDEX IF EXISTS idx_auth_grants_user_type;
DROP TABLE IF EXISTS auth_grants;

DROP INDEX IF EXISTS idx_email_auth_challenges_expires_at;
DROP INDEX IF EXISTS idx_email_auth_challenges_email_purpose;
DROP INDEX IF EXISTS idx_email_auth_challenges_session_id;
DROP INDEX IF EXISTS idx_email_auth_challenges_user_id;
DROP TABLE IF EXISTS email_auth_challenges;

DROP INDEX IF EXISTS idx_sessions_expires_at;
DROP INDEX IF EXISTS idx_sessions_user_id;
DROP TABLE IF EXISTS sessions;

DROP INDEX IF EXISTS idx_auth_identities_user_provider;
DROP INDEX IF EXISTS idx_auth_identities_provider_subject;
DROP TABLE IF EXISTS auth_identities;
DROP TABLE IF EXISTS users;
