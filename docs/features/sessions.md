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
- **Refresh token**: an opaque random secret, stored only as a hash, exchanged at `POST /v1/auth/refresh` for a new access token and usually a new refresh token. The session row holds the current token's hash.
- **Rotation**: replacing the refresh token on every refresh of the current token. Exactly one of several concurrent rotations wins.
- **Superseded token**: any refresh token the session has replaced. Every one stays recognisable, as a hash in `superseded_refresh_tokens` with its supersession time, until the session ends; the rows cascade with the session, so logout, session deletion, password change or reset, account deletion, and expiry cleanup remove them.
- **Previous token**: the token that was presented to obtain the current one (`sessions.previous_token_hash`). A token retired without ever being delivered is superseded but never previous.
- **Cookies**: `access_token` and `refresh_token` in development, `__Host-access_token` and `__Host-refresh_token` in production; both HttpOnly, `Path=/`, `SameSite=Lax`, and `Secure` in production. The access cookie expires with its token and the refresh cookie with the session. The ML-DSA-44 access cookie is about 3.7 KB, so keep the claim set and `APP_URL` short.
- **Grace window**: the 30 seconds after a token is superseded during which presenting it yields an access token only, without rotating and without touching the refresh cookie, so concurrent requests from one browser do not sign it out.
- **Lost response**: the previous token presented after its grace window while the current token has never been presented. The response that carried the current token never arrived, so the session rotates again from the previous token and the undelivered token is retired as superseded.
- **Refresh reuse**: any other superseded token presented after its grace window. It is treated as theft and deletes the session, locking out every holder.
- **Refresh limit**: a session may supersede at most 4 × ⌈`SESSION_EXPIRY` / `ACCESS_TOKEN_EXPIRY`⌉ + 64 refresh tokens (8,128 with the defaults). A browser refreshes about once per access-token lifetime, so only a client looping on refresh reaches it; the session then ends and the client must sign in again. This bounds the hashes stored per session.
- **Recent auth**: a freshness check confirmed by password, a session-bound email code, or a connected OAuth identity. The row's time is authoritative; the access token's `auth_time` mirrors it.
- **Issuer and audience**: `APP_URL` is both the `iss` value and the default `aud` value.
- **Signing key**: the one active private key that signs access tokens. Retired keys remain published for verification only, so rotation has an overlap period. Keys are named by `kid`.
- **Capability token**: a single-flow browser secret that proves possession, not identity: email-challenge secrets, password-reset grants, and OAuth state.

## Scenarios

- **Sign in**: email code, password, or OAuth creates a session row, and sets the access and refresh cookies. CSRF protection is unchanged.
- **Ordinary request**: the backend verifies the access token's signature and claims without a database read.
- **Access token expires**: `GET /v1/session` reports `refresh_required: true` when no valid access token is present but a refresh cookie is. The frontend calls `POST /v1/auth/refresh` before treating the user as signed out.
- **Concurrent refresh**: several tabs refresh with the same token. One rotates and sets both cookies; the others, inside the grace window, receive a fresh access token and leave the refresh cookie alone.
- **Lost response**: a rotating response never reaches the browser. A retry inside the grace window receives an access token only; the next refresh after it rotates again from the token the browser still holds, so the user stays signed in.
- **Stolen refresh token**: once the thief's and the owner's tokens diverge, whichever presents a retired token after its grace window deletes the session and both must sign in again. A thief who replays the previous token through the lost-response path retires the owner's token, so the owner's next refresh is reuse and ends the session.
- **Single use before the owner's next refresh**: a thief who uses a stolen current token exactly once, before the owner refreshes, is indistinguishable from a lost response. The owner's next refresh recovers the session and retires the thief's unused replacement, evicting the thief instead of ending the session. The thief never gets another refresh token; it keeps the access token from that one refresh, and can obtain access tokens only by presenting its retired token within 30 seconds of the owner's recovery. Each expires within one access-token lifetime and never after the session, and presenting the retired token later deletes the session.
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

`POST /v1/auth/refresh` reads only the refresh cookie and requires the CSRF
header like any mutation. Every success returns `204` and sets an access cookie
that expires with its token, which never outlives the session:

| Presented refresh token | Result |
| --- | --- |
| Current | Rotate, update `last_seen_at`, set both cookies |
| Superseded at most 30 seconds ago | Set the access cookie only; the refresh cookie is untouched |
| Previous, superseded longer ago, current never presented | Lost response: rotate again, set both cookies, retire the undelivered token |
| Any other superseded token | Reuse: delete the session, `401 invalid_refresh_token`, clear both cookies |
| Unknown, or of an expired or ended session | `401 invalid_refresh_token`, clear both cookies |
| Rotation past the refresh limit | Delete the session, `401 invalid_refresh_token`, clear both cookies |
| No refresh cookie | `401 invalid_refresh_token`, no cookies set |

Every rejection of a presented token clears both cookies, so a later
`GET /v1/session` reports `refresh_required: false`. Rotations are conditional
transactions that lock the session row first, so concurrent requests, whatever
branches they take, leave one consistent row with exactly one rotation winner.

Refresh rate limiting never blocks a valid token: only presented-but-rejected
tokens count, 20 per client IP per 15 minutes, and requests without a refresh
cookie do not count. Past the limit a rejected token gets `429 rate_limited`
with `Retry-After` (exposed through CORS) instead of `401`, and its cookies are
still cleared.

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
signs out the current browser and clears both auth cookies. Logout
(`POST /v1/auth/logout`, CSRF required) works from either credential: a valid
access token, or a refresh cookie matching the session's current or previous
refresh token, so it works after the access token has expired. It deletes the
matching session, always clears both auth cookies, and returns `204` even when
no session matched. A session ID alone never ends a session. Password reset and
account deletion delete sessions as part of protecting the account; other
sessions' access tokens keep working on ordinary routes until they expire.
