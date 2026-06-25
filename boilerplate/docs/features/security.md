---
title: "Security"
description: "Security controls for the backend API"
order: 16
---

# Security

## Sessions

Browser sessions use the `session_id` HttpOnly cookie. Session rows store token hashes and expiry times. Logout and account deletion revoke the active session.

## CSRF

Safe methods receive a CSRF cookie and context token. State-changing API requests must send the same token in `X-CSRF-Token`.

Clients get the token from:

```text
GET /api/v1/session
```

CSRF is bypassed only for registered
`POST /webhooks/payment/{provider}` routes. Unknown providers and all other
state-changing routes remain protected. Provider signature verification remains
mandatory.

## API Errors

API failures return Problem Details JSON with a stable `code` field. Auth failures return `401`; onboarding failures return `403`.

## Headers

The security middleware sets frame, MIME-sniffing, referrer, permissions, and CSP headers. Configure analytics hosts through environment variables. Public files are served through the application, so object storage endpoints do not need to be browser-visible.

## Rate Limits

Auth initiation routes are rate-limited, including password login, magic link, forgot password, and OAuth entry/callback routes.

Client IP resolution trusts `X-Forwarded-For` and `X-Real-IP` only when the
immediate peer is inside `TRUSTED_PROXY_CIDRS`. With no trusted proxies, the
backend always uses `RemoteAddr`.

This is separate from the recommended same-site frontend proxy. The frontend
proxy controls which application paths reach the backend; trusted-proxy CIDRs
control whether the immediate network peer may supply client-IP forwarding
headers.
