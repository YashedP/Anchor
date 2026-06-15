---
title: "Authentication"
description: "Authentication, sessions, and account APIs"
order: 11
---

# Authentication

Browser authentication uses an opaque `session_id` cookie. The raw session token is stored only in the browser; the database stores a SHA-256 hash.

## Bootstrapping

`GET /api/v1/session` returns the current user, profile, subscription, entitlements, public frontend redirect config, onboarding status, and CSRF token.

Clients must send credentials and include `X-CSRF-Token` on mutations.

## Auth APIs

- `POST /api/v1/auth/magic-link`
- `GET /api/v1/auth/login-attempts/{id}`
- `POST /api/v1/auth/login-attempts/{id}/complete`
- `POST /api/v1/auth/password`
- `POST /api/v1/auth/logout`
- `POST /api/v1/auth/onboarding`
- `POST /api/v1/auth/forgot-password`

Magic-link and recovery requests return accepted responses to avoid account enumeration.
Magic-link requests also create a browser-bound login attempt so the original
browser can poll for cross-device approval and complete its own session.
Consuming a valid magic link proves email ownership and marks the user's email
as verified when needed.

## Backend-Owned Auth Routes

- `GET /auth/google`
- `GET /auth/google/callback`
- `GET /auth/github`
- `GET /auth/github/callback`
- `GET /auth/magic-link/{token}`
- `GET /auth/forgot-password/{token}`
- `GET /auth/verify-email-change/{token}`

These routes verify tokens or OAuth callbacks, set or clear sessions when needed, then redirect to configured `FRONTEND_*` paths.

## Account APIs

- `PATCH /api/v1/profile/name`
- `PATCH /api/v1/account/email`
- `POST /api/v1/account/password`
- `POST /api/v1/account/password/set`
- `DELETE /api/v1/account/password`
- `POST /api/v1/account/avatar`
- `DELETE /api/v1/account/avatar`
- `DELETE /api/v1/account`
