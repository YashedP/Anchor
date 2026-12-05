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
- **Cookies**: `access_token` and `refresh_token` in development, `__Host-access_token` and `__Host-refresh_token` in production; both HttpOnly, `Path=/`, `SameSite=Lax`, and `Secure` in production. The access cookie expires with its token and the refresh cookie with the session. The ML-DSA-44 access cookie is about 3.7 KB, so keep the claim set and `APP_URL` short.
- **Grace window**: 30 seconds after rotation during which the previous refresh token is still honoured without rotating again, so concurrent requests from one browser do not sign it out.
- **Refresh reuse**: presenting the previous refresh token after the grace window. It is treated as theft and deletes the session. Only the most recent previous token is remembered; an older token is simply unknown and rejected without ending the session.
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
- **Legacy cookie**: a `session_id` cookie from the opaque-session release is not accepted and is cleared when seen; migration 004 ends every existing session, so affected users sign in again.
- **OAuth round trip**: connecting a provider or confirming recent auth through OAuth may outlast the access token. The callback then relies on the encrypted, CSRF-bound OAuth state cookie and re-reads the session row; a different signed-in user or session is rejected.
- **Other services**: a service in the same deployment verifies access tokens offline against `/.well-known/jwks.json` with the exact issuer and audience.

## Session State

`GET /v1/session` reads the session row whenever a valid access token is present.
It reports whether the user is signed in, who the user is, whether onboarding is
complete, which subscription entitlements apply, whether the session recently
passed a stronger auth check, and whether a refresh is required. If the row is
gone it reports unauthenticated with `refresh_required: false` and clears the
auth cookies. `refresh_required` is true only when no valid access token was
sent and a refresh cookie was.

Authenticated routes answer a missing, expired, or invalid access token with
`401` Problem Details code `unauthorized`; the frontend refreshes and retries
once. If a request on an ordinary route fails unexpectedly and its session row
turns out to be gone, it also returns `401 unauthorized` and clears the cookies,
so a token outliving its user or session never surfaces as a `500`.

## Refresh

`POST /v1/auth/refresh` reads only the refresh cookie, requires the CSRF header
like any mutation, and is rate limited like the other auth endpoints: 20 failed
refreshes per client IP per 15 minutes, while successful refreshes do not count.
Success rotates the refresh token, updates `last_seen_at`, sets both cookies, and
returns `204`. Inside the grace window it sets only the access cookie. Every
failure (missing, unknown, expired, or reused token) returns `401` Problem
Details code `invalid_refresh_token` and clears the auth cookies. Rotation is a
single conditional `UPDATE`, so concurrent refreshes have exactly one winner.

## Recent Auth

Recent auth is a freshness check for sensitive settings. It confirms the current
session without switching users, linking providers, provisioning accounts, or
creating a new session. Password and email-code confirmation set a new access
cookie with a current `auth_time`; OAuth confirmation sets it on the callback
redirect. A recent-auth route whose session row is gone returns `401
unauthorized` and clears the auth cookies; a stale confirmation returns `403
recent_auth_required`.

## Session Management

Users can review and remove their active sessions. Removing the current session
signs out the current browser and clears both auth cookies. Logout requires a
valid access token; a frontend whose token expired refreshes first. Password
reset and account deletion delete sessions as part of protecting the account;
other sessions' access tokens keep working on ordinary routes until they expire.
