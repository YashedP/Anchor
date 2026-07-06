---
title: "Account API Keys Plan"
description: "Implementation plan for account-owned server-to-server API keys"
order: 99
---

# Account API Keys Plan

## Goal

Add user-owned, server-to-server API keys for selected product and account-readable endpoints.

The intended caller is another backend service, trusted automation, or internal/offshoot product owned by the account user. This is not a public third-party OAuth platform, not delegated multi-user consent, and not a replacement for browser session authentication.

## Product Decision

Build a robust but simple account-owned API-key system.

Included:

- Account-owned API keys created by a signed-in human.
- Recent human authentication required for creating, revoking, or changing API keys.
- One-time secret display.
- Strong opaque key format with a key ID.
- Hashed key storage, preferably with an application-level hash pepper.
- Token lifetime controls.
- Optional IP allowlist restrictions.
- Basic usage visibility.
- Robust per-key and failed-auth rate limiting.
- RFC-style bearer authentication errors where useful.
- Coarse access groups for selected endpoints.

Declined for this product scope:

- Endpoint-by-endpoint fine-grained permission systems.
- RBAC roles or reusable permission-role management.
- Per-resource boundaries such as per-goal, per-project, or per-tenant grants.
- OAuth clients, redirect URIs, consent screens, authorization codes, or refresh tokens.
- Separate application/client registration metadata.
- Secret-scanning partner automation.
- Idempotency-key support unless machine write workflows prove they need it.

## Internal Product Use Case

Internal or offshoot products should use user-owned API keys when they are meant to act as a specific user. This keeps authorization aligned with the existing user-scoped repository model.

Do not add service credentials unless a future service needs to operate outside one user's account, such as cross-user admin jobs, billing reconciliation, or internal system endpoints.

## Current Architecture

The backend is already layered as:

```text
HTTP request
  -> Handler
  -> Service
  -> Repository
  -> Database
```

Relevant current behavior:

- Routes live in `internal/routes/routes.go`.
- Browser auth uses `session_id` HttpOnly cookies.
- `AuthMiddleware` validates the session cookie and sets `user_id`, `session_id`, and auth kind in request context.
- `RequireAPIAuth` authorizes protected routes from auth context; onboarding is exposed as frontend UX state, not enforced as a backend route gate.
- CSRF middleware requires `X-CSRF-Token` for state-changing `/api/*` requests except `/webhooks/*`.
- CORS currently allows `Content-Type`, `X-CSRF-Token`, and `Accept`, but not `Authorization`.
- Product repositories, especially goals, already scope reads and writes by `user_id`.
- The OpenAPI contract tool currently knows only `SessionCookie` and `CSRFToken` security schemes.

API keys should integrate as a second authentication source that populates the same `user_id` context while preserving a distinction between browser sessions and machine credentials.

## Build Phase Architecture

Build API keys as a second authentication path for selected routes.

Browser-session flow stays:

```text
session_id cookie
  -> CSRF validation for mutations
  -> session auth middleware
  -> user_id + session_id context
  -> route handler
```

API-key flow:

```text
Authorization: Bearer <api_key>
  -> API-key auth middleware
  -> user_id + api_key_id + actions context
  -> CSRF bypass only because API-key auth succeeded
  -> route handler
```

### New Routes

API-key management routes:

```text
GET    /api/v1/account/api-keys?limit=25&cursor=0&status=active
POST   /api/v1/account/api-keys
PATCH  /api/v1/account/api-keys/{id}
DELETE /api/v1/account/api-keys/{id}
```

List query params:

- `limit`: page size, default `25`, min `1`, max `100`
- `cursor`: offset cursor, default `0`
- `status`: `active`, `revoked`, or `all`; defaults to `active`

The frontend can use `status=revoked` for revoked-key history and `status=all`
for a combined account audit view.

Requirements:

- Browser-session authenticated.
- CSRF protected.
- Recent-auth protected.
- Scoped to the current `user_id`.
- `DELETE` soft-revokes; it does not physically delete the key row.
- `POST` returns the raw key exactly once.
- `GET` and `PATCH` never return raw secrets or hashes.

Machine-safe account route:

```text
GET /api/v1/me
```

Requirements:

- Accepts browser session auth or API-key auth.
- Requires `account:read` for API-key callers.
- Returns stable user/profile/subscription/entitlement data.
- Does not replace `GET /api/v1/session`.

### Existing Routes To Make API-Key-Capable

Product routes:

```text
GET    /api/v1/goals                                  goals:read
POST   /api/v1/goals                                  goals:write
GET    /api/v1/goals/{id}                             goals:read
PATCH  /api/v1/goals/{id}                             goals:write
DELETE /api/v1/goals/{id}                             goals:write
POST   /api/v1/goals/{id}/entries/{step}/complete     goals:write
PATCH  /api/v1/goals/{id}/entries/{step}              goals:write
DELETE /api/v1/goals/{id}/entries/{step}              goals:write
```

Account-readable route:

```text
GET /api/v1/billing/subscription  billing_subscription:read
```

`goals:write` implies `goals:read`.

### Routes That Stay Session-Only

These routes should not accept API-key auth:

```text
GET    /api/v1/session
POST   /api/v1/auth/*
GET    /api/v1/auth/login-attempts/{id}
PATCH  /api/v1/profile/name
PATCH  /api/v1/account/email
POST   /api/v1/account/password
POST   /api/v1/account/password/set
DELETE /api/v1/account/password
GET    /api/v1/account/sign-in-methods
POST   /api/v1/account/oauth/{provider}/connect
DELETE /api/v1/account/oauth/{provider}
GET    /api/v1/account/avatar
POST   /api/v1/account/avatar
DELETE /api/v1/account/avatar
DELETE /api/v1/account
POST   /api/v1/billing/checkout
GET    /api/v1/billing/portal
POST   /webhooks/payment/{provider}
```

Reason: these routes depend on browser cookies, mutate account security state, require recent human authentication, create payment/browser redirect flows, or have their own provider authentication model.

### Route Wrapping

Keep existing session wrappers and add an API access wrapper.

Conceptual shape:

```go
api.Handle(middleware.RequireAPIAuth(
    middleware.RequireAPIAccess(model.APIActionGoalsRead, goal.APIGoals),
))
```

Behavior:

- Browser session requests pass `RequireAPIAccess`.
- API-key requests must include the required action.
- `RequireAPIRecentAuth` must continue to require a real `session_id`.

### Middleware Order

Use this order:

```text
CORS
RequestContext
Config
NonceMiddleware
SecurityHeaders
RequestLogging
APIKeyAuthMiddleware
CSRFProtection
AuthMiddleware
WithURLPath
```

Reason:

- API-key auth must run before CSRF so CSRF can skip only verified API-key requests.
- Session auth can stay after CSRF so browser mutations keep proving CSRF before session-backed handlers run.
- `APIKeyAuthMiddleware` should ignore requests with no bearer credential.
- `AuthMiddleware` should continue handling browser sessions.

### Request Context

Add context keys:

```text
auth_kind
api_key_id
api_key_actions
```

Values:

```text
auth_kind = "" | "session" | "api_key"
api_key_id = "<api key row id>"
api_key_actions = ["goals:read", "account:read"]
```

For session auth:

- Set `auth_kind = "session"`.
- Continue setting `session_id` and `user_id`.

For API-key auth:

- Set `auth_kind = "api_key"`.
- Set `api_key_id`, `api_key_actions`, and `user_id`.
- Do not set `session_id`.

This keeps recent-auth routes from accidentally accepting API-key callers.

### New Code Units

Models:

- `internal/model/api_key.go`

Repository:

- `internal/repository/api_key.go`

Service:

- `internal/service/api_key.go`

Handlers:

- `internal/handler/api_key.go`
- `internal/handler/me.go`

Middleware:

- API-key auth middleware in `internal/middleware/auth.go` or a focused `internal/middleware/api_key_auth.go`
- access-group helper in `internal/middleware/auth.go`
- CSRF adjustment in `internal/middleware/csrf.go`
- CORS header update in `internal/middleware/cors.go`

Rate limiting:

- `internal/ratelimit/limiter.go`
- `internal/ratelimit/memory.go`

Composition:

- Wire repository, service, handler, middleware dependencies, and limiter in `internal/app/app.go`.
- Register routes and wrappers in `internal/routes/routes.go`.

### Layer Responsibilities

Handler responsibilities:

- Parse path/query/body input.
- Validate DTOs.
- Return JSON or Problem Details.
- Never hash keys directly.
- Never enforce SQL ownership directly.

Service responsibilities:

- Generate API keys.
- Parse key format.
- Validate checksum.
- Hash presented keys with configured strategy.
- Validate lifetime/status/IP allowlist.
- Validate access group values.
- Build one-time create responses.
- Decide when usage metadata is stale enough to update.

Repository responsibilities:

- Create key rows.
- List key metadata by owner `user_id`.
- Lookup by `key_id`.
- Update metadata by `id + user_id`.
- Soft revoke by `id + user_id`.
- Update `last_used_*` when stale.

Middleware responsibilities:

- Parse bearer credentials.
- Call service verification.
- Populate request context.
- Enforce API-key rate limits.
- Write bearer-compatible errors.

### Build Sequence

1. Add config for `API_KEY_HASH_PEPPER` and API-key rate-limit settings.
2. Add migration and model.
3. Add repository.
4. Add service for generation, parsing, hashing, verification, lifetime checks, IP checks, and usage metadata.
5. Add API-key auth middleware.
6. Add context keys and access-group authorization helper.
7. Add API-key rate limiter behind an interface.
8. Update CSRF to skip only verified API-key requests.
9. Add API-key management handler/routes.
10. Add `GET /api/v1/me`.
11. Add API-key access wrappers to selected goals and billing subscription routes.
12. Update CORS allowed headers for `Authorization` if direct cross-origin bearer calls are supported.
13. Update Swagger annotations, generated docs, OpenAPI contract verifier, and Bruno requests.
14. Add repository, service, middleware, and representative route tests.
15. Run project verification commands.

## Non-Goals

- No frontend implementation in this repository.
- No stateless browser token sessions.
- No API-key access to sensitive account security operations.
- No API-key access to payment checkout or billing portal flows.
- No API-key access to webhooks.

## Key Format

Use an opaque key with a parseable key ID and checksum.

Example shape:

```text
gbp_<key_id>_<base32_secret>_<checksum>
```

Field meaning:

- `gbp`: product prefix.
- `key_id`: public lookup identifier, not secret.
- `base32_secret`: high-entropy random secret.
- `checksum`: short checksum to reject malformed keys before database lookup.

Requirements:

- Concrete format: `^gbp_ak[0-9a-f]{18}_[A-Z2-7]{52}_[0-9a-f]{8}$`.
- Generate `base32_secret` from 32 crypto-random bytes using standard base32 without padding.
- Do not include a visible environment marker in the key. Environment isolation comes from separate databases and distinct `API_KEY_HASH_PEPPER` values.
- Compute checksum as the first 4 bytes of `SHA256(gbp_<key_id>_<base32_secret>)`, hex encoded.
- Never log the full key.
- Never store the full key.
- Show the full key only in the create response.
- Store `key_prefix` for user-visible identification.
- Store `key_id` separately for efficient lookup.
- Keep enough entropy in `secret` that brute force is unrealistic.

## API Key Hash Pepper

`API_KEY_HASH_PEPPER` is an application secret used when hashing API keys.

Instead of storing:

```text
SHA256(raw_api_key)
```

store:

```text
HMAC_SHA256(API_KEY_HASH_PEPPER, raw_api_key)
```

Why:

- If the database leaks, the attacker cannot validate guessed API keys without also having the pepper.
- It adds protection beyond a plain unsalted SHA-256 hash.
- It is similar in spirit to a server-side password pepper, but used for API-key hashing.

Operational rules:

- The pepper must come from environment/config, not the database.
- Do not log it.
- Do not expose it through sanitized config.
- Losing or rotating it without a migration strategy invalidates existing API keys.
- Store `hash_version` so future hash strategy changes are possible.

If the project does not want another production secret, plain SHA-256 is simpler, but peppered HMAC is the more robust default.

## Data Model

Use one primary table. Do not model separate applications or client registrations.

Proposed table: `api_keys`

SQLite stores app-owned timestamps as RFC 3339 UTC `TEXT`; Postgres stores the same app-owned instants as `TIMESTAMPTZ(0)`.

```sql
CREATE TABLE api_keys (
    id TEXT PRIMARY KEY,
    key_id TEXT UNIQUE NOT NULL,
    user_id TEXT NOT NULL,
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
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    CHECK (status IN ('active', 'revoked', 'expired', 'suspended'))
);

CREATE INDEX idx_api_keys_user_id ON api_keys(user_id);
CREATE INDEX idx_api_keys_key_id ON api_keys(key_id);
CREATE INDEX idx_api_keys_status ON api_keys(status);
CREATE INDEX idx_api_keys_expires_at ON api_keys(expires_at);
```

For Postgres, these timestamp columns use `TIMESTAMPTZ(0)` instead of `TEXT`: `not_before`, `expires_at`, `revoked_at`, `last_used_at`, `created_at`, and `updated_at`.

Use `actions`, not endpoint-by-endpoint permissions or RBAC roles.

Create contract:

```json
{
  "name": "Internal worker",
  "actions": ["goals:write", "account:read", "billing_subscription:read"],
  "expires_at": null,
  "not_before": null,
  "ip_allowlist": ["203.0.113.10/32"]
}
```

Raw action IDs are backend/API concepts. Frontend screens can present clearer
labels such as "Manage goals" while storing `goals:write`.

Proposed actions:

| Action | Frontend label | Meaning |
| --- | --- | --- |
| `account:read` | Read account summary | Read machine-safe user, profile, onboarding, and entitlement/account summary data. |
| `billing_subscription:read` | Read subscription | Read billing subscription status, plan, interval, and subscription metadata. |
| `goals:read` | Read goals | List and view goals and goal entries. |
| `goals:write` | Manage goals | Create, update, delete, complete, edit, and uncomplete goals or goal entries. |

Action implications:

- `goals:write` includes `goals:read`.
- `account:read` and `billing_subscription:read` are independent.
- No other action implies another action.

Endpoint action map:

```text
GET    /api/v1/me                                      account:read
GET    /api/v1/billing/subscription                    billing_subscription:read
GET    /api/v1/goals                                  goals:read
GET    /api/v1/goals/{id}                             goals:read
POST   /api/v1/goals                                  goals:write
PATCH  /api/v1/goals/{id}                             goals:write
DELETE /api/v1/goals/{id}                             goals:write
POST   /api/v1/goals/{id}/entries/{step}/complete     goals:write
PATCH  /api/v1/goals/{id}/entries/{step}              goals:write
DELETE /api/v1/goals/{id}/entries/{step}              goals:write
```

Implementation notes:

- Store normalized, deduplicated, sorted action values in an `actions` JSON array
  column compatible with SQLite and Postgres.
- Validate create requests require at least one known action.
- Keep actions creation-only. `PATCH /api/v1/account/api-keys/{id}` must reject
  `actions`; authority changes require creating a new key and revoking the old key.
- Add `APIActionAllows(actions, requiredAction)` with only the documented
  implication rules.
- Store actions in API-key auth context and check one required action per
  API-key-capable route.
- Keep API-key route allowlisting mandatory. A valid API key must still be rejected
  on session-only routes.
- Keep key format, hashing, pepper, expiry, IP allowlist, status, usage metadata,
  and rate-limit behavior unchanged.

Test coverage should prove action normalization, empty/unknown action
rejection, `goals:write` read/write behavior, `goals:read` write denial,
`account:read` and `billing_subscription:read` independence, patch immutability,
secret/hash non-disclosure, session-only route rejection, and OpenAPI/Bruno
contract drift from `actions`.

## Token Lifetime Controls

Support key validity windows:

- `not_before`: key is invalid before this time.
- `expires_at`: key is invalid after this time.
- `status`: active, revoked, expired, or suspended.

Creation should support an optional expiration. The backend should validate expiration on every API-key-authenticated request.

List responses should show:

- status
- created time
- expiration time
- last used time
- key prefix
- access group
- IP allowlist presence

Expired keys should fail authentication with `401 unauthorized`.

## Optional IP Restrictions

Support an optional per-key IP allowlist.

Rules:

- Store CIDR values, not arbitrary strings.
- Validate CIDRs at create/update time.
- Resolve request IP through the existing trusted proxy resolver.
- Enforce the allowlist after the key is authenticated and before endpoint handling.
- Empty allowlist means no IP restriction.
- Failed IP allowlist checks should return `401 invalid_token` or `403 forbidden`; prefer one consistent response to avoid leaking key validity.

This is optional per key. Most users should not need to configure it.

## Usage Visibility

Expose lightweight usage data in API-key list responses:

- `last_used_at`
- `last_used_ip`
- `last_used_user_agent`
- `created_at`
- `expires_at`
- `status`
- `key_prefix`
- `actions`

Update `last_used_*` on a coarse interval, not on every request. A good implementation updates only when the previous value is stale enough to matter.

Do not add request-count analytics unless product requirements need it. Counts usually require a separate aggregate table or metrics system and are not needed for basic visibility.

## Rate Limiting

API keys need their own limiter. The current auth limiter is IP-based and aimed at login flows, so it is not enough for server-to-server API traffic.

Use layered limits:

- Per-key authenticated request limit.
- Per-user aggregate API-key limit.
- Failed-auth limit by IP and by presented `key_id` when parseable.
- Optional global emergency limit.

Implementation rules:

- Key limits should use `api_key_id` after authentication.
- Failed-auth limits should not require a valid key.
- Return `429` with `Retry-After`.
- Include rate-limit response headers for successful and rejected authenticated requests if feasible:
  - `RateLimit-Limit`
  - `RateLimit-Remaining`
  - `RateLimit-Reset`
- Keep rate-limit config centralized.
- Avoid database writes for every request.

Storage strategy:

- In-memory token buckets are acceptable for single-instance deployments and tests.
- The initial in-memory backend is process-local. Restarting the app clears counters, and multi-instance deployments keep separate counters per instance.
- Distributed deployments need a shared store such as Redis, Valkey, a managed rate-limit service, or an API gateway limiter.
- Shared limiter state must cover all API-key limit buckets:
  - successful per-key request limits;
  - successful per-user aggregate request limits;
  - failed-auth limits by client IP;
  - failed-auth limits by parseable `key_id`.
- The limiter should be behind an interface so the app can start with in-memory and move to a shared backend without changing handlers.

Suggested package shape:

```text
internal/ratelimit
  limiter.go
  memory.go
```

Suggested middleware behavior:

```text
request
  -> parse bearer key_id if present
  -> failed-auth prelimit by IP/key_id for invalid credentials
  -> authenticate API key
  -> enforce per-key and per-user limits
  -> handle route
```

For invalid bearer credentials, limit before expensive database or hash work when enough information is available.

## API-Key Management Endpoints

These endpoints remain browser-session authenticated, CSRF protected, and recent-auth protected.

```text
GET    /api/v1/account/api-keys
POST   /api/v1/account/api-keys
PATCH  /api/v1/account/api-keys/{id}
DELETE /api/v1/account/api-keys/{id}
```

Patch request:

```json
{
  "name": "Updated reporting service",
  "expires_at": null,
  "not_before": null,
  "ip_allowlist": ["203.0.113.10/32"]
}
```

Patch uses merge-patch semantics for mutable metadata only. It must reject `actions`; authority changes require creating a new key and revoking the old key.

Create request:

```json
{
  "name": "Reporting service",
  "actions": ["goals:read", "account:read"],
  "expires_at": null,
  "not_before": null,
  "ip_allowlist": ["203.0.113.10/32"]
}
```

Create response:

```json
{
  "api_key": {
    "id": "uuid",
    "name": "Reporting service",
    "key_id": "ak000000000000000001",
    "key_prefix": "gbp_ak000000000000000001",
    "actions": ["account:read", "goals:read"],
    "status": "active",
    "expires_at": null,
    "not_before": null,
    "last_used_at": null,
    "created_at": "2026-07-05T15:19:23Z"
  },
  "secret": "gbp_ak000000000000000001_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA_5ef53fa9"
}
```

List responses must never include `secret`, `key_hash`, or hash material.

## Machine-Safe Resource Endpoints

The following endpoints should support either browser session auth or API-key auth.

Product endpoints:

```text
GET    /api/v1/goals                    goals:read
POST   /api/v1/goals                    goals:write
GET    /api/v1/goals/{id}               goals:read
PATCH  /api/v1/goals/{id}               goals:write
DELETE /api/v1/goals/{id}               goals:write
POST   /api/v1/goals/{id}/entries/{step}/complete  goals:write
PATCH  /api/v1/goals/{id}/entries/{step}            goals:write
DELETE /api/v1/goals/{id}/entries/{step}            goals:write
```

Account-readable endpoints:

```text
GET /api/v1/me                    account:read
GET /api/v1/billing/subscription  billing_subscription:read
```

Prefer adding `GET /api/v1/me` instead of reusing `GET /api/v1/session`. The existing session endpoint is browser boot state and CSRF-oriented.

Proposed `GET /api/v1/me` response:

```json
{
  "user": {
    "id": "uuid",
    "email": "user@example.com",
    "email_verified_at": "2026-07-05T15:19:23Z",
    "created_at": "2026-07-05T15:19:23Z"
  },
  "profile": {
    "id": "uuid",
    "user_id": "uuid",
    "name": "User",
    "created_at": "2026-07-05T15:19:23Z",
    "updated_at": "2026-07-05T15:19:23Z"
  },
  "subscription": {
    "plan_id": "free",
    "status": "active"
  },
  "entitlements": {
    "goal_limit": 3,
    "can_export": false,
    "priority_support": false
  }
}
```

## Session-Only Endpoints

These should not accept API-key auth:

- `GET /api/v1/session`
- all login, logout, password, forgot-password, reset-password, magic-link, and OAuth endpoints
- email change
- password set/change/remove
- OAuth connect/disconnect
- avatar upload/delete
- account deletion
- billing checkout
- billing portal
- webhooks

Reason: these either depend on browser cookies, mutate sign-in methods, require recent human authentication, or create browser/payment-provider redirect flows.

## Auth Middleware Plan

Add an API-key auth service and middleware.

Suggested flow:

1. Parse `Authorization`.
2. Require `Bearer` scheme.
3. Reject empty, malformed, query-string, or duplicate credentials.
4. Parse and validate key format.
5. Validate checksum.
6. Extract `key_id`.
7. Look up the key by `key_id`.
8. Hash the presented raw key with the configured hash strategy.
9. Constant-time compare against stored hash.
10. Reject revoked, suspended, not-yet-valid, or expired keys.
11. Enforce optional IP allowlist.
12. Set context:
    - `user_id`
    - `auth_kind = "api_key"`
    - `api_key_id`
    - `api_key_actions`
13. Update usage metadata on a coarse interval.
14. Enforce API-key rate limits.

Keep `SessionID` empty for API-key requests so recent-auth checks cannot accidentally pass.

Middleware ordering must allow CSRF to skip only after API-key auth has been validated. Prefer moving API-key auth before CSRF and keeping session cookie auth after CSRF.

## Authorization Helpers

Add access-group-aware wrappers alongside existing middleware:

```go
RequireAPIAuth
RequireAPIAccess(model.APIActionGoalsRead)
RequireAPIAccess(model.APIActionGoalsWrite)
RequireAPIAccess(model.APIActionAccountRead)
RequireAPIAccess(model.APIActionBillingSubscriptionRead)
```

Behavior:

- Browser sessions can continue using route-level session authorization for existing frontend behavior.
- API-key requests must pass required access-group checks.
- Recent-auth routes must continue to require a real session.

One practical shape:

- `RequireAPIAccess(action, next)` allows browser sessions and checks access only when `auth_kind == "api_key"`.
- `RequireAPIAuth(next)` continues to require either a browser session or verified API-key auth context.
- `goals:write` should imply `goals:read`.

## Bearer Error Responses

Use Problem Details for response bodies, and include `WWW-Authenticate` headers for bearer auth failures where useful.

Examples:

```text
WWW-Authenticate: Bearer error="invalid_token"
WWW-Authenticate: Bearer error="insufficient_scope"
```

Recommended mapping:

- Missing bearer key on an API-key-capable endpoint with no valid session: `401 unauthorized`.
- Malformed bearer key: `401 invalid_token`.
- Unknown key: `401 invalid_token`.
- Revoked key: `401 invalid_token`.
- Expired key: `401 invalid_token`.
- IP allowlist failure: `401 invalid_token` or `403 forbidden`, consistently.
- Known route that does not accept API keys: `403 api_key_not_allowed`.
- Unknown route: normal `404 not_found`.
- Insufficient access group: `403 forbidden` with `insufficient_scope`.
- Rate limited: `429 rate_limited` with `Retry-After`.

Do not expose whether a specific key exists.

## CSRF And CORS

CSRF:

- Browser session mutations keep requiring `X-CSRF-Token`.
- Valid API-key requests skip CSRF because they do not use ambient browser cookies.
- Do not create a broad `/api/*` CSRF bypass.
- Keep `/webhooks/*` behavior separate from API-key behavior.

CORS:

- Add `Authorization` to allowed request headers if direct cross-origin bearer calls are supported.
- Prefer server-to-server calls where CORS is irrelevant.
- Do not use wildcard credentialed CORS.
- Consider not setting `Access-Control-Allow-Credentials: true` for pure bearer-token API surfaces if CORS handling is split by auth mode.

## Files To Add Or Change

Models:

- `internal/model/api_key.go`

Repositories:

- `internal/repository/api_key.go`

Services:

- `internal/service/api_key.go`

Handlers:

- `internal/handler/api_key.go`
- `internal/handler/me.go`

Middleware:

- `internal/middleware/auth.go`
- `internal/middleware/csrf.go`
- `internal/middleware/cors.go`
- API-key rate-limit middleware/package

Routing and wiring:

- `internal/app/app.go`
- `internal/routes/routes.go`

Configuration:

- `API_KEY_HASH_PEPPER`
- API-key rate-limit settings

Database:

- new goose migration under `internal/db/migrations`

Docs and contracts:

- Swagger annotations in handlers
- generated `docs/api_swagger.json`
- generated `docs/api_swagger.yaml`
- generated `docs/session_swagger.json`
- generated `docs/session_swagger.yaml`
- `internal/tools/openapicontract/contract.go`
- Bruno requests under `../bruno`
- feature docs after implementation

Tests:

- repository tests for create/list/revoke/lookup
- service tests for key generation, format parsing, checksum validation, peppered hashing, one-time secret response, revocation, expiry, and access group validation
- middleware tests for bearer parsing, invalid credentials, IP allowlist checks, context population, CSRF bypass, rate limiting, and no raw-key logging
- handler or route tests for selected endpoints with and without access

## OpenAPI Plan

Add a new security scheme:

```yaml
BearerAPIKey:
  type: http
  scheme: bearer
  bearerFormat: opaque
```

Selected machine-safe endpoints should document session or bearer authentication. Mutations should show:

- browser path: `SessionCookie` and `CSRFToken`
- machine path: `BearerAPIKey`

The contract verifier must be updated so `make docs` accepts the new scheme and validates route coverage.

## Bruno Plan

Add environment variable:

```text
api_key=
```

Add requests for:

- list API keys with `status=active`, `status=revoked`, and `status=all`
- create API key
- revoke API key
- get current machine-safe account (`GET /api/v1/me`)
- call goals endpoints using bearer auth
- call billing subscription using bearer auth

Do not store real production API keys in Bruno files.

## Deferred Improvements

The following are intentionally declined for now but can be revisited if product requirements change.

Fine-grained permissions:

- Per-endpoint or per-action permissions such as `goals:create`, `goals:update`, `billing:read`, and `profile:read`.
- Reason declined: coarse access groups are enough for the boilerplate and most products.

Resource boundaries:

- Restricting a key to specific goals, organizations, tenants, projects, or resource IDs.
- Reason declined: current product model is account-owned and user-scoped; resource grants add complexity without a current requirement.

OAuth-style delegated app platform:

- OAuth clients, redirect URIs, consent screens, authorization codes, refresh tokens, PKCE, and third-party app review.
- Reason declined: the target use case is trusted server-to-server automation owned by the account.

Application metadata:

- Separate app/client records, app icons, websites, callback URLs, publisher identity, or review state.
- Reason declined: keys do not need to represent external applications.

Secret-scanning partner integration:

- Public leak intake, automatic partner validation, and automatic external revocation notifications.
- Reason declined: useful for large platforms, not required for this boilerplate.

Idempotency keys:

- `Idempotency-Key` support for machine writes.
- Reason declined: useful if external clients retry non-idempotent writes heavily, but not required yet.

Usage analytics:

- Request counts, per-endpoint breakdowns, charts, quota reports, or exportable usage history.
- Reason declined: `last_used_*` metadata gives enough visibility initially.

Distributed rate-limit backend:

- Redis, Valkey, a managed rate-limit service, or an API gateway limiter shared by every app instance.
- Applies to per-key, per-user, failed-IP, and failed-key buckets. The failed-IP limiter has the same process-local limitation as the authenticated request limiters.
- Reason declined: keep the limiter interface-ready, but start with in-memory until the deployment topology has multiple app instances or needs limits to survive process restarts.

## Implementation Checklist

- Add config for `API_KEY_HASH_PEPPER`.
- Add migration and model.
- Add repository.
- Add service with key generation, format parsing, checksum validation, peppered hashing, lookup, revocation, expiry, status, access group validation, and optional IP allowlist validation.
- Add unit/integration tests around persistence and service behavior.
- Add bearer API-key middleware.
- Add context keys for auth kind, key ID, and access group.
- Add access-group authorization helper.
- Add API-key rate limiter behind an interface.
- Adjust CSRF to skip only verified API-key requests.
- Add middleware tests.
- Add account API-key management handler.
- Wire routes under `/api/v1/account/api-keys`.
- Keep management endpoints session-authenticated, recent-authenticated, and CSRF protected.
- Add Bruno requests.
- Add `GET /api/v1/me`.
- Add bearer support and access-group requirements to selected goals and billing read endpoints.
- Keep sensitive account and payment redirect endpoints session-only.
- Update Swagger annotations.
- Update OpenAPI normalizer/verifier.
- Run `make docs`.
- Run `go test ./...`.
- Run `make build`.
- Run `golangci-lint cache clean && make lint` if lint tooling is available.

## Acceptance Criteria

- A signed-in recently authenticated user can create an API key and see the raw secret exactly once.
- API key metadata can be listed without exposing raw secrets or hashes.
- A signed-in recently authenticated user can revoke an API key.
- A revoked, expired, suspended, malformed, or unknown key cannot authenticate.
- A not-yet-valid key cannot authenticate.
- A valid key can call selected endpoints only when its access group allows them.
- Optional IP allowlists are enforced when configured.
- API-key requests are rate limited per key.
- Invalid bearer attempts are rate limited before they become an abuse path.
- API-key requests do not require CSRF.
- Browser session requests still require CSRF for mutations.
- Recent-auth and account security routes remain session-only.
- OpenAPI docs describe the bearer scheme and selected endpoint security accurately.
- Bruno examples cover management and bearer-auth resource calls.
- Tests cover repository, service, middleware, and representative route behavior.
- `go test ./...`, `make build`, `make docs`, and lint are attempted before handoff.
