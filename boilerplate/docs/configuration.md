---
title: "Configuration"
description: "Environment variables for the backend API service"
order: 3
---

# Configuration

Configuration controls how the backend identifies itself, talks to the frontend,
stores data, sends email, bills customers, and protects browser sessions.

## Core Ideas

- The backend has its own public URL for API calls, webhooks, verification
  links, and OAuth callbacks.
- The frontend has its own public URL for user-facing app pages and redirect
  destinations.
- Production should fail fast when required secrets or provider settings are
  missing.
- Development should be easy to run locally while still using the same security
  model as production.

## Browser Auth Across Domains

When the frontend and backend are on different sibling subdomains, the backend
allows only explicitly trusted frontend origins to make cookie-backed browser
requests. Cookies can be scoped to the shared parent domain when both subdomains
belong to the same product.

For local development, keep cookie sharing simple and avoid setting a shared
domain. For production, use a shared cookie domain only when the frontend and API
are part of the same trusted site.

## Secrets

Session, OAuth, API-key, email, storage, billing, and webhook secrets should be
separate. Reusing one secret across unrelated features makes rotation harder and
widens the blast radius of a leak.

## Providers

Stripe, Resend, and S3-compatible storage are configured externally. The backend
should know only the provider credentials and product-level identifiers it needs
to operate; product copy, screens, and customer-facing decisions stay outside
the backend.

## Billing Mode

Every production deployment must explicitly set `BILLING_ENABLED=true` or
`BILLING_ENABLED=false`. Development defaults to disabled billing.

When billing is disabled, Stripe credentials and Price IDs are optional.
Subscription and entitlement reads continue to use the built-in free plan, but
checkout and customer-portal requests return `503 billing_unavailable` and
payment webhooks return `404`.

The session bootstrap response exposes `public_config.billing_enabled`.
Frontends should use that field to show or hide pricing, checkout, and
billing-portal UI. Do not infer availability from `subscription.provider`;
free accounts use `provider: "none"` even when billing is enabled.

## Operational Defaults

Local SQLite is convenient for development. PostgreSQL is the production-ready
database path for multi-server deployments. Object storage is required so file
behavior is consistent across environments.
