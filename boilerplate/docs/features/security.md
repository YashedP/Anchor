---
title: "Security"
description: "Security controls for the backend API"
order: 16
---

# Security

Security is built around server-side sessions, explicit browser protections,
limited machine credentials, and narrow provider trust.

## Browser Safety

Sessions use HttpOnly cookies so frontend JavaScript does not handle raw session
tokens. State-changing browser requests require CSRF protection. Cross-origin
browser access is limited to trusted frontend origins and cookie scopes are kept
as narrow as the deployment allows.

## Account Safety

Sensitive account changes require recent auth. Password recovery revokes old
sessions after the password is replaced. OAuth linking never happens silently
just because an email address matches.

## Provider Safety

Webhook-style traffic is treated as server-to-server traffic and must prove
provider authenticity before it changes product state. OAuth state is protected
so a browser cannot read or tamper with the backend-owned flow context.

## Abuse Controls

Auth attempts, API-key use, and failed credential checks have rate limits.
Client IP handling is deployment-aware so forwarded headers are trusted only
when traffic comes through an expected proxy. Rate-limit state is intentionally
kept in process memory for the boilerplate's single-instance default. Deployments
that run multiple application instances must enforce limits through a shared
limiter or an upstream reverse proxy, load balancer, CDN, or WAF.

## Error Behavior

Client errors use stable, safe error codes. Internal details, secrets, raw
tokens, credentials, and provider payloads should not be exposed to users or
logs.
