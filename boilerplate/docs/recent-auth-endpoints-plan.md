# Recent Auth Endpoints Build Plan

## Summary

Add dedicated recent-auth endpoints for every supported identity proof method:
password, magic link, and OAuth. Recent auth should become an explicit
session property instead of being inferred only from `sessions.created_at`.

Current behavior derives recent-auth freshness from:

```text
session.created_at + 15m
```

That worked while every strong proof created a new session. It becomes the
wrong model once users can confirm identity inside an existing browser session
and once the product may later expose active sessions.

Target behavior:

```text
session.recent_auth_verified_at + 15m
```

`created_at` remains the time the browser session began. `recent_auth_verified_at`
is the last successful strong proof for that session.

## Product Decision

Use dedicated recent-auth endpoints instead of reusing sign-in or OAuth connect
routes.

Reasons:

- Sign-in routes can create, replace, or switch sessions.
- Recent-auth routes must require an existing browser session.
- Sign-in can route to onboarding or app entry points.
- Recent-auth should return to settings or unlock sensitive UI.
- OAuth sign-in may provision accounts; OAuth recent-auth must never provision,
  link, or switch accounts.
- OAuth connect requires recent auth, so it cannot be used to obtain recent auth.

## New Session State

Add `recent_auth_verified_at` to `sessions`.

Rules:

- On session creation, set `recent_auth_verified_at = created_at`.
- On successful recent-auth confirmation, update only
  `recent_auth_verified_at`.
- `RequireRecentAuth` uses `recent_auth_verified_at + recentAuthWindow`.
- `GET /api/v1/session` uses the same source of truth for
  `recent_auth.verified` and `recent_auth.expires_at`.
- `created_at` stays stable for future session management and audit displays.

Schema notes:

- SQLite: `recent_auth_verified_at TEXT NOT NULL`
- Postgres: `recent_auth_verified_at TIMESTAMPTZ(0) NOT NULL`
- App code uses `internal/timestamp`.

## Endpoint Contract

### Confirm With Password

```http
POST /api/v1/auth/recent/password
Content-Type: application/json
X-CSRF-Token: <csrf_token>
```

Auth: browser session required. Recent auth is not required.

Request:

```json
{
  "password": "current-password"
}
```

Response `204`.

Behavior:

- Load current user from authenticated session context.
- Reject passwordless users.
- Verify the password against the current user's stored password hash.
- Do not create or rotate a session.
- Update `sessions.recent_auth_verified_at` for the current session.

### Start Magic-Link Recent Auth

```http
POST /api/v1/auth/recent/magic-link
Content-Type: application/json
X-CSRF-Token: <csrf_token>
```

Auth: browser session required. Recent auth is not required.

Response `202`:

```json
{
  "status": "sent",
  "login_attempt_id": "00000000-0000-4000-8000-000000000001",
  "expires_at": "2026-07-05T15:19:23Z"
}
```

Behavior:

- Send a magic link to the current authenticated user's email.
- Token must be tied to recent-auth intent, current user, and current session.
- Create a browser-bound login attempt with purpose `recent_auth`.
- Set the HttpOnly login-attempt secret cookie for the original browser.
- Do not accept a request-controlled email address.
- Do not create or switch accounts.

Callback behavior uses a dedicated recent-auth path:

```http
GET /auth/recent/magic-link/{token}
```

On success, approve the matching recent-auth login attempt and redirect to
settings. The original browser then completes:

```http
POST /api/v1/auth/login-attempts/{login_attempt_id}/complete
X-CSRF-Token: <csrf_token>
```

The complete endpoint updates `recent_auth_verified_at` for the current browser
session and returns `204`. The existing `/auth/magic-link/{token}` route stays
sign-in only and continues to create a new session.

Suggested redirects:

```text
/auth/recent/complete?recent_auth=magic_link
/auth/recent/complete?recent_auth_error=<code>
```

### Start OAuth Recent Auth

```http
POST /api/v1/auth/recent/oauth/{provider}
Content-Type: application/json
X-CSRF-Token: <csrf_token>
```

Auth: browser session required. Recent auth is not required.

`provider`: `google` or `github`.

Response `200`:

```json
{
  "authorization_url": "https://..."
}
```

Behavior:

- Verify the requested provider is already connected to the current user.
- Create encrypted OAuth state with:
  - `mode = recent_auth`
  - `provider`
  - `user_id`
  - `session_id`
  - CSRF token
  - expiry
- Return the provider authorization URL.

Callback behavior reuses:

```http
GET /auth/google/callback
GET /auth/github/callback
```

The callback already branches by encrypted OAuth state mode. Add
`recent_auth` handling:

- validate state and clear the OAuth state cookie;
- exchange provider code;
- fetch provider identity;
- confirm provider subject belongs to the same current user;
- do not link identities;
- do not provision users;
- do not switch accounts;
- update current session `recent_auth_verified_at`;
- redirect to the backend-owned frontend recent-auth handoff path.

Suggested redirects:

```text
/auth/recent/complete?recent_auth=oauth
/auth/recent/complete?recent_auth_error=<code>
```

## Existing Routes That Stay Separate

Keep these routes as sign-in/signup flows:

- `POST /api/v1/auth/password`
- `POST /api/v1/auth/magic-link`
- `GET /auth/magic-link/{token}`
- `GET /auth/google`
- `GET /auth/github`
- OAuth callbacks when state mode is `sign_in`

Keep these routes as provider-management flows:

- `POST /api/v1/account/oauth/{provider}/connect`
- `DELETE /api/v1/account/oauth/{provider}`

OAuth connect and disconnect continue to require recent auth.

## Implementation Steps

1. Add `recent_auth_verified_at` to session model and migrations.
2. Update session repository column lists, inserts, scans, and add
   `UpdateRecentAuthVerifiedAt(ctx, sessionID, userID, verifiedAt)`.
3. Set `recent_auth_verified_at` in `AuthService.newSession`.
4. Change `RequireRecentAuth` and `RecentAuthState` to use
   `recent_auth_verified_at`.
5. Add service methods:
   - `ConfirmRecentAuthPassword(ctx, userID, sessionID, password)`
   - `SendRecentAuthMagicLink(ctx, userID, sessionID)`
   - `CompleteRecentAuthMagicLink(ctx, token)`
   - `LoginAttemptStatus(ctx, id, secret)`
   - `CompleteLoginAttempt(ctx, id, secret, currentUserID, currentSessionID)`
   - `StartRecentAuthOAuth(ctx, userID, provider)` or equivalent
   - `CompleteRecentAuthOAuth(ctx, userID, sessionID, input)`
6. Add handler endpoints under `/api/v1/auth/recent/*`.
7. Add `oauthModeRecentAuth` and callback branch.
8. Add magic-link token type or intent support for recent-auth links.
9. Update Swagger/OpenAPI and Bruno examples.
10. Update frontend handoff docs with final request/redirect contracts.

## Security Requirements

- Recent-auth endpoints require browser session auth.
- Mutating/start endpoints require CSRF.
- API keys cannot satisfy or refresh recent auth.
- Recent-auth flows must use authenticated context user/session IDs, not
  request-controlled ownership data.
- OAuth recent-auth must reject provider identities not already linked to the
  current user.
- Magic-link recent-auth must send only to the current account email.
- Password recent-auth must verify only the current account password.
- All failures should use existing Problem Details or redirect error patterns.

## Test Plan

- Session service:
  - new sessions set `recent_auth_verified_at`;
  - fresh/stale `RequireRecentAuth` uses `recent_auth_verified_at`;
  - `RecentAuthState` returns the expected `expires_at`;
  - updating recent auth does not mutate `created_at`.
- Password recent-auth:
  - requires session and CSRF;
  - rejects missing/wrong password;
  - rejects passwordless accounts;
  - updates only the current session.
- Magic-link recent-auth:
  - sends to current user's email only;
  - token is tied to current user/session;
  - callback updates current session only;
  - wrong/expired/used token fails safely.
- OAuth recent-auth:
  - start rejects unconnected provider;
  - state binds provider, user, session, CSRF, and expiry;
  - callback rejects account mismatch;
  - callback does not link, provision, or switch users;
  - success updates current session and redirects to the recent-auth handoff route.
- Existing sign-in and OAuth connect tests remain unchanged except for session
  model field expectations.

## Assumptions

- Recent auth remains a 15-minute window.
- Frontend still treats `GET /api/v1/session.recent_auth` as UX state only;
  protected mutations must still handle `403 recent_auth_required`.
- This plan does not implement session-listing or session revocation UI. That is
  a separate future feature.
