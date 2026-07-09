# Frontend Auth Implementation Notes

These notes capture frontend-facing auth details for a future frontend
boilerplate. They document current backend behavior and the UX tradeoffs we
want the frontend to handle intentionally.

## Current Backend Model

Browser auth uses HttpOnly, SameSite=Lax cookies. The frontend never manually
stores access tokens for normal browser sessions.

Magic links are one-time bearer credentials, with an optional browser-bound
handoff for the tab that requested the link:

1. The user submits an email address.
2. The backend creates or replaces a browser-bound `login_attempts` row for
   that email and purpose. Unknown emails do not create users yet.
3. The login attempt stores hashed browser and magic-link secrets.
4. The backend sets an HttpOnly login-attempt cookie on the requesting browser
   and returns `login_attempt_id`. Its default name is `login_attempt_secret`;
   deployments can prefix it with `COOKIE_PREFIX`.
5. The email link points to `/auth/magic-link/{token}`.
6. The first client that opens the link approves the login attempt.
7. If the email is not already owned, the backend creates the user, primary
   email alias, profile, and free subscription atomically after mailbox proof.
8. The backend creates a server-side session for the owning user on that client.
9. The original browser can complete the approved attempt and receive its own
    session cookie. Its default name is `session_id`; deployments can prefix it
    with `COOKIE_PREFIX`.

Sessions are not global to an email address. Each client only becomes
authenticated after receiving its own session `Set-Cookie` response.
A desktop browser, phone browser, and Bruno client do not share cookies.

OAuth sign-in is tied to explicit connected provider identities. Google uses
the verified ID-token subject; GitHub uses the stable GitHub user ID. Provider
email is display metadata and can differ from the account email after an email
change. Creating or linking an OAuth identity requires a provider-verified
email. Existing linked identities can still sign in or complete recent-auth by
provider subject if the provider later omits or marks the email unverified.

## Cross-Device Behavior

If a user starts signup on desktop but opens the email link on their phone, the
phone becomes authenticated immediately. The original desktop tab can also
continue if it still has the matching login-attempt cookie and
successfully completes the approved login attempt.

The login attempt ID alone is not enough to authenticate the desktop. The
backend requires the HttpOnly attempt secret cookie that was set on the browser
that requested the email.

## Resend-Style UX Target

A future frontend can still add a confirmation screen after opening the email
link:

- New account: "Create account as user@example.com?"
- Existing account: "Sign in as user@example.com?"

Today, the backend immediately verifies the token and redirects. If a frontend
wants an explicit confirmation screen later, the backend verification endpoint
should be adjusted so confirmation happens before token consumption.

## Frontend-Owned Handoff Routes

The backend verifies callback credentials and redirects successful or failed
auth outcomes to stable frontend handoff routes:

- `/auth/complete?auth=<result>`
- `/auth/complete?auth_error=<code>`
- `/auth/recent/complete?recent_auth=<result>`
- `/auth/recent/complete?recent_auth_error=<code>`
- `/auth/reset-password`

During backend-only local testing, these routes may return 404 because no
frontend is attached. In the frontend boilerplate, these routes should exist and
render the appropriate completion, error, reset, onboarding, and app screens.
The frontend owns final product navigation after refreshing
`GET /api/v1/session`.

## Session Boot

The frontend should call:

```http
GET /api/v1/session
```

Use the response for app boot:

- `authenticated`
- `requires_onboarding`
- `csrf_token`
- `user`
- `profile`
- `subscription`
- `entitlements`
- `public_config`

The frontend should route from this server state, not from locally stored auth
tokens.

Account mutation success responses are intentionally minimal:

- onboarding completion and password set/change return `204 No Content`;
- email-change initiation returns `202 Accepted` without a body;
- profile-name updates return the updated profile.

After onboarding or password changes, invalidate the session and sign-in-method
queries that drive the affected UI. Email confirmation copy should use the
address submitted by the frontend.

Email-change verification links must be opened in the same authenticated browser
session that requested the change. The link proves access to the new inbox; it
does not create or rotate a session. If the link is opened without that session,
the backend redirects to `/auth/complete?auth_error=email_change_session_required`;
bad, expired, or already-used links redirect with `auth_error=invalid_email_change`.

## Sign-In Methods

Account settings should call:

```http
GET /api/v1/account/sign-in-methods
```

Use the response to show password enabled/disabled, magic-link availability for
the current verified account email, and connected OAuth identities. Connected
OAuth rows include `provider`, `provider_email`, `connected_at`, and optional
`last_used_at`.

To connect Google or GitHub:

1. Fetch a fresh session/CSRF token.
2. Call `POST /api/v1/account/oauth/{provider}/connect` with `X-CSRF-Token`.
3. Navigate the browser to the returned `authorization_url`.
4. The backend callback redirects to `/auth/complete?auth=oauth_connect` or
   `/auth/complete?auth_error=<code>`.

If Google or GitHub cannot provide a verified provider email for a new account
or provider connection, the callback uses
`/auth/complete?auth_error=email_not_verified`. Provider token, network,
signature, and parse failures stay generic as `oauth_identity_unavailable`.

Connect, disconnect, and password removal require recent auth. If the backend
returns `recent_auth_required`, show the confirm-identity UI and use one of the
dedicated recent-auth routes:

- `POST /api/v1/auth/recent/password`
- `POST /api/v1/auth/recent/magic-link`
- `GET /api/v1/auth/login-attempts/{login_attempt_id}`
- `POST /api/v1/auth/login-attempts/{login_attempt_id}/complete`
- `POST /api/v1/auth/recent/oauth/{provider}`

Recent auth refreshes the current browser session only. It does not create,
rotate, switch, provision, or link accounts.

Recent-auth OAuth redirects to `/auth/recent/complete?recent_auth=oauth` on
success or `/auth/recent/complete?recent_auth_error=<code>` on failure. If the
provider-email verification policy blocks the callback, the failure code is
`email_not_verified`; generic provider failures remain
`oauth_identity_unavailable`.
Magic-link recent-auth uses a browser-bound login attempt: start with
`POST /api/v1/auth/recent/magic-link`, poll the generic login-attempt status
endpoint, open `/auth/recent/magic-link/{token}` from the email to approve the
attempt, then complete the login attempt from the original browser. The
callback redirects to `/auth/recent/complete?recent_auth=magic_link` on success
or `/auth/recent/complete?recent_auth_error=invalid_magic_link` on failure.

## Magic-Link Handoff Flow

The desktop/browser that starts login should:

1. Call `GET /api/v1/session` and keep the returned `csrf_token`.
2. Call `POST /api/v1/auth/magic-link` with the email and CSRF header.
3. Store the returned `login_attempt_id` in memory for the waiting screen.
4. Poll `GET /api/v1/auth/login-attempts/{login_attempt_id}` every 1-2 seconds.
5. When the status becomes `approved`, call
   `POST /api/v1/auth/login-attempts/{login_attempt_id}/complete` with the CSRF
   header.
6. Route from the returned session response.

The polling endpoint is read-only. It returns the attempt status but does not
create a session. The `complete` endpoint performs the session write and clears
the login attempt cookie.

## Recent-Auth Magic-Link Handoff Flow

The browser that starts recent-auth confirmation should:

1. Call `GET /api/v1/session` and keep the returned `csrf_token`.
2. Call `POST /api/v1/auth/recent/magic-link` with the CSRF header.
3. Store the returned `login_attempt_id` in memory for the waiting screen.
4. Poll `GET /api/v1/auth/login-attempts/{login_attempt_id}` every 1-2 seconds.
5. After the email link opens `/auth/recent/magic-link/{token}` and the status
   becomes `approved`, call
   `POST /api/v1/auth/login-attempts/{login_attempt_id}/complete` with
   the CSRF header.
6. Refresh `GET /api/v1/session` or rely on the next session response to read
   the updated `recent_auth`.

This flow refreshes only `recent_auth_verified_at` for the current browser
session. It does not create, rotate, or switch sessions.

## CSRF

For browser API mutations, send the CSRF token returned by `/api/v1/session`:

```http
X-CSRF-Token: <csrf_token>
```

This applies to POST, PUT, PATCH, and DELETE requests. Safe methods such as GET
do not require the header. Payment webhooks are backend-owned and intentionally
skip CSRF.

## Password Recovery

1. Submit the email to `POST /api/v1/auth/forgot-password`.
2. Open `/auth/forgot-password/{token}` from the email.
3. The backend consumes the purpose-bound token, sets an HttpOnly password-reset
   grant cookie, and redirects to `/auth/reset-password`. Its default name is
   `password_reset_grant`; deployments can prefix it with `COOKIE_PREFIX`.
4. Fetch `GET /api/v1/session` for the CSRF token.
5. Submit `POST /api/v1/auth/reset-password` with `new_password`,
   `confirm_password`, and `X-CSRF-Token`.
6. The backend replaces the password, revokes every old session, creates one
   session for this browser, and clears the reset grant.

The account remains password-protected throughout recovery; verification never
temporarily removes the existing password.

## Token Reuse And Expiry

Magic-link tokens are one-time-use and short-lived. If a token is opened in the
wrong client, that client consumes it. Reusing it from another browser or Bruno
will fail as invalid or expired.

Frontend behavior for failed links should be calm and direct:

- Explain the link is expired or already used.
- Offer to send a new link.
- Avoid implying that the account or session is broken.

## Bruno Testing Note

Bruno and browsers have separate cookie jars. If a tester opens a magic-link URL
in the browser, Bruno will not receive the browser's cookies. To authenticate
Bruno with the handoff flow, run `auth/send-magic-link` in Bruno, copy
`login_attempt_id` into the Bruno environment, paste only the token into
`magic_link_token`, run `auth/verify-magic-link`, then run
`auth/complete-login-attempt` from the same Bruno cookie jar.

Do not paste the full URL into a token variable when the request path already
contains `/auth/magic-link/{{magic_link_token}}`.

## Future Options

Future frontend/backend enhancements can still add:

- A frontend confirmation screen before completing account creation/sign-in.
- A short code in the email for users who do not want desktop polling.
- Push/SSE instead of polling if login wait screens become common.
