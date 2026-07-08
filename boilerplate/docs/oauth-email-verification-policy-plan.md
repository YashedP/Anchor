# OAuth Email Verification Policy Plan

## Summary

Split OAuth email verification policy by intent.

The durable OAuth account binding is `provider + provider_subject`, not
provider email. Provider email remains metadata for settings display and auth
method notifications.

Keep strict verified-email requirements for creating or linking OAuth
identities. For already-linked identities, allow sign-in and recent-auth by the
stable provider subject even if the current provider email claim is unverified.
Do not refresh stored `provider_email` from an unverified claim.

When a new account is created from a verified Google or GitHub provider email,
the app treats that email as verified. The user may later sign in with email
magic link for the same account.

## Policy

- New OAuth account creation requires:
  - supported provider;
  - provider subject;
  - provider email;
  - `ProviderEmailVerified=true`.
- New OAuth account creation claims the provider email in `user_emails`;
  verified Google and GitHub OAuth accounts are eligible for email magic-link
  sign-in.
- OAuth connect/link requires the same verified provider email policy.
- Existing OAuth sign-in requires:
  - supported provider;
  - provider subject matching an existing identity.
- OAuth recent-auth requires:
  - supported provider;
  - provider subject matching an identity owned by the current user.
- Existing linked sign-in/recent-auth with `ProviderEmailVerified=false` should
  still succeed when the provider subject matches.
- Stored `provider_email` should update only when the provider returns a
  non-empty verified email.
- Unknown provider subject plus unverified email must be rejected. It must not
  create an account or link an identity.
- OAuth callback redirects should expose `email_not_verified` only for provider
  email verification policy failures. Provider token, network, signature, parse,
  and malformed response failures should remain generic.

## Implementation Changes

- Replace the single OAuth identity validator with intent-specific validation:
  - `validateOAuthIdentityForCreateOrLink`: provider, subject, email, and
    verified email required.
  - `validateOAuthIdentityForExistingUse`: provider and subject required.
- Update `AuthenticateOAuth`:
  - validate provider and subject first;
  - if an identity exists for `provider + subject`, allow sign-in;
  - update usage timestamp for every successful existing-identity sign-in;
  - refresh `provider_email` only when the input email is present and verified;
  - if no identity exists, require create/link validation before provisioning.
- Update `CompleteRecentAuthOAuth` with the same existing-identity policy:
  subject match is enough to confirm identity, and email refresh is conditional.
- Keep `ConnectOAuthIdentity` on the strict create/link validator.
- Adjust repository usage marking so it can record use without changing
  provider email. Prefer an explicit input struct or two explicit methods over
  a nullable string parameter.

## Test Plan

- Existing linked OAuth sign-in succeeds when `ProviderEmailVerified=false`.
- Existing linked OAuth sign-in with unverified changed email does not update
  stored `provider_email`.
- Existing linked OAuth sign-in with verified changed email updates
  `provider_email`.
- Existing linked OAuth recent-auth succeeds when `ProviderEmailVerified=false`
  and the subject belongs to the current user.
- OAuth recent-auth with unverified changed email does not update stored
  `provider_email`.
- New OAuth account creation with `ProviderEmailVerified=false` is rejected.
- OAuth connect with `ProviderEmailVerified=false` is rejected.
- Unknown provider subject with unverified email is rejected and does not
  provision or link anything.

## Assumptions

- `provider + provider_subject` remains the only OAuth identity key.
- Provider email is metadata, not the authentication binding.
- The persisted `provider_email_verified` field remains removed.
- No public API shape change is required.
