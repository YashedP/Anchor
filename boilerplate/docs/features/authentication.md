---
title: "Authentication"
description: "Authentication, sessions, and account APIs"
order: 11
---

# Authentication

Browser authentication uses an opaque HttpOnly session cookie. The default cookie
name is `session_id`; deployments can prefix browser cookie names with
`COOKIE_PREFIX`, for example `law100_session_id`. The raw session token is stored
only in the browser; the database stores a SHA-256 hash.
When the frontend and API run on sibling subdomains, configure credentialed CORS
with `CORS_ALLOWED_ORIGINS` and set `COOKIE_DOMAIN` to the shared parent domain.
If multiple projects share that parent cookie domain, set a unique
`COOKIE_PREFIX` for each project to prevent cookie-name collisions.

## Bootstrapping

`GET /api/v1/session` returns the current user, profile, subscription,
entitlements, onboarding status, CSRF token, and public application config.
`public_config` contains application identity, environment, application URL,
support email, and OAuth availability. Frontend redirect paths remain
server-side configuration and are not returned.

Browser clients must send credentials and include `X-CSRF-Token` on mutations.

## Auth APIs

- `POST /api/v1/auth/magic-link`
- `GET /api/v1/auth/login-attempts/{id}`
- `POST /api/v1/auth/login-attempts/{id}/complete`
- `POST /api/v1/auth/password`
- `POST /api/v1/auth/logout`
- `POST /api/v1/auth/onboarding`
- `POST /api/v1/auth/forgot-password`
- `POST /api/v1/auth/reset-password`

Magic-link and recovery requests return accepted responses to avoid account enumeration.
Magic-link requests also create a browser-bound login attempt so the original
browser can poll for cross-device approval and complete its own session.
Consuming a valid magic link proves email ownership and marks the user's email
as verified when needed.

Password login returns the same `invalid_credentials` response for unknown
accounts, incorrect passwords, passwordless accounts, and unverified accounts.
OAuth signup requires Google `email_verified=true` or a GitHub email marked both
primary and verified.

OAuth sign-in uses explicit connected identities. Google is keyed by the
verified ID-token subject; GitHub is keyed by the stable GitHub user ID.
Provider email is stored as identity metadata for display and notifications, not
as the login lookup key. If a provider identity is unknown but its verified email
matches an existing account, the backend does not auto-link it and redirects with
`oauth_identity_not_linked`. If a new account or provider connection cannot
continue because Google/GitHub did not provide a verified provider email, the
callback redirects with `email_not_verified`. Provider token, signature, network,
and parse failures use generic OAuth error codes.
OAuth state cookies are encrypted and authenticated with AES-GCM using
`OAUTH_STATE_ENCRYPTION_KEY`; OAuth attempts started before a key rotation or
deployment with a new key may fail until retried.

Future OAuth providers that cannot prove provider-email verification should not
be trusted for immediate account creation. If this app later supports such a
provider, two safer options are available:

- Require a local email verification step after OAuth before activating the
  account or starting a session.
- Allow provider connection only from an already signed-in account with recent
  local auth, while keeping first-time signup disabled for that provider.

Authentication entry points share one IP-based allowance. Rejected API requests
return Problem Details with code `rate_limited` and a `Retry-After` header.
Users behind the same VPN, NAT, or corporate gateway may share that allowance.

## Backend-Owned Auth Routes

- `GET /auth/google`
- `GET /auth/google/callback`
- `GET /auth/github`
- `GET /auth/github/callback`
- `GET /auth/magic-link/{token}`
- `GET /auth/forgot-password/{token}`
- `GET /auth/verify-email-change/{token}`

The forgot-password link creates a short-lived HttpOnly reset grant and redirects
to `FRONTEND_URL + FRONTEND_RESET_PASSWORD_PATH`. The reset API replaces the
password, revokes all old sessions, and creates one new session. Other routes
verify tokens or OAuth callbacks, set or clear sessions when needed, then
redirect to stable frontend handoff routes under `FRONTEND_URL`.

Internally, reset grants are stored as `auth_grants` with
`type = "password_reset"`. This keeps email-link tokens separate from
browser-held, short-lived action grants.

Opaque bearer secrets are stored as hashes in the database. Email-link tokens,
sessions, login-attempt secrets, magic-link approval tokens, and auth grants keep
only hashed values at rest.

## Account APIs

- `PATCH /api/v1/profile/name`
- `PATCH /api/v1/account/email`
- `POST /api/v1/account/password`
- `POST /api/v1/account/password/set`
- `DELETE /api/v1/account/password`
- `GET /api/v1/account/sign-in-methods`
- `POST /api/v1/account/oauth/{provider}/connect`
- `DELETE /api/v1/account/oauth/{provider}`
- `POST /api/v1/account/avatar`
- `DELETE /api/v1/account/avatar`
- `DELETE /api/v1/account`

`PATCH /api/v1/account/email` accepts ordinary `application/json`. It stores a
pending email and sends a verification message; the authoritative account email
changes only after `GET /auth/verify-email-change/{token}` succeeds from the
same authenticated browser session that requested the change. A successful
request returns `202 Accepted` without a response body. Verification failures
redirect with `auth_error=email_change_session_required` when the original
browser session is missing or different, and `auth_error=invalid_email_change`
when the link itself is invalid, expired, or already used.

Onboarding completion and password set/change requests return `204 No Content`.
Clients should refresh `/api/v1/session` and
`/api/v1/account/sign-in-methods` when they need updated account state.
`PATCH /api/v1/profile/name` continues to return the updated profile so clients
can update visible profile state immediately.

`GET /api/v1/account/sign-in-methods` returns password state, magic-link
availability for the current verified account email, and connected OAuth
identities. Connecting or disconnecting OAuth identities requires a session
created within the last 15 minutes. `POST /api/v1/account/oauth/{provider}/connect`
sets an OAuth state cookie and returns `{ "authorization_url": "..." }`; the
frontend should navigate to that URL. Disconnecting OAuth or removing password is
blocked with `last_sign_in_method` if it would leave no usable sign-in path.
