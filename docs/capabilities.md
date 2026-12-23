---
title: "Capability Inventory"
description: "Developer-facing inventory of reusable backend capabilities"
order: 2
---

# Capability Inventory

Use this inventory before specializing the boilerplate.
Classify each subsystem as keep, replace, or remove; trace its code, commands, runtime assets, deployment references, migrations, content, OpenAPI, and Bruno coverage before deletion.
A product requirement's silence is not authorization to remove reusable platform or operational capabilities.

## Authentication And Identity

- Provisions accounts only after browser-bound email-code or OAuth email proof succeeds; requesting a code does not create an unverified user.
- Uses `users.email` as the sole email authentication and ownership boundary; OAuth provider email remains metadata and never becomes an email login alias.
- Keeps OAuth identity bound to the provider's stable subject rather than its mutable email.
- Verifies Google identity from a signed OIDC ID token through provider-neutral discovery and JWKS (issuer, audience, `azp`, expiry, PKCE, and state-bound nonce), and requires GitHub's verified primary email before account creation or linking.
- Resolves concurrent email-code, OAuth, and email-change claims transactionally so one email cannot silently belong to multiple accounts.
- Uses code-only email challenges that require an HttpOnly initiating-browser secret, preventing scanners or email contents alone from authenticating.
- Routes callback outcomes through stable frontend handoffs (`/auth/complete` and `/auth/recent/complete`) with typed, client-safe error codes.
- Simplifies mutation contracts: onboarding and password changes return `204`; email-change initiation returns `202`.

## Sessions And Recent Auth

- Issues five-minute signed access tokens (ML-DSA-44 by default) and rotating opaque refresh tokens in HttpOnly cookies; session rows store only refresh-token hashes.
- Detects refresh-token reuse after a short grace window for concurrent tabs and deletes the affected session.
- Publishes verification keys at `/.well-known/jwks.json` and RFC 8414 metadata so other services can verify users offline.
- Verifies ordinary routes by signature alone; recent-auth routes and `GET /v1/session` read the session row so revocation of sensitive access is immediate.
- Exposes recent-auth freshness and `refresh_required` through `GET /v1/session` so frontends can gate sensitive controls and refresh before treating users as signed out.
- Supports recent-auth confirmation with password, a session-bound email code, or an already-connected OAuth identity.
- Tracks recent-auth freshness independently from session creation, allowing identity confirmation without creating a session; confirmation reissues the access token with a current `auth_time`.
- Requires recent auth for sensitive operations including account deletion, email changes, password and OAuth method changes, API-key management, and session deletion.
- Adds account APIs to list active browser sessions and delete an owned session; deleting the current session also clears its auth cookies.
- Loads signing keys from PKCS #8 PEM env values or files, supports retired verification keys for rotation, and ships `make access-token-key`.
- Uses authenticated session context for logout and session deletion rather than re-reading raw credentials.

## API Credentials

- Adds account-owned server-to-server API keys for explicitly approved product and account-read routes.
- Displays each raw secret once and stores only an HMAC-SHA256 digest protected by a dedicated `API_KEY_HASH_PEPPER`.
- Uses a parseable `gbp_<key_id>_<base32_secret>_<checksum>` format for efficient lookup and malformed-key rejection.
- Supports immutable action grants: `account:read`, `billing_subscription:read`, `goals:read`, and `goals:write` (`goals:write` implies read).
- Enforces an explicit route allowlist so API keys cannot inherit access to browser-only account and security endpoints.
- Supports optional IP allowlists, expiry, not-before controls, usage metadata, and per-key/per-user throttling.
- Returns standard Bearer challenges and Problem Details errors for invalid credentials and insufficient actions.
- Publishes a dedicated API-key Scalar reference at `/docs/api/`.

## Request Security And Middleware

- Resolves client IPs through deployment-specific trusted proxy CIDRs; forwarded, Cloudflare, Fastly, and CloudFront headers are ignored unless the immediate peer is trusted.
- Handles malformed forwarded values, IPv4/IPv6, host-port forms, obfuscated hops, and multi-proxy chains without trusting attacker-selected headers.
- Enforces exact-origin credentialed CORS and handles preflight before authentication and CSRF.
- Requires CSRF tokens for browser mutations; verified API keys bypass CSRF only on allowlisted routes, while the reserved `/webhooks/*` namespace relies on provider signature verification.
- Carries the caller as one principal whose credential kind separates browser-session and API-key authorization, so a populated subject cannot accidentally broaden machine access.
- Rejects Bearer credentials on session-only security, account, checkout, portal, webhook, and API-key management routes.
- Standardizes secure cookie creation and clearing across access and refresh tokens, CSRF, email challenges, password-reset grants, and OAuth state.
- Adds CSP, frame, content-type, referrer, and permissions headers, with a constrained policy for the Scalar API reference.
- Adds request IDs, sanitized request-scoped configuration, CSP nonces, and structured request logging without exposing secrets.

## Rate Limiting

- Makes general auth throttling failure-aware: successful password, email-code, reset, and OAuth flows do not consume failed-auth capacity.
- Adds separate request-based limits for recent-auth password checks and email-code sends.
- Uses IP plus available identity signals such as normalized email or challenge ID to reduce trivial bucket bypasses.
- Limits API-key traffic per key and per user, with failed-auth buckets by IP and parseable key ID.
- Returns `429`, `Retry-After`, and rate-limit metadata consistently.
- Keeps limiter storage behind an interface so a shared Redis implementation can replace the initial in-memory backend.

## Billing And Product APIs

- Consolidates production billing on Stripe while retaining the provider interface and registry as an infrastructure boundary.
- Models plans, intervals, status, entitlements, goal limits, and provider metadata explicitly.
- Verifies webhook signatures and handles duplicate, stale, and out-of-order events through persisted event IDs and event ranking.
- Maps checkout and portal failures cleanly for missing prices, customers, or provider configuration.
- Makes subscription state available to API keys only through `billing_subscription:read`.
- Keeps goals as the example product domain, with owner-scoped reads, mutations, entry transitions, and subscription-based limits.
- Exposes goals to API keys through `goals:read` and `goals:write` without weakening browser ownership checks.
- Keeps blog, docs, legal, newsletter, robots, and sitemap behavior as backend APIs for frontend-owned rendering.

## Database And Transactions

- Splits migrations by dialect: SQLite stores normalized timestamps as `TEXT`; PostgreSQL uses `TIMESTAMPTZ(0)`.
- Standardizes application timestamps through `internal/timestamp` as RFC 3339 UTC with second precision.
- Supplies application-owned timestamps explicitly instead of relying on database `CURRENT_TIMESTAMP` defaults.
- Adds persistence for OAuth identities, API keys, browser-bound email challenges, recent-auth state, and Stripe provider events.
- Makes account provisioning, email-change verification, password reset, and OAuth/session transitions transactional.
- Enforces user ownership in repository SQL for sessions, goals, files, profiles, subscriptions, API keys, and account mutations.
- Keeps database constraints structural while Go owns app-level enum and business validation.

## API Contracts And Developer Tooling

- Standardizes API failures on Problem Details JSON with stable `code` values for client behavior.
- Centralizes strict JSON decoding, content-type enforcement, unknown-field rejection, query parsing, merge-patch constraints, validation, and empty responses.
- Reports public JSON/query field names and safe messages rather than Go internals or wrapped errors.
- Splits generated OpenAPI into `/docs/api/` for API-key consumers and non-production `/docs/session/` for browser/session development, presented through Scalar.
- Verifies OpenAPI and Bruno route coverage, security schemes, merge-patch schemas, multipart uploads, environment secrets, and generated-output stability.
- Provides Bruno examples for auth, sessions, API keys, billing, goals, content, and SEO flows.
- Enforces consumer-owned dependency interfaces with a repository analyzer to keep service and handler contracts narrow.
- Separates identity (`internal/identity`, its SQL in `internal/identity/store`) from product code, enforced by `depguard` import rules and a table-ownership test, so identity can later move to its own auth server.

## Testing And Operations

- Adds bug-hypothesis-driven coverage across middleware security boundaries, API contracts, repositories, services, provider adapters, and tooling.
- Uses real SQLite migrations for repository tests, with optional environment-gated PostgreSQL compatibility tests.
- Covers ownership isolation, one-time credential consumption, auth state transitions, rate-limit behavior, webhook idempotency, and migration up/down behavior.
- Tests Stripe, S3-compatible storage, and email behavior with fakes or local servers instead of live credentials.
- Validates production configuration for OAuth, cookies, CORS, API-key hashing, Stripe, email, storage, and secrets.
- Keeps storage private behind backend routes and supports conditional avatar responses for efficient caching.
- Provides structured logging with optional Sentry error tracking while sanitizing exposed configuration and logs.
- Stamps every log line with `service`, `env`, and the request's `trace_id` and `span_id`, and ships OpenTelemetry request and background-job traces, database spans named by operation and table, outbound call spans, and HTTP metrics labelled by route pattern over OTLP when an endpoint is configured; a missing or unreachable collector never affects requests.
- Routes `AGENTS.md` to scoped implementation and operational guidance.
