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

Production requires an explicit `BILLING_ENABLED`; development defaults to
`false`. Disabled billing keeps free entitlements but disables Stripe routes and
requirements. Frontends should use `public_config.billing_enabled`, not the
subscription provider.

## Operational Defaults

Local SQLite is convenient for development. PostgreSQL is the production-ready
database path for multi-server deployments. Object storage is required so file
behavior is consistent across environments.
