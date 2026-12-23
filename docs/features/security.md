---
title: "Security"
description: "Security controls for the backend API"
order: 16
---

# Security

Security uses signed access tokens anchored to server-side session rows, explicit browser protections, limited machine credentials, and narrow provider trust.

## Browser Safety

- Keep access and refresh tokens in HttpOnly cookies with the `__Host-` prefix in production (`__Host-access_token`, `__Host-refresh_token`), require CSRF for browser mutations, allow only trusted frontend origins, and minimize cookie scope.
- Accept access tokens only from their cookie, never from `Authorization`; bearer headers carry API keys only.
- Sensitive account changes require recent auth; password recovery revokes old sessions, password change replaces every session including the current one, and matching emails never authorize silent OAuth linking.
- Routes whose effect outlives the access token, such as the Stripe Checkout and Portal sessions that billing mints, read the session row, so a revoked session cannot use them.
- Hash refresh tokens and browser-handoff secrets, expose raw values only to the cookie or handoff that needs them, and use constant-time comparisons where applicable.
- Treat onboarding as frontend UX state stored in `profiles.onboarded_at`, not backend authorization, generic route gates, or state inferred from other profile fields or request context; `requires_onboarding` only informs frontend routing.

## Route Access

Every authenticated request carries one principal. Product code reads only its subject; credential kind, session, and scopes stay in middleware and auth code.

| Routes | Trust | Session row read |
| --- | --- | --- |
| Content, newsletter, SEO, health, `/docs/*`, `/.well-known/*` | Anonymous | No |
| `GET /v1/session` | Optional access token; the refresh cookie's presence sets `refresh_required` | Yes, when a valid token is present |
| `POST /v1/auth/email-challenges`, `POST /v1/auth/password`, `POST /v1/auth/password-reset/email-challenges`, OAuth start | Anonymous; OAuth start is guest-only | No |
| Sign-in email-code verify, password-reset verify, `POST /v1/auth/reset-password`, OAuth callbacks | Capability token cookie; connect and recent-auth callbacks also require a credential for the state's session (its access token, or its current or previous refresh token) and reject a credential for any other session | No; connect and recent-auth callbacks read the refresh token's session, then read or update the row |
| `POST /v1/auth/refresh` | Refresh token cookie | Reads; writes only to rotate, recover, or end the session on reuse |
| `POST /v1/auth/logout` | Access token, or refresh token cookie (current or any superseded token of the session) | Reads, then deletes the matching row; writes nothing when nothing matches |
| Onboarding, profile, avatar, sign-in methods | Access token | No |
| Recent-auth confirmation, session list, email-change verify | Access token from a session principal; email-code steps also need their capability cookie | No; confirmation updates the row |
| Password change, billing checkout, billing portal | Access token from a session principal; password change also needs the current password | Yes; a missing row is `401` with cookies cleared. Password change replaces the row in the same transaction |
| Session deletion, email-change start, password set/remove, OAuth connect/disconnect, account deletion, API-key management | Access token plus recent auth | Yes |
| `GET /v1/me`, `GET /v1/billing/subscription`, `/v1/goals*` | Access token, or API key with the route's action | No |
| `/webhooks/*` | Provider signature | No |

- Ordinary routes never read the session row on success. When one fails unexpectedly for a session principal, the route layer reads the row once and returns `401 unauthorized` if it is gone, logging the replaced error at warn level with the request ID, so a token outliving its user or session never yields `500`. A route that succeeds without touching the missing rows can still answer an empty `200` or a `204`.
- `/.well-known/*` responses are public and cacheable for five minutes, so they never carry `Set-Cookie` (no CSRF cookie) and ignore request credentials, including an `Authorization` header. They are served to any origin with `Access-Control-Allow-Origin: *`, never with `Access-Control-Allow-Credentials` or `Vary: Origin`, and an `Origin` outside `CORS_ALLOWED_ORIGINS` is never refused there; every other route still answers an unlisted `Origin` with `403`.
- Other routes not registered for bearer access reject `Authorization: Bearer` with `api_key_not_allowed`; the API-key allowlist is the only bearer surface.
- API keys never satisfy session-only or recent-auth routes, and access tokens never authorize webhooks.

## Refresh Tokens

- Every refresh token a session issues stays recognisable, as a hash, until the session ends, so a superseded token is never mistaken for garbage. Only hashes are stored; no server secret is involved.
- Reuse detection: a superseded token presented more than 30 seconds after its grace timestamp deletes the session. The one exception is the previous token presented within the recovery window (the access-token lifetime plus 60 seconds): a lost response, which rotates again once and consumes that token, so replaying it later is reuse. See [Sessions](sessions.md#refresh) for the full table and the [theft bounds](sessions.md#theft-bounds).
- Residual cases, inherent to rotation: a stolen current token used while the owner is away is undetectable until the owner's next refresh, which then ends the session for both; a stolen current token used exactly once, with the owner refreshing within the recovery window, cannot be told apart from a lost response, so the owner's refresh evicts the thief instead of ending the session. The evicted thief never obtains another refresh token; it can mint access tokens only within 30 seconds of the owner's recovery, and each lives at most one access-token lifetime and never past the session.
- Accepted cost: two rotating responses lost in a row, or one lost response followed by more than the recovery window away, signs the user out.
- The grace and unknown-token paths only read. A refresh or logout cookie that matches nothing never opens a write transaction, so anonymous floods cannot hold SQLite's write lock.
- A session ends after superseding 4 × ⌈`SESSION_EXPIRY` / `ACCESS_TOKEN_EXPIRY`⌉ + 64 refresh tokens, which bounds stored hashes against a client looping on refresh.
- Access tokens expire at the earlier of their lifetime and the session's expiry, wherever they are issued.
- A session ID (the `sid` claim, or an entry in the session list) is not a credential: ending a session requires a valid access token, a genuine refresh token, or recent auth on the session list. Any refresh token the session has issued, current or superseded, logs it out.

## Token Signing

- Sign access tokens with ML-DSA-44 by default; ES256 and RS256 are the only alternatives. The algorithm belongs to the key, never to the token header.
- Publish one active key and any retired verification keys at `/.well-known/jwks.json`, with `kid` set to the RFC 7638 thumbprint. `/.well-known/oauth-authorization-server` lists only `issuer`, `jwks_uri`, and empty response and grant types; there is no OpenID discovery document.
- Before decoding, require exactly three segments, bound the header (256 bytes) and payload (the widest payload the service issues) segments, and accept only canonical unpadded base64url: no `=` padding, whitespace, or standard-alphabet characters, and zero unused trailing bits, so every token has exactly one accepted encoding.
- Verify by `kid`, reject `none` and symmetric algorithms, ignore `jku`, `x5u`, `jwk`, and `x5c`, require `typ: at+jwt`, match `iss` exactly, require `aud` to be exactly the one expected audience (a string or one-element array; a list naming other audiences too is rejected), bound `sub` and `sid` to 64 bytes, and enforce `exp`, `iat`, and `nbf` with 5 seconds of leeway, so a token works for up to 5 seconds past its `exp`. Tokens omit RFC 9068's `client_id` because there are no OAuth clients.
- Instances sharing a database must keep their clocks well within the 30-second refresh grace window of each other.
- RSA keys, active or retired, must be at least 2048 bits with public exponent 65537.
- Rotate signing keys in two phases (see [Configuration](../configuration.md#access-token-keys)): first publish the new public key as a verification key on every instance and wait out the JWKS cache, then switch the signing key and keep the old public key until its tokens have expired. Outside verifiers refetch the JWKS on an unknown `kid`, rate limited, and key revocation lists on `jti` or `sid`, never on the token string.
- Startup fails when `ACCESS_TOKEN_EXPIRY` is outside 30 seconds to 15 minutes, or when the widest token for the configured issuer and signing key would not fit a 4,096-byte cookie.
- Load the signing key from `ACCESS_TOKEN_SIGNING_KEY` or `ACCESS_TOKEN_SIGNING_KEY_FILE` as PKCS #8 PEM (the standard library parses ML-DSA PKCS #8), and retired public keys from `ACCESS_TOKEN_VERIFICATION_KEYS` or its `_FILE` form as PKIX PEM. `make access-token-key` prints a new key.
- Production refuses to start without a configured signing key; development generates an ephemeral ML-DSA-44 key and warns with its `kid` without logging the key.
- AES-256-GCM, HMAC-SHA256, and SHA-256 are not considered quantum-vulnerable. TLS terminates at the deployment proxy, so verify TLS 1.3 with post-quantum key exchange there. Google ID tokens use Google's algorithms, outside this repo's control.

## Ownership And Exposure

- Enforce user or owner scope in repository SQL so accounts cannot access each other's resources.
- Put only `Config.Sanitized()` in request context, mark sensitive model fields `json:"-"`, and prepare account models before serialization.

## Provider Safety

- Protect OAuth state so browsers cannot read or alter backend-owned flow context. The state cookie is single use: each callback clears it before anything else, and logout and every sign-in clear it as well.
- Bound the provider code exchange and the identity lookup (ID-token verification or the GitHub API calls) with a 10-second timeout each.
- Verify inbound OIDC ID tokens through `internal/oidcverify`: discovery and JWKS from the configured issuer, asymmetric algorithms only, exact issuer, audience plus `azp`, expiry, and the nonce bound in OAuth state. `email_verified` counts only as a JSON `true`.
- Discovery loads on the first callback, never at startup, within a five-second bound; failures are not cached. go-oidc fetches, caches, and verifies the issuer's keys; the verifier observes each call's key fetch, and a fetch that fails at the transport level, times out, or returns a non-2xx status, or a verification that exceeds its deadline, is an issuer outage rather than an invalid token. An unreachable issuer hands off `oauth_identity_unavailable` and logs at error level with `issuer_unreachable`, because it stops every sign-in through that provider.
- Reserve `/webhooks/*` for authenticated server-to-server traffic that bypasses CSRF; never place browser, session, or API routes there.
- Verify provider signatures or equivalent authentication, handle duplicates and reordering idempotently when safe, and document intentionally ignored errors with narrow lint comments.

## Middleware And Abuse Controls

- Preserve middleware order: telemetry outermost, correlation before logging, sanitized config before consumers, CSRF before protected handlers, and authentication before authorization. `telemetry.RouteMiddleware` stays directly around the mux.
- When browser code adds a custom header, update CORS and test it through `Access-Control-Request-Headers`.
- Rate-limit auth, token refresh, API-key use, and failed credential checks. The OAuth callback limiter (5 failures per client IP per 15 minutes) counts each callback before it runs and refunds it on success, so a concurrent burst cannot exceed the limit; as a consequence, more than five callbacks in flight at once from one IP get `429`. The refresh limiter counts only presented-but-rejected refresh tokens and acts after the handler, so it never blocks a valid token. Logout limits, per client IP, requests whose refresh cookie matched no session and that ended no session (20 per 15 minutes, then `429` with cookies still cleared); a logout that ends a session is never limited.
- Expose `Retry-After` through CORS so the frontend can honour rate-limit back-off.
- Default to generic forwarded headers and trust forwarded or provider-specific headers only from configured proxy CIDRs.
- In-memory rate limits support one instance; multiple instances require a shared limiter or enforcement by a proxy, load balancer, CDN, or WAF.

## Error Behavior

- Return stable, safe client codes and generic bad-request messages; keep parser details and wrapped errors internal.
- Never log tokens, signing keys, secrets, credentials, authorization headers, provider secrets, or unsanitized request values. The same holds for span attributes and metric labels: log lines name a request's route pattern and never its raw path, of a path no route serves only the leading segments that are the literal start of a registered pattern are recorded, spans drop query strings and record the pattern for a route with a secret path parameter (`{token}`, or one named in `telemetry.WithSecretPathParameters`), and metric labels take values only from short fixed lists, never ids or email addresses.
- A route whose path holds a credential must name that parameter in `telemetry.WithSecretPathParameters`. An outside call whose path or query holds a credential or a personal identifier is recorded with `telemetry.StartClientCall`, never through a wrapped transport. See [Logging](logging.md#calls-with-a-secret-address).
- A panic's text is logged once, cleaned and bounded, and never put on a span; the client sees only a cut connection.
- Reasons for a refusal that the answer keeps vague on purpose go on the log line and span only, never in the body, status, headers, or timing. They are recorded as [decisions](logging.md#decisions), after the transaction that refused, with the same number of notes and facts for every cause.
- A deliberate delay hides only what comes before it. The request line and the span's totals are written after the handler, so branches that a delay makes alike each record one note, also the one in which nothing was refused (`reset_code_emailed`). `TestPasswordResetRecordsTheSameForEveryAccount` holds them to it.
- The line and span of a refused request name the kind of credential it came with and the public id of what is shaped like an API key. Both are read from the headers alone, after the answer, by the same steps for a real key and a made-up one; `api_key_not_allowed` is still answered without looking the key up. A CSRF refusal records whether the header, the cookie, or neither was missing, never the token.
- Some causes are not told apart even in the logs: a reset code that was not needed (no account, or no password) and an API key that was not recognised (no such key id, or a wrong secret). A failed password sign-in, whose line has the address, gets no recorded reason beyond the error it always had. No decision holds an e-mail address.
- Normalized account and recipient emails are the only intentional PII logging exception, so production access and retention must account for them.
- Keep intentional development-only workflow logs out of production and log internal IDs only for diagnostics or audit.

## API Reference

- Serve the Scalar reference with a docs-specific CSP that allows the pinned jsDelivr script and same-origin API requests.
- Keep credentials out of browser storage and disable telemetry, external proxies, plugins, remote fonts, and Scalar Agent.
- Public API-key docs omit browser credentials; non-production session docs use same-origin cookies and require developers to supply the CSRF token for mutations.
