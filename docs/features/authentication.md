---
title: "Authentication"
description: "Authentication, sessions, and account APIs"
order: 11
---

# Authentication

Authentication is built around verified ownership of an email address and
browser sessions that issue short-lived signed access tokens.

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
Google is an OpenID Connect provider: its ID token is verified by a
provider-neutral verifier using the issuer's discovery document and published
keys. GitHub stays plain OAuth2 and its verified primary email comes from its API.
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

Password recovery sends a short-lived email code. Verifying it from the
initiating browser creates a reset grant. The password changes only after the
user submits a new password, and old sessions are revoked after the reset.

Changing a password from account settings requires the current password and a
live session row; it ends every session, including the current one, and
continues the current browser in a replacement session with new cookies.

Email changes use the same code pattern and invalidate recovery credentials
sent to the former address.

## Recent Auth

Sensitive account changes require the current browser session to be freshly
confirmed. These routes read the session row, so a revoked session fails at
once. Recent auth can be satisfied with password, a session-bound email code, or
an already-connected OAuth identity without switching accounts or creating a new
session.

## Browser Sessions

The browser stores a signed access token and an opaque refresh token in HttpOnly
cookies; the database stores only hashes of the current refresh token and of
every token the session has superseded, so replaying any old token is detected.
Logout works from either cookie, including any refresh token the session has
superseded.
The backend is the token issuer: other services verify access tokens offline
through its published keys. Mutating browser requests must include CSRF
protection, and the session bootstrap flow gives the frontend the current account
state it needs for routing. See [Sessions](sessions.md) for the token model.

## Roadmap

The backend issues tokens but is not yet an OAuth authorization server. This
provider work is deliberately deferred:

- OIDC discovery.
- `GET /authorize`: authorization code with PKCE `S256`, exact redirect URIs,
  and `state` and `nonce`.
- `POST /token`: `authorization_code` and `refresh_token` grants.
- ID tokens. The default ML-DSA-44 is not verifiable by most off-the-shelf
  OIDC clients, so ID tokens would likely be signed with ES256 or RS256.
- Registered clients, and `client_id` in access tokens.
- Bearer access tokens, accepted only on allowlisted routes.
- Later, RFC 8693 token exchange.

Any one of three triggers starts it:

- **MCP server**: remote MCP clients run a standard OAuth code flow against an
  authorization server and call the MCP server as a resource server.
- **CLI browser login**: until then, API keys cover CLIs.
- **Separate identity server**: the web-session layer swaps its in-process
  identity call for `/token` and sets the same cookies.

Until a trigger exists nothing is built: web apps use session cookies, machines
use API keys, and no client columns, claims, or tables are added speculatively.
