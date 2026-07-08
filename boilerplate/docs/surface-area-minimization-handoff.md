# Surface Area Minimization Handoff

## Summary

The auth/API-key/session work expanded the code and database surface. This doc
records the final cleanup direction and the invariants future agents should
preserve.

Do not collapse security boundaries just because they add code. Remove
unsupported paths and duplicate state only when the replacement preserves auth
behavior.

## Current Auth Shape

- Persisted users are verified accounts only.
- A magic-link request for an unknown email creates only a pending
  `login_attempts` row. It does not create a user, profile, subscription,
  session, `user_emails` row, or `tokens` row.
- Opening `/auth/magic-link/{token}` approves the pending sign-in attempt. If
  the email is unclaimed, the callback provisions the user, primary email,
  profile, and free subscription atomically.
- The browser that opens the magic link receives a session. The original
  browser can complete the approved login attempt and receive its own session.
- `users.primary_email` is the canonical account/contact email returned as
  `user.email`.
- `user_emails.email` is the global verified login identifier namespace for
  primary emails and aliases. Email-row existence means verified ownership.
- `auth_identities.provider + provider_subject` is the durable OAuth identity
  binding. `provider_email` is metadata and a source for verified aliases, not
  an identity key.
- Recent-auth magic-link handoff uses browser-session-bound login attempts.
  Magic-link token hashes live on `login_attempts.magic_token_hash`, not in
  `tokens`.
- `login_attempts.session_id` is required for `purpose=recent_auth` and null for
  `purpose=sign_in`.
- `sessions.recent_auth_verified_at` separates stable session creation from
  refreshed recent-auth state.
- API-key route allowlisting and action grants are security boundaries, not
  accidental bloat.

## Removed Surface

- `users.email_verified_at`
- `user_emails.verified_at`
- `user_emails.source`
- `magic_link.available` in sign-in-method responses
- magic-link and recent-auth magic-link token rows in `tokens`
- `TokenTypeMagicLink`
- `TokenTypeRecentAuthMagicLink`
- `LoginAttemptRepository.ExpirePendingForUser`
- `LoginAttemptRepository.ApproveByMagicTokenHashForUser`
- last-sign-in-method guards and `ErrLastSignInMethod`
- dead repository methods that were only used by tests or bypassed transactional
  auth flows

## Verified-Only Account Provisioning

Bug hypothesis:

- Persisting unverified users creates two account states and makes magic-link,
  OAuth, email aliasing, and sign-in-method removal more complex than needed.

Implemented invariant:

- Unknown-email magic-link start stores only a pending sign-in attempt.
- Magic-link verification provisions the account only after mailbox ownership is
  proven.
- Invalid, expired, superseded, or reused links must not provision anything.
- If another verified flow claims the email before magic-link verification, the
  callback binds the attempt to the existing owner instead of creating a second
  account.

Tests to preserve:

- New-email magic-link request creates only a login attempt.
- Valid magic-link callback provisions exactly one user, primary email, profile,
  and subscription.
- Original-browser completion creates a separate session for the same user.
- Existing primary and alias emails bind attempts to the existing owner.
- Concurrent email ownership resolves to one account.

## User Email Namespace

`user_emails` is the authoritative login identifier table.

- Every primary email should have a `user_emails` row for the same user.
- OAuth provider emails are claimed only when the provider returns a verified
  email.
- Email-change completion claims the new primary email only after proof.
- An email can belong to exactly one user globally.
- Do not reintroduce nullable verification state unless the product explicitly
  needs pending accounts or alias-management audit metadata.

## Preflight Rules

- Run `rg` for production references before removing a method, field, or column.
  Test-only usage does not justify keeping repository interface surface.
- Preserve current security behavior before reducing code. Recent-auth
  completion must still reject wrong-user and wrong-session completion.
- Keep Handler -> Service -> Repository boundaries intact.
- Make one-time credential consumption and state transitions atomic.
- If public response shapes, routes, Swagger annotations, or Bruno requests
  change, run `make docs` and review generated files.

## Deferred

- Broader stale auth documentation cleanup outside the current verified-only
  provisioning and sign-in-method contract changes.
