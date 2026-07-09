---
title: "Configuration"
description: "Environment variables for the backend API service"
order: 3
---

# Configuration

Configuration is loaded into `internal/config.Config`. Start from `.env.example`.

## Required Basics

```env
APP_ENV=development
APP_URL=http://localhost:8090
FRONTEND_URL=http://localhost:3000
PORT=8090
DB_DRIVER=sqlite
DB_CONNECTION=./data/lawof100.db?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)
```

`APP_URL` must be the public backend URL used in emails and OAuth callback URLs.
`FRONTEND_URL` is the public frontend URL used for browser redirects after
backend-owned auth and billing flows.
`APP_ENV` must be exactly `development` or `production`; any other value fails
startup instead of falling back to development behavior.

For a split-domain production deployment:

```env
APP_URL=https://project-api.yashjani.com
FRONTEND_URL=https://project.yashjani.com
CORS_ALLOWED_ORIGINS=https://project.yashjani.com
COOKIE_DOMAIN=.yashjani.com
COOKIE_PREFIX=law100_
```

## Frontend Redirects

```env
FRONTEND_APP_PATH=/app/dashboard
FRONTEND_BILLING_PATH=/app/billing
FRONTEND_AUTH_PATH=/auth
FRONTEND_RESET_PASSWORD_PATH=/auth/reset-password
FRONTEND_HOME_PATH=/
```

Backend auth callbacks redirect to stable handoff routes under `FRONTEND_URL`;
the handoff path suffixes are backend/frontend contract constants, not
environment configuration. Backend-owned verification links and OAuth callback
URLs continue to use `APP_URL`.

## Cross-Origin Browser Auth

```env
CORS_ALLOWED_ORIGINS=http://localhost:3000
COOKIE_DOMAIN=
COOKIE_PREFIX=
```

`CORS_ALLOWED_ORIGINS` is a comma-separated list of exact frontend origins that
may send credentialed browser requests. The backend echoes the matching origin
and sets `Access-Control-Allow-Credentials: true`; wildcard origins are rejected.

Leave `COOKIE_DOMAIN` empty for localhost. In production, set it only when the
frontend and API are sibling subdomains that should share cookies, for example
`.yashjani.com`. Clear-cookie responses use the same domain and `Path=/` as
set-cookie responses.

When `COOKIE_DOMAIN` is shared by multiple deployed apps under the same parent
domain, set a unique `COOKIE_PREFIX` such as `law100_`, `crm_`, or `habits_`.
The prefix is added only to browser cookie names, for example
`law100_session_id` and `law100_csrf_token`. It prevents sibling projects from
overwriting each other's auth cookies; token values, JSON fields such as
`csrf_token`, and the `X-CSRF-Token` header stay unchanged. Production startup
requires `COOKIE_PREFIX` whenever `COOKIE_DOMAIN` is set.

## Sessions And Tokens

```env
SESSION_EXPIRY=168h
EMAIL_TOKEN_EXPIRY=10m
OAUTH_STATE_ENCRYPTION_KEY=
TRUSTED_PROXY_CIDRS=
CLIENT_IP_HEADER_STRATEGY=generic
```

Browser auth uses configured opaque session cookies backed by database session
rows. The default cookie name is `session_id`; `COOKIE_PREFIX` changes the
runtime browser cookie name. There is no browser token secret.
`OAUTH_STATE_ENCRYPTION_KEY` is required in every environment and must be
generated with `openssl rand -base64 32`. It encrypts and authenticates the
backend-owned OAuth state cookie. Rotating it invalidates OAuth attempts that
started before the deployment; users can retry after the 10-minute state window.

`TRUSTED_PROXY_CIDRS` is a comma-separated list of reverse-proxy or ingress
CIDRs directly in front of the backend. Forwarded client-IP headers are ignored
unless the immediate peer belongs to this list. Leave it empty for direct client
connections. This is not a list of public VPN providers.

`CLIENT_IP_HEADER_STRATEGY` selects which trusted headers are read after the
immediate peer is trusted. Use `generic` by default. Provider strategies
(`cloudflare`, `fastly`, `cloudfront`) must be enabled only when traffic actually
enters through that provider and trusted proxies do not pass spoofed
client-supplied provider headers. For Cloudflare Tunnel behind Docker Traefik,
use `TRUSTED_PROXY_CIDRS=10.0.1.0/24` and
`CLIENT_IP_HEADER_STRATEGY=cloudflare`.

## Stripe

```env
STRIPE_SECRET_KEY=
STRIPE_WEBHOOK_SECRET=
STRIPE_PORTAL_CONFIGURATION_ID=
STRIPE_PRICE_ID_PRO_MONTHLY=
STRIPE_PRICE_ID_PRO_YEARLY=
STRIPE_PRICE_ID_ENTERPRISE_MONTHLY=
STRIPE_PRICE_ID_ENTERPRISE_YEARLY=
```

Stripe is the default production provider. Provider implementations are
registered independently, external IDs are scoped by provider, and free
subscriptions use the neutral provider value `none`.

`STRIPE_PORTAL_CONFIGURATION_ID` must point at a Customer Portal configuration
where subscription upgrades invoice immediately, downgrades are scheduled for
the next period, and cancellations happen at period end.

## Email, Storage, And Observability

Set Resend variables for transactional email, S3-compatible object storage variables for avatar uploads, and optional Sentry/analytics variables as needed.

S3-compatible storage is required in every environment. Set `S3_REGION` and
`S3_BUCKET`; for SeaweedFS and other custom endpoints, also set `S3_ENDPOINT`
and keep `S3_FORCE_PATH_STYLE=true`. Static `S3_ACCESS_KEY` and
`S3_SECRET_KEY` values must be supplied together, but both may be omitted when
the AWS SDK default credential chain provides workload identity.
