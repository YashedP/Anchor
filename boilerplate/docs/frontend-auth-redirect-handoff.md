# Frontend Auth Redirect Handoff

## Summary

Backend-owned browser auth routes verify tokens/providers, create or update
session state, and redirect to stable frontend handoff routes. The frontend owns
final product navigation, including onboarding, dashboard routing, settings
restoration, and error recovery.

## Regular Auth Redirects

Successful regular auth callbacks redirect to:

```text
/auth/complete?auth=magic_link
/auth/complete?auth=oauth
/auth/complete?auth=oauth_connect
/auth/complete?auth=email_change
```

Regular auth callback failures redirect to:

```text
/auth/complete?auth_error=<code>
```

The `/auth/complete` frontend route should refresh `GET /api/v1/session`, then
route unauthenticated users to `/auth`, users requiring onboarding to
`/auth/onboarding`, and fully ready users to `/app/dashboard`. If `auth_error`
is present, show the regular auth error UI with a back-to-sign-in recovery path.

Email-change completion is same-session bound: the verification link must be
opened with the browser session that requested the change, and it does not create
or rotate a session.

Stable regular auth error codes include:

| Code | Frontend copy |
| --- | --- |
| `invalid_email_change` | This email change link is invalid or expired. Request a new email change from account settings. |
| `email_change_session_required` | Open this link in the same signed-in browser that requested the email change. |
| `email_not_verified` | Your provider email must be verified before you can continue. Verify it with Google/GitHub, then try again. |

Use `email_change_session_required` when the email-change link is opened without
the browser session that requested the change. Use `invalid_email_change` for
bad, expired, already-used, or otherwise invalid email-change links.

Use `email_not_verified` when Google/GitHub completes the OAuth browser flow
but cannot provide a verified provider email for a new account or provider
connection. Keep provider token, network, signature, and parse failures generic,
such as `oauth_identity_unavailable`.

## Recent Auth Redirects

Successful recent-auth callbacks redirect to:

```text
/auth/recent/complete?recent_auth=magic_link
/auth/recent/complete?recent_auth=oauth
```

Recent-auth callback failures redirect to:

```text
/auth/recent/complete?recent_auth_error=<code>
```

Recent-auth OAuth uses the same safe error-code split: `email_not_verified`
means the provider-email verification policy blocked the callback, while
provider transport/token/parse failures stay generic.

The `/auth/recent/complete` frontend route should read short-lived
`sessionStorage` return intent, validate the expected user, return path, surface,
and expiry, refresh `GET /api/v1/session`, resume magic-link polling/completion
when needed, and return to the stored surface. If intent is missing or invalid,
fall back to `/app/dashboard`. Recent-auth errors should return to the locked
settings surface and retry identity confirmation, not route to the regular auth
error screen.

## Backend-Owned Browser Routes

Regular auth routes:

```text
GET /auth/magic-link/{token}
GET /auth/google
GET /auth/google/callback
GET /auth/github
GET /auth/github/callback
GET /auth/forgot-password/{token}
GET /auth/verify-email-change/{token}
```

Recent-auth routes:

```text
GET /auth/recent/magic-link/{token}
```

OAuth recent-auth reuses the provider callback routes with OAuth state mode
`recent_auth`.

## Frontend API Contracts

Regular magic-link sign-in:

```text
POST /api/v1/auth/magic-link
GET /api/v1/auth/login-attempts/{id}
POST /api/v1/auth/login-attempts/{id}/complete
```

Sign-in completion returns `200` with `SessionResponse`.

Verified OAuth provider emails are account login identifiers. If a user links
Google/GitHub with a verified email that differs from their primary account
email, magic-link sign-in to that provider email signs into the same account.
The backend rejects attempts to attach an email that is already owned by another
account.

Recent-auth magic link:

```text
POST /api/v1/auth/recent/magic-link
GET /api/v1/auth/login-attempts/{id}
POST /api/v1/auth/login-attempts/{id}/complete
```

Recent-auth completion returns `204 No Content`.

Other recent-auth APIs:

```text
POST /api/v1/auth/recent/password
POST /api/v1/auth/recent/oauth/{provider}
```

Password recent-auth returns `204 No Content`. OAuth recent-auth returns
`{"authorization_url":"..."}`.
