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

## Frontend Redirects

```env
FRONTEND_APP_PATH=/app/dashboard
FRONTEND_ONBOARDING_PATH=/auth/onboarding
FRONTEND_SETTINGS_PATH=/app/settings
FRONTEND_BILLING_PATH=/app/billing
FRONTEND_AUTH_PATH=/auth
FRONTEND_AUTH_ERROR_PATH=/auth/error
FRONTEND_HOME_PATH=/
```

The backend redirects to these frontend-owned paths after OAuth, magic link, password reset, and email-change flows.

## Sessions And Tokens

```env
SESSION_EXPIRY=168h
EMAIL_TOKEN_EXPIRY=10m
```

Browser auth uses opaque `session_id` cookies backed by database session rows. There is no browser token secret.

## Stripe

```env
STRIPE_SECRET_KEY=
STRIPE_WEBHOOK_SECRET=
STRIPE_PRICE_ID_PRO_MONTHLY=
STRIPE_PRICE_ID_PRO_YEARLY=
STRIPE_PRICE_ID_ENTERPRISE_MONTHLY=
STRIPE_PRICE_ID_ENTERPRISE_YEARLY=
```

Stripe is the only billing provider in this backend.

## Email, Storage, And Observability

Set Resend variables for transactional email, S3-compatible storage variables for avatar uploads, and optional Sentry/analytics variables as needed.
