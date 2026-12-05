---
title: "Sessions"
description: "Browser sessions, access and refresh tokens, recent auth, and session management"
order: 12
---

# Sessions

A browser session represents a signed-in user on one browser or device. The
backend issues a short-lived signed access token and a rotating opaque refresh
token, both in HttpOnly cookies. A server-side session row anchors the pair.

## Glossary

- **Subject**: the user ID a credential authenticates; the JWT `sub` claim.
- **Principal**: the authenticated caller of one request: subject, credential kind, session ID, credential ID, and scopes. Handlers read only the principal; the zero principal is anonymous.
- **Credential kind**: `session` for browser access tokens or `api_key` for API keys.
- **Session row**: the `sessions` record for one browser. It owns the session list, revocation, absolute expiry, `last_seen_at`, and recent-auth time. Its ID is the `sid` claim.
- **Access token**: a compact JWS (`typ: at+jwt`) that proves the subject and session for five minutes by default. It carries only `iss`, `sub`, `aud`, `exp`, `iat`, `jti`, `sid`, and `auth_time`, and is accepted only from its cookie.
- **Refresh token**: an opaque random secret, stored only as a hash on the session row, exchanged at `POST /v1/auth/refresh` for a new access token and a new refresh token.
- **Rotation**: replacing the refresh token on every refresh. The row keeps the previous token's hash and rotation time.
- **Grace window**: about 30 seconds after rotation during which the previous refresh token is still honoured without rotating again, so concurrent requests from one browser do not sign it out.
- **Refresh reuse**: presenting the previous refresh token after the grace window. It is treated as theft and deletes the session.
- **Recent auth**: a freshness check confirmed by password, a session-bound email code, or a connected OAuth identity. The row's time is authoritative; the access token's `auth_time` mirrors it.
- **Issuer and audience**: `APP_URL` is both the `iss` value and the default `aud` value.
- **Signing key**: the one active private key that signs access tokens. Retired keys remain published for verification only, so rotation has an overlap period. Keys are named by `kid`.
- **Capability token**: a single-flow browser secret that proves possession, not identity: email-challenge secrets, password-reset grants, and OAuth state.

## Scenarios

- **Sign in**: email code, password, or OAuth creates a session row, and sets the access and refresh cookies. CSRF protection is unchanged.
- **Ordinary request**: the backend verifies the access token's signature and claims without a database read.
- **Access token expires**: `GET /v1/session` reports `refresh_required: true` when no valid access token is present but a refresh cookie is. The frontend calls `POST /v1/auth/refresh` before treating the user as signed out.
- **Concurrent refresh**: two tabs refresh with the same token. The first rotates; the second, inside the grace window, receives a fresh access token without a new refresh cookie.
- **Stolen refresh token**: a replay after the grace window deletes the session; both holders must sign in again.
- **Revocation**: logout, session deletion, password reset, and account deletion delete session rows. Recent-auth routes and `GET /v1/session` read the row, so they fail at once; ordinary routes accept the remaining access token until it expires, at most five minutes by default. A valid token for a deleted user or session yields `401` or `404`, never `500`.
- **Sensitive change**: a recent-auth route reads the session row and requires a fresh confirmation. Confirming recent auth updates the row and reissues the access token with a current `auth_time`.
- **Legacy cookie**: a `session_id` cookie from the opaque-session release is not accepted and is cleared when seen; affected users sign in again.
- **Other services**: a service in the same deployment verifies access tokens offline against `/.well-known/jwks.json` with the exact issuer and audience.

## Session State

`GET /v1/session` reads the session row whenever an access token is present. It
reports whether the user is signed in, who the user is, whether onboarding is
complete, which subscription entitlements apply, whether the session recently
passed a stronger auth check, and whether a refresh is required. If the row is
gone it reports unauthenticated and clears the auth cookies.

## Refresh

`POST /v1/auth/refresh` reads only the refresh cookie, requires the CSRF header
like any mutation, and is rate limited like the other auth endpoints. Success
rotates the refresh token, updates `last_seen_at`, sets both cookies, and
returns `204`. Failure returns `401` Problem Details and clears the auth cookies.

## Recent Auth

Recent auth is a freshness check for sensitive settings. It confirms the current
session without switching users, linking providers, provisioning accounts, or
creating a new session.

## Session Management

Users can review and remove their active sessions. Removing the current session
signs out the current browser. Password reset and account deletion can revoke or
delete sessions as part of protecting the account.
