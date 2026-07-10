---
title: "Branch Improvements"
description: "Developer-facing summary of backend improvements compared to main"
order: 2
---

# Branch Improvements

This branch turns the original backend into a more production-ready SaaS
boilerplate. The changes are grouped by backend concern so another developer can
quickly evaluate what they get by starting here.

## Authentication And Account Security

- Added a verified-only account model: users are provisioned only after magic-link
  or OAuth email proof succeeds.
- Made `users.primary_email` the sole email login and recovery authority;
  OAuth provider emails remain identity metadata and never become aliases.
- Deferred account provisioning for new magic-link signups until the email link
  is actually consumed.
- Kept magic-link account discovery enumeration-safe while still supporting
  cross-device login-attempt polling.
- Hardened OAuth:
  - Google identity is derived from a verified ID token through OIDC.
  - GitHub identity uses the stable GitHub user ID and verified primary email.
  - OAuth identities are keyed by provider subject, not mutable email.
- Reject automatic OAuth linking when a new provider subject reports an email
  already used as another account's primary address.
- Added stable frontend completion redirects:
  - regular auth: `/auth/complete`
  - recent auth: `/auth/recent/complete`
- Simplified account mutation responses where bodies were not useful:
  - onboarding, password set/change: `204 No Content`
  - email-change request: `202 Accepted`
- Added explicit error codes for safe frontend UX, including
  `email_not_verified`, `oauth_identity_not_linked`, and recent-auth failures.

## Session Management And Recent Auth

- Added recent-auth state to `GET /api/v1/session` so frontend settings can gate
  sensitive controls before a mutation fails.
- Added dedicated recent-auth confirmation routes for password, magic link, and
  connected OAuth providers.
- Added recent-auth magic-link polling through login attempts instead of adding a
  duplicate polling API.
- Added account session listing and deletion APIs for settings pages.
- Kept browser sessions opaque, server-side, and stored only as hashes.
- Separated stable session creation time from recent-auth freshness.
- Added `recent_auth_verified_at` so confirming identity refreshes the current
  session without creating or rotating sessions.
- Kept sensitive mutations behind recent-auth, including API-key management,
  account deletion, email change, password removal/set, OAuth connect/disconnect,
  and session deletion.
- Made logout and user-managed session deletion operate through authenticated
  session context instead of re-reading raw cookies.

## API Credentials

- Added account-owned server-to-server API keys for selected machine-safe routes.
- Added one-time secret display with hashed storage using a separate
  `API_KEY_HASH_PEPPER`.
- Added stronger key format with public key ID, base32 secret material, and a
  checksum for malformed-key rejection.
- Added action-based grants:
  - `account:read`
  - `billing_subscription:read`
  - `goals:read`
  - `goals:write`
- Made API-key authority immutable after creation; changes require creating a
  new key and revoking the old one.
- Added route allowlisting so API keys cannot accidentally access session-only
  account/security routes.
- Added optional IP allowlists, expiry/not-before controls, usage metadata, and
  API-key-specific rate limits.
- Added RFC-style Bearer failure responses where useful.
- Added public API-key Swagger docs at `/docs/api/`.

## Request Security And Middleware

- Added explicit client-IP resolution with trusted proxy CIDRs and deployment
  selectable header strategies.
- Added support for generic forwarded headers and provider-specific strategies
  for Cloudflare, Fastly, and CloudFront only after the immediate peer is
  trusted.
- Hardened forwarded-header parsing for malformed values, IPv6, host:port,
  multi-hop chains, obfuscated identifiers, and spoofing attempts.
- Added credentialed CORS handling for exact frontend origins.
- Added preflight handling before auth and CSRF so browser CORS failures are
  deterministic.
- Hardened CSRF behavior:
  - browser mutations require `X-CSRF-Token`
  - verified API-key requests can bypass CSRF only on API-key-capable routes
  - `/webhooks/*` remains the server-to-server CSRF bypass namespace
- Added stricter session-only and API-key-capable route policy checks.
- Added middleware ordering tests for CORS, API-key auth, CSRF, session auth, URL
  path capture, request context, logging, and security headers.
- Added session-only rejection for Bearer credentials on sensitive account,
  auth, checkout, portal, webhook, and API-key management routes.
- Added safer cookie handling with configurable cookie prefixes for shared parent
  domains.
- Added consistent cookie clearing behavior across session, CSRF, login-attempt,
  password-reset grant, and OAuth state cookies.
- Added stronger security headers and Swagger-specific CSP handling.
- Added request-scoped sanitized config, nonce generation, request IDs, and
  structured request logging.

## Rate Limiting

- Added auth rate limiting for password login, magic-link send, login-attempt
  completion, forgot/reset password, and OAuth start/callback flows.
- Made general auth rate limiting failure-aware so successful auth flows do not
  consume failed-auth buckets.
- Added request-based recent-auth throttles for password confirmation and
  recent-auth magic-link sends.
- Added identity-aware buckets where the route has a usable email or
  login-attempt ID.
- Added rate-limit headers and `Retry-After` on limited responses.
- Added API-key rate limits:
  - per key
  - per user
  - failed auth by IP
  - failed auth by parseable key ID
- Added an in-memory limiter behind an interface so Redis/shared limiting can be
  added later without rewriting middleware.

## Billing And Subscriptions

- Consolidated billing around Stripe as the production provider.
- Added stronger subscription models for plans, intervals, status, entitlements,
  goal limits, and provider metadata.
- Hardened webhook processing for signed Stripe events, idempotency, stale-event
  handling, and provider-event ranking.
- Added provider-event persistence so duplicate and stale Stripe events do not
  blindly reapply state.
- Added safer checkout and portal error mapping for unavailable provider state,
  missing prices, and missing customer IDs.
- Added API-key-readable subscription access through
  `billing_subscription:read`.

## Goals And Product APIs

- Kept goals as the example product domain while making it API-key-capable.
- Added action-gated server-to-server access for goal reads and mutations.
- Hardened goal repository ownership scoping so reads, updates, deletes, and
  entry transitions stay bound to the authenticated user.
- Added goal limit behavior through subscription entitlements.
- Added tests around goal creation limits, entry completion/uncompletion rules,
  update ownership, and repository ordering.

## Content, SEO, And Newsletter

- Kept markdown-backed blog, docs, and legal content as backend JSON APIs rather
  than backend-rendered pages.
- Preserved SEO endpoints for backend-owned public routes:
  - `GET /robots.txt`
  - `GET /sitemap.xml`
- Kept newsletter signup as an API endpoint with normalized email input and
  `202 Accepted` behavior.
- Updated docs guidance so external frontend pages own rendering while the
  backend owns content parsing and API responses.

## Email And Storage Boundaries

- Split email into a clearer service package with production Resend and
  development no-op/logging behavior.
- Added dedicated email templates for auth, recent auth, password reset, email
  change, OAuth notifications, onboarding welcome, and account deletion.
- Kept newsletter audience configuration optional and surfaced configuration
  errors through service errors instead of live provider calls in tests.
- Required S3-compatible storage for avatar/file flows and kept object storage
  private behind backend routes.
- Added S3-compatible storage tests with fake clients for put/get/delete and
  bucket setup behavior.

## Database And Migrations

- Split migrations by dialect:
  - SQLite uses `TEXT` app timestamps.
  - PostgreSQL uses `TIMESTAMPTZ(0)` app timestamps.
- Standardized app-owned timestamps through `internal/timestamp` as RFC 3339 UTC
  strings with second precision at API boundaries.
- Removed DB-owned app timestamps such as `CURRENT_TIMESTAMP` defaults in favor
  of application-supplied normalized timestamps.
- Enforced canonical email ownership through the unique `users.primary_email`
  column without duplicate alias persistence.
- Added API-key persistence, login attempts, recent-auth session state, provider
  events, and stronger ownership-scoped repository methods.
- Added transaction-backed auth flows for account provisioning, email-change
  verification, password reset, and OAuth/session state transitions.
- Added owner-scoped repository methods for sessions, goals, files, profiles,
  subscriptions, API keys, and account mutations.
- Kept database constraints structural; app-owned enum/business values are owned
  by Go model logic.

## API Contracts, Errors, And Swagger Docs

- Added shared Problem Details JSON infrastructure with stable `code` fields for
  client behavior.
- Added request decoding helpers for JSON content type checks, unknown field
  rejection, malformed JSON, multiple JSON objects, query parsing, and
  merge-patch constraints.
- Added consistent response helpers for JSON, empty `202`, `204`, and internal
  error handling.
- Added validation that reports public JSON/query field names instead of Go
  struct internals.
- Added split Swagger surfaces:
  - `/docs/api/` for public API-key-capable docs
  - `/docs/session/` for non-production browser/session development docs
- Added contract tooling to verify OpenAPI/Bruno route coverage, security
  schemes, merge-patch schemas, avatar upload contracts, and secret hygiene.
- Added OpenAPI security scheme normalization for session cookies, CSRF, and
  Bearer API keys.
- Added Bruno coverage for auth, API keys, billing, goals, content, SEO, and
  session flows.

## Testing And Tooling

- Added focused tests around security boundaries, API contracts, repositories,
  services, external adapters, docs tooling, and rate limiting.
- Added migration-backed SQLite repository tests and optional Postgres migration
  compatibility hooks.
- Added repository integrity coverage for ownership scoping, token consumption,
  soft revocation, session deletion, webhook idempotency, and migration behavior.
- Added service business-rule coverage for auth, recent auth, OAuth, user
  deletion, goals, subscriptions, API keys, models, and rate limiting.
- Added external-boundary tests for Stripe, S3-compatible storage, and email
  templates without live provider calls.
- Added analyzer coverage for consumer-owned dependency interfaces.
- Added OpenAPI/Bruno contract tests to catch stale routes, missing security
  schemes, and checked-in secret values.
- Added `make` targets and lint configuration for repeatable local verification.
- Added project testing methodology in `AGENTS.md` so future test additions stay
  bug-hypothesis driven instead of coverage-driven.

## Operational Improvements

- Added stricter production configuration validation for secrets, CORS, cookies,
  OAuth state encryption, API-key pepper, Stripe, email, and storage.
- Added production-safe secret handling so sensitive config is not exposed
  through public config or logs.
- Added stronger `.env.example` coverage for production-required values and
  local defaults.
- Added private S3-compatible avatar storage with backend-streamed file access.
- Added conditional avatar responses with cache metadata for efficient refetches.
- Added configurable observability through structured logging, optional Sentry,
  and optional analytics configuration.
- Added generated docs verification and contract tooling as part of the normal
  developer workflow.
- Added Dockerfile and make-target cleanup so common tasks are discoverable
  through `make`.
- Removed backend-rendered UI assumptions; the backend now cleanly supports any
  external frontend through same-site proxying.
