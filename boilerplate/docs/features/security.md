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

Webhooks under `/webhooks/*` are excluded from CSRF validation.

## API Errors

API failures return Problem Details JSON with a stable `code` field. Auth failures return `401`; onboarding failures return `403`.

## Headers

The security middleware sets frame, MIME-sniffing, referrer, permissions, and CSP headers. Configure storage and analytics hosts through environment variables.

## Rate Limits

Auth initiation routes are rate-limited, including password login, magic link, forgot password, and OAuth entry/callback routes.
