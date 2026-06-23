---
title: "Authentication"
description: "Authentication, sessions, and account APIs"
order: 11
---

# Authentication

Browser authentication uses an opaque `session_id` cookie. The raw session token is stored only in the browser; the database stores a SHA-256 hash.

## Bootstrapping

`GET /api/v1/session` returns the current user, profile, subscription,
entitlements, onboarding status, CSRF token, and public application config.
`public_config` contains application identity, environment, application URL,
support email, and OAuth availability. Frontend redirect paths remain
server-side configuration and are not returned.

Clients must send credentials and include `X-CSRF-Token` on mutations.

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
OAuth signup requires Google `verified_email=true` or a GitHub email marked both
primary and verified.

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
to `FRONTEND_RESET_PASSWORD_PATH`. The reset API replaces the password, revokes
all old sessions, and creates one new session. Other routes verify tokens or
OAuth callbacks, set or clear sessions when needed, then redirect to configured
`FRONTEND_*` paths.

## Account APIs

- `PATCH /api/v1/profile/name`
- `PATCH /api/v1/account/email`
- `POST /api/v1/account/password`
- `POST /api/v1/account/password/set`
- `DELETE /api/v1/account/password`
- `POST /api/v1/account/avatar`
- `DELETE /api/v1/account/avatar`
- `DELETE /api/v1/account`

`PATCH /api/v1/account/email` accepts ordinary `application/json`. It stores a
pending email and sends a verification message; the authoritative account email
changes only after `GET /auth/verify-email-change/{token}` succeeds.
