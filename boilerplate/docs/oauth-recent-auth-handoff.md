# OAuth Recent-Auth Backend Handoff

## Summary

The frontend needs a clean way for an already-authenticated user to confirm their identity with a connected OAuth provider before sensitive settings actions.

Today, the normal OAuth sign-in routes are guest-only:

- `GET /auth/google`
- `GET /auth/github`

Those routes are correct for public sign-in/signup, but they are not correct for recent-auth from inside account settings because the user already has a browser session. Reusing them causes the backend `RequireGuest` guard to redirect instead of starting the OAuth challenge.

## Current Problem

Sensitive settings surfaces use recent-auth gates. Password recent auth can refresh the current session directly; magic-link recent auth uses a browser-bound polling attempt before refreshing the current session. OAuth currently has no dedicated recent-auth start route.

The frontend briefly attempted to use the normal provider start route from the recent-auth dialog. That is structurally wrong because:

- public OAuth sign-in is guest-only by design;
- recent-auth is for the current authenticated account;
- connect-provider OAuth is also not the same intent;
- `POST /api/v1/account/oauth/{provider}/connect` requires recent auth, so it cannot be used to obtain recent auth after the window expires.

The result is a confusing UX where clicking Google/GitHub in the confirm-identity dialog can bounce the user through unrelated redirects instead of refreshing `session.recent_auth`.

## Desired Backend Capability

Add a dedicated OAuth recent-auth flow with its own intent, separate from sign-in and provider connection.

Proposed endpoint:

```http
POST /api/v1/auth/recent/oauth/{provider}
```

Behavior:

- Requires an authenticated browser session.
- Requires CSRF.
- Does **not** require recent auth.
- Accepts `provider` as `google` or `github`.
- Verifies that the requested provider is already connected to the current user.
- Creates an OAuth authorization URL using an OAuth state mode such as `recent_auth`.
- Returns:

```json
{
  "authorization_url": "https://..."
}
```

Callback behavior:

- Validates the OAuth state cookie as usual.
- Fetches the provider identity.
- Confirms the provider subject belongs to the same authenticated user/account.
- Does not link a new provider identity.
- Does not switch accounts.
- Does not provision a new account.
- Refreshes the session recent-auth window on success.
- Redirects back to the backend-owned frontend recent-auth handoff path.

Suggested success redirect:

```text
/auth/recent/complete?recent_auth=oauth
```

Suggested failure redirect:

```text
/auth/recent/complete?recent_auth_error=<code>
```

## Security Requirements

- Keep `RequireGuest` on `GET /auth/google` and `GET /auth/github`.
- Do not let OAuth recent-auth authenticate as a different user.
- Do not auto-link provider identities in this flow.
- Reject if the provider identity is not already connected to the current user.
- Bind OAuth state to the current session/user, provider, CSRF token, mode, and expiry.
- Clear the OAuth state cookie after callback validation.
- Preserve existing session-cookie and CSRF rules.

## Frontend Contract Needed

Once the endpoint exists, the frontend recent-auth dialog can:

1. call `POST /api/v1/auth/recent/oauth/{provider}`;
2. write only a short-lived `sessionStorage` return intent for restoring the settings tab;
3. navigate to `authorization_url`;
4. on return, refresh `GET /api/v1/session`;
5. unlock sensitive settings when `session.recent_auth.verified` is true.

The frontend should not persist passwords, form payloads, API key secrets, CSRF tokens, or mutation bodies for this flow.

## Final Redirect Contract

OAuth recent-auth success redirects to:

```text
/auth/recent/complete?recent_auth=oauth
```

OAuth recent-auth failure redirects to:

```text
/auth/recent/complete?recent_auth_error=<code>
```

Normal sign-in OAuth and OAuth provider connection remain separate flows.
