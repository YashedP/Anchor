---
title: "Authentication"
description: "Authentication, sessions, and account APIs"
order: 11
---

# Authentication

Authentication is built around verified ownership of an email address and
server-side browser sessions.

## Sign-In Methods

Users can sign in with a browser-bound email code, password, Google, or GitHub.
Email code is the durable fallback because every persisted account has a verified email.
Password and OAuth methods are optional sign-in methods attached to that
same account.

## Account Creation

New accounts are created only after the user proves control of an email address
or signs in with an OAuth provider that supplies a verified email. The backend
does not create two accounts with the same email.

## OAuth Identity

OAuth identities are keyed by the provider's stable subject, not by email.
Provider email is metadata only: it does not become an email login, reserve an
address, or authorize account access.

If an OAuth provider identity is unknown and its verified email already belongs
to an existing account, the backend rejects automatic sign-in. The user must
authenticate to the existing account first and then connect the provider. This
prevents silent account linking.

If a connected provider reports an email different from the account's
email, proving that address through an email code creates or signs in to the
separate account that owns it. Accounts are never merged implicitly.

## Email Codes

Starting email authentication creates a ten-minute challenge and stores a
private browser secret in an HttpOnly cookie. The email contains an eight-character
Crockford Base32 code displayed as `XXXX-XXXX`, but no authentication link.
Verification requires the challenge ID, the code, and the initiating browser's
cookie. A mailbox scanner or another browser cannot authenticate from the email
alone. Unknown email addresses are provisioned only after valid verification.

Each challenge allows five failed submissions. Failures, expiry, wrong browser
binding, and replay share the `invalid_email_code` response so the API does not
expose challenge state or account existence.

## Password Recovery

Password recovery uses the same browser-bound code pattern. Starting recovery
returns an indistinguishable challenge for valid, unknown, and passwordless
addresses. Verification requires the challenge ID, emailed code, and initiating
browser cookie; only then does the backend issue a short-lived reset grant. The
password changes after the user submits a new password, and old sessions are
revoked when the reset completes.

Email changes also require a code delivered to the pending address plus the
initiating authenticated user and session. Promoting the new address atomically
invalidates password-recovery challenges and grants delivered to the former
address.

## Recent Auth

Sensitive account changes require the current browser session to be freshly
confirmed. Recent auth can be satisfied with password, a session-bound email
code, or an already-connected OAuth identity
without switching accounts or creating a new session.

## Browser Sessions

The browser stores an opaque HttpOnly cookie. The database stores only a hash of
the session token. Mutating browser requests must include CSRF protection, and
the session bootstrap flow gives the frontend the current account state it needs
for routing.
