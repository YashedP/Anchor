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

## Access-Token Keys

The backend signs browser access tokens and is their issuer; `APP_URL` is both
the issuer and the audience. `ACCESS_TOKEN_EXPIRY` sets the access-token
lifetime (default `5m`, at most `SESSION_EXPIRY`), which is also how long
revocation lags on ordinary routes.

`ACCESS_TOKEN_SIGNING_KEY` holds the active PKCS #8 PEM private key: ML-DSA-44
by default, or ES256 or RS256. Generate one with `make access-token-key`, which
prints single-line PEM with literal `\n` separators for env files, or mount a
PEM file and set `ACCESS_TOKEN_SIGNING_KEY_FILE` instead. Production refuses to
start without it; development uses an ephemeral key, so tokens do not survive a
restart and browsers refresh. Every instance must share the same key.

To rotate, derive the old key's public PEM with
`go run ./cmd/accesstokenkey -public < old.pem`, add it to
`ACCESS_TOKEN_VERIFICATION_KEYS` (or `_FILE`), and set the new signing key.
Remove the retired key after at least one access-token lifetime plus verifier
cache time (five minutes for `/.well-known/jwks.json`).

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
