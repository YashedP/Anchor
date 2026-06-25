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
PORT=8090
DB_DRIVER=sqlite
DB_CONNECTION=./data/lawof100.db?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)
```

`APP_URL` must be the public backend URL used in emails and OAuth callback URLs.
`APP_ENV` must be exactly `development` or `production`; any other value fails
startup instead of falling back to development behavior.

## Frontend Redirects

```env
FRONTEND_APP_PATH=/app/dashboard
FRONTEND_ONBOARDING_PATH=/auth/onboarding
FRONTEND_SETTINGS_PATH=/app/settings
FRONTEND_BILLING_PATH=/app/billing
FRONTEND_AUTH_PATH=/auth
FRONTEND_AUTH_ERROR_PATH=/auth/error
FRONTEND_RESET_PASSWORD_PATH=/auth/reset-password
FRONTEND_HOME_PATH=/
```

The backend redirects to these frontend-owned paths after OAuth, magic link, password reset, and email-change flows.

## Sessions And Tokens

```env
SESSION_EXPIRY=168h
EMAIL_TOKEN_EXPIRY=10m
TRUSTED_PROXY_CIDRS=
```

Browser auth uses opaque `session_id` cookies backed by database session rows. There is no browser token secret.

`TRUSTED_PROXY_CIDRS` is a comma-separated list of reverse-proxy or ingress
CIDRs directly in front of the backend. Forwarded client-IP headers are ignored
unless the immediate peer belongs to this list. Leave it empty for direct
client connections. This is not a list of public VPN providers.

## Stripe

```env
STRIPE_SECRET_KEY=
STRIPE_WEBHOOK_SECRET=
STRIPE_PRICE_ID_PRO_MONTHLY=
STRIPE_PRICE_ID_PRO_YEARLY=
STRIPE_PRICE_ID_ENTERPRISE_MONTHLY=
STRIPE_PRICE_ID_ENTERPRISE_YEARLY=
```

Stripe is the default production provider. Provider implementations are
registered independently, external IDs are scoped by provider, and free
subscriptions use the neutral provider value `none`.

## Email, Storage, And Observability

Set Resend variables for transactional email, S3-compatible object storage variables for avatar uploads, and optional Sentry/analytics variables as needed.

S3-compatible storage is required in every environment. Set `S3_REGION` and
`S3_BUCKET`; for SeaweedFS and other custom endpoints, also set `S3_ENDPOINT`
and keep `S3_FORCE_PATH_STYLE=true`. Static `S3_ACCESS_KEY` and
`S3_SECRET_KEY` values must be supplied together, but both may be omitted when
the AWS SDK default credential chain provides workload identity.
