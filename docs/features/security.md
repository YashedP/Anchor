---
title: "Security"
description: "Security controls for the backend API"
order: 16
---

# Security

Security uses server-side sessions, explicit browser protections, limited machine credentials, and narrow provider trust.

## Browser Safety

- Keep session tokens in HttpOnly cookies, require CSRF for browser mutations, allow only trusted frontend origins, and minimize cookie scope.
- Sensitive account changes require recent auth; password recovery revokes old sessions, and matching emails never authorize silent OAuth linking.
- Hash session and browser-handoff secrets, expose raw values only to the cookie or handoff that needs them, and use constant-time comparisons where applicable.
- Treat onboarding as frontend UX state stored in `users.onboarded_at`, not backend authorization, generic route gates, or state inferred from profiles or request context; `requires_onboarding` only informs frontend routing.

## Ownership And Exposure

- Enforce user or owner scope in repository SQL so accounts cannot access each other's resources.
- Put only `Config.Sanitized()` in request context, mark sensitive model fields `json:"-"`, and prepare account models before serialization.

## Provider Safety

- Protect OAuth state so browsers cannot read or alter backend-owned flow context.
- Reserve `/webhooks/*` for authenticated server-to-server traffic that bypasses CSRF; never place browser, session, or API routes there.
- Verify provider signatures or equivalent authentication, handle duplicates and reordering idempotently when safe, and document intentionally ignored errors with narrow lint comments.

## Middleware And Abuse Controls

- Preserve middleware order: correlation before logging, sanitized config before consumers, CSRF before protected handlers, and authentication before authorization.
- When browser code adds a custom header, update CORS and test it through `Access-Control-Request-Headers`.
- Rate-limit auth, API-key use, and failed credential checks.
- Default to generic forwarded headers and trust forwarded or provider-specific headers only from configured proxy CIDRs.
- In-memory rate limits support one instance; multiple instances require a shared limiter or enforcement by a proxy, load balancer, CDN, or WAF.

## Error Behavior

- Return stable, safe client codes and generic bad-request messages; keep parser details and wrapped errors internal.
- Never log tokens, secrets, credentials, authorization headers, provider secrets, or unsanitized request values.
- Normalized account and recipient emails are the only intentional PII logging exception, so production access and retention must account for them.
- Keep intentional development-only workflow logs out of production and log internal IDs only for diagnostics or audit.

## API Reference

- Serve the Scalar reference with a docs-specific CSP that allows the pinned jsDelivr script and same-origin API requests.
- Keep credentials out of browser storage and disable telemetry, external proxies, plugins, remote fonts, and Scalar Agent.
- Public API-key docs omit browser credentials; non-production session docs use same-origin cookies and require developers to supply the CSRF token for mutations.
