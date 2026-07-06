---
title: "Security"
description: "Security controls for the backend API"
order: 16
---

# Security

## Sessions

Browser sessions use a configured HttpOnly session cookie. The default cookie
name is `session_id`; deployments can prefix it with `COOKIE_PREFIX`, for example
`law100_session_id`. Session rows store token hashes and expiry times. Logout
and account deletion revoke the active session.

## CSRF

Safe methods receive a CSRF cookie and context token. State-changing API requests must send the same token in `X-CSRF-Token`.

Clients get the token from:

```text
GET /api/v1/session
```

CSRF is bypassed for state-changing requests under the reserved `/webhooks/*`
namespace. Webhook handlers must verify their own authentication mechanism, such
as provider signatures. Do not place browser, session, or normal API routes under
`/webhooks/*`.

## Cross-Origin Auth

Credentialed browser requests are allowed only from exact origins configured in
`CORS_ALLOWED_ORIGINS`. The backend echoes the matching origin, sets
`Access-Control-Allow-Credentials: true`, and handles `OPTIONS` preflight before
CSRF and auth middleware. Do not configure wildcard CORS for cookie-backed auth.

For sibling production subdomains such as `project.yashjani.com` and
`project-api.yashjani.com`, set `COOKIE_DOMAIN=.yashjani.com`. Leave
`COOKIE_DOMAIN` empty for localhost. Session, CSRF, login-attempt, password-reset
grant, and OAuth state cookies use `HttpOnly`, `SameSite=Lax`, `Path=/`, and
`Secure` in production; clear-cookie responses use the same domain/path.

`COOKIE_DOMAIN=.yashjani.com` makes sibling subdomains part of the browser cookie
boundary. If multiple trusted projects share that parent domain, set a unique
`COOKIE_PREFIX` per project, such as `law100_` or `crm_`, so their session, CSRF,
login-attempt, password-reset grant, and OAuth state cookies cannot overwrite
each other. Prefixing avoids collisions; authorization still depends on the
server validating opaque token hashes and OAuth state encryption.

## API Errors

API failures return Problem Details JSON with a stable `code` field. Auth failures return `401`; onboarding failures return `403`.

## Headers

The security middleware sets frame, MIME-sniffing, referrer, permissions, and CSP headers. Configure analytics hosts through environment variables. File access is served through application routes, so object storage endpoints do not need to be browser-visible.

## Rate Limits

Auth initiation routes are rate-limited, including password login, magic link, forgot password, and OAuth entry/callback routes.

Client IP resolution trusts forwarded client-IP headers only when the immediate
peer is inside `TRUSTED_PROXY_CIDRS`. With no trusted proxies, the backend
always uses `RemoteAddr`. `CLIENT_IP_HEADER_STRATEGY` defaults to `generic` and
must be changed explicitly before provider-specific headers such as
`CF-Connecting-IP`, `Fastly-Client-IP`, or `CloudFront-Viewer-Address` are read.

This is separate from the recommended same-site frontend proxy. The frontend
proxy controls which application paths reach the backend; trusted-proxy CIDRs
control whether the immediate network peer may supply client-IP forwarding
headers. Prefer limiting `TRUSTED_PROXY_CIDRS` to ingress proxies. Broad Docker
subnets can be a practical compromise for unstable proxy container IPs, but they
also mean other containers on that subnet could intentionally forge enabled
proxy headers.

## OAuth State

OAuth state cookies are encrypted and authenticated with AES-GCM using
`OAUTH_STATE_ENCRYPTION_KEY`, so the browser cannot read or tamper with the
backend-owned state envelope. The random provider `state` value remains visible
in the OAuth redirect and is checked against the encrypted cookie during the
callback.
