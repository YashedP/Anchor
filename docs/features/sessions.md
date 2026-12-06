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
- **Access token**: a compact JWS (`typ: at+jwt`) that proves the subject and session for five minutes by default. It carries only `iss`, `sub`, `aud`, `exp`, `iat`, `jti`, `sid`, and `auth_time`, and is accepted only from its cookie. It omits RFC 9068's `client_id`: there are no OAuth clients, only this backend's own browser sessions. Verification allows 5 seconds of clock leeway, so a token keeps working for up to 5 seconds past its `exp`.
- **Refresh token**: an opaque random secret, stored only as a hash, exchanged at `POST /v1/auth/refresh` for a new access token and usually a new refresh token. The session row holds the current token's hash.
- **Rotation**: replacing the refresh token on every refresh of the current token. Exactly one of several concurrent rotations wins.
- **Superseded token**: any refresh token the session has replaced. Every one stays recognisable, as a hash in `superseded_refresh_tokens` with its supersession time, until the session ends; the rows cascade with the session, so logout, session deletion, password change or reset, account deletion, and expiry cleanup remove them.
- **Previous token**: the token that was presented to obtain the current one (`sessions.previous_token_hash`), until a recovery consumes it; the session then has none. A token retired without ever being delivered is superseded but never previous.
- **Grace timestamp**: when a superseded token was superseded, or when a recovery consumed it (`superseded_refresh_tokens.superseded_at`).
- **Cookies**: `access_token` and `refresh_token` in development, `__Host-access_token` and `__Host-refresh_token` in production; both HttpOnly, `Path=/`, `SameSite=Lax`, and `Secure` in production. The access cookie expires with its token and the refresh cookie with the session. The ML-DSA-44 access cookie is about 3.7 KB, so keep the claim set and `APP_URL` short; startup fails if the widest token would not fit the 4,096-byte cookie limit.
- **Grace window** (`GRACE`, 30 seconds): after a token's grace timestamp, presenting it yields an access token only, without rotating, without touching the refresh cookie, and without a database write, so concurrent requests from one browser do not sign it out.
- **Recovery window** (`RECOVERY`): the access-token lifetime plus two grace windows, 6 minutes by default. A browser whose rotating response was lost recovers on its next scheduled refresh inside it.
- **Lost response**: the previous token presented more than `GRACE` and at most `RECOVERY` after it was superseded; the current token has then never been presented, because presenting it would have rotated it. The session rotates again from the previous token, retires the undelivered token as superseded, and consumes the previous token: it stops being previous and its grace timestamp moves to now, so it can recover only once.
- **Refresh reuse**: any other superseded token presented after its grace window, including a consumed token, a retired undelivered token, and a previous token presented after `RECOVERY`. It is treated as theft and deletes the session, locking out every holder.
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
- **Lost response**: a rotating response never reaches the browser. A retry inside the grace window receives an access token only; the next refresh after it and within `RECOVERY` rotates again from the token the browser still holds, so the user stays signed in. Sibling tabs retrying at the same moment share that one recovery: one tab gets both cookies, the others an access token only.
- **Stolen refresh token**: once the thief's and the owner's tokens diverge, whichever presents a retired token after its grace window deletes the session and both must sign in again. A thief who recovers from the previous token before the owner retires the owner's token, so the owner's first refresh more than `GRACE` after that recovery is reuse and ends the session; an owner refresh inside that `GRACE` is treated like a sibling tab and gets an access token only.
- **Single use before the owner's next refresh**: a thief who uses a stolen current token exactly once, with the owner refreshing within `RECOVERY`, is indistinguishable from a lost response. The owner's refresh recovers the session, retires the thief's unused replacement, and consumes the stolen token, evicting the thief instead of ending the session. The thief keeps the access token from its one use and can obtain more access tokens only by presenting the retired replacement or the stolen token within `GRACE` of the owner's recovery; presenting either later ends the session, and neither ever yields another refresh token.
- **Revocation**: logout, session deletion, password change, password reset, and account deletion delete session rows. Recent-auth routes and `GET /v1/session` read the row, so they fail at once; ordinary routes accept the remaining access token until it expires, at most five minutes by default. A valid token for a deleted user or session never yields `500`: depending on the route it gets `401`, `404`, or, where the route's work touches no missing row, an ordinary empty success such as `200` with an empty goal list or `204` from an idempotent delete.
- **Sensitive change**: a recent-auth route reads the session row and requires a fresh confirmation. Confirming recent auth updates the row and reissues the access token with a current `auth_time`.
- **Password change**: `POST /v1/account/password` reads the session row before checking the current password, so a revoked session gets `401` (cookies cleared) and learns nothing about the password. In one transaction it changes the password, deletes every session of the user including the current one, and creates a replacement session for the current browser with a new ID and refresh chain, carrying over its device, sign-in time, absolute expiry, and recent-auth time. The response stays `204` with no body and sets the replacement's access and refresh cookies; every token of the old session, its refresh chain included, stops working.
- **Billing**: checkout and the customer portal read the session row, because the Stripe sessions they create outlive the access token. A revoked session gets `401` with cookies cleared.
- **Legacy cookie**: a `session_id` cookie from the opaque-session release is not accepted and is cleared when seen; migration 004 ends every existing session, so affected users sign in again.
- **OAuth round trip**: connecting a provider or confirming recent auth through OAuth may outlast the access token. The encrypted, CSRF-bound OAuth state names the session the flow started in, and the callback completes only when the browser presents a credential for that session: a valid access token for it, or a refresh cookie that is its current or previous token. A credential for any other session, or none, hands off `oauth_state_invalid` before the provider code is redeemed, so a second person who signs in on a shared browser cannot finish the first person's abandoned flow. The service then re-reads the session row.
- **OAuth state lifetime**: the state cookie is single use. Every callback clears it first, whatever the outcome (including a cancel or error at the provider, or a rate-limited callback), and logout and every sign-in clear it too.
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
so a token outliving its user or session never surfaces as a `500`. The error it
replaces is logged at warn level with the request ID (never the token or a
cookie), so a real fault behind such a `401` stays visible. A route that
succeeds without touching the missing rows still answers normally.

## Refresh

`POST /v1/auth/refresh` reads only the refresh cookie and requires the CSRF
header like any mutation. Every success returns `204` and sets an access cookie
that expires with its token, which never outlives the session. One read
classifies the presented token; only rotation, recovery, and reuse write:

| Presented refresh token | Result | Database |
| --- | --- | --- |
| Current | Rotate, update `last_seen_at`, set both cookies | Write |
| Superseded, grace timestamp at most `GRACE` ago | Set the access cookie only; the refresh cookie is untouched | Read only |
| Previous, superseded more than `GRACE` and at most `RECOVERY` ago | Lost response: rotate again, set both cookies, retire the undelivered token, consume the presented one | Write |
| Any other superseded token | Reuse: delete the session, `401 invalid_refresh_token`, clear both cookies, log a warning without the token | Write |
| Unknown, or of an expired or ended session | `401 invalid_refresh_token`, clear both cookies | Read only |
| Rotation or recovery past the refresh limit | Delete the session, `401 invalid_refresh_token`, clear both cookies | Write |
| No refresh cookie | `401 invalid_refresh_token`, no cookies set or cleared | None |

Every rejection of a presented token clears both cookies, so a later
`GET /v1/session` reports `refresh_required: false`. Rotation, recovery, and
reuse are conditional transactions that lock the session row first and apply
only if the row still matches the state that was read; otherwise the token is
classified again. Concurrent requests, whatever branches they take, leave one
consistent row and issue at most one new refresh token.

Refresh rate limiting never blocks a valid token: only presented-but-rejected
tokens count, 20 per client IP per 15 minutes, and requests without a refresh
cookie do not count. Past the limit a rejected token gets `429 rate_limited`
with `Retry-After` (exposed through CORS) instead of `401`, and its cookies are
still cleared.

### Theft Bounds

`L` is the access-token lifetime (5 minutes by default), `GRACE` 30 seconds,
and `RECOVERY` `L` + 2 × `GRACE`. Every access token lives at most `L` and never
past the session's absolute expiry. The worst case for the holder of one stolen
refresh token:

| Stolen token | Thief keeps access until at most |
| --- | --- |
| Current, used once; the owner refreshes within `RECOVERY` | The owner's recovery + `GRACE` + `L`; the owner keeps the session |
| Current, used once; the owner stays away longer than `RECOVERY` | Its use + `GRACE` + `L`; the owner's next refresh ends the session |
| Current, used more than once | The owner's next refresh + `L`, which ends the session for both |
| Previous, presented within `RECOVERY` of its supersession | The owner's first refresh more than `GRACE` after the thief's recovery, + `L`, which ends the session for both; an owner refresh inside that `GRACE` gets an access token only and leaves the session alive (within `GRACE` of its supersession the stolen token yields access tokens only) |
| Previous, presented only after `RECOVERY` | No access; the session ends |
| Consumed, retired, or older | Its grace timestamp + `GRACE` + `L`, access tokens only; later the session ends |

"The owner's next refresh" is bounded only by the owner's return or the
session's absolute expiry: a stolen current token used while the owner is away
cannot be detected earlier, which is inherent to rotation. Logout from any
token the owner still holds ends the session at once, and recent-auth routes
and `GET /v1/session` stop accepting its access tokens immediately.

Instances sharing a database classify refresh tokens against each other's
timestamps, so their clocks must agree to well within the 30-second grace
window; keep them NTP-synchronised. Clock skew shifts every window above by
the skew.

Accepted costs: two rotating responses lost in a row from the same token, or
one lost response followed by the browser staying away longer than `RECOVERY`,
signs the legitimate user out.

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
access token, or a refresh cookie that is the session's current token or any
token it has superseded, so it works after the access token has expired and
after another party rotated the session. It resolves the session from the
token with a read, deletes it by ID, always clears both auth cookies, and
returns `204` even when no session matched. A request whose refresh cookie
matched no session and that ended no session counts toward a limit of 20 per
client IP per 15 minutes; past it, such a request gets `429 rate_limited` with
`Retry-After`, still clearing both cookies. A logout that ends a session is
never limited. A session ID alone never ends a session. Password reset and
account deletion delete sessions as part of protecting the account; other
sessions' access tokens keep working on ordinary routes until they expire.
