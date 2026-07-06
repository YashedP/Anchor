---
title: "Deployment"
description: "Deploy the backend API service"
order: 31
---

# Deployment

Deploy Boilerplate as a Go backend API service.

## Routing

Use a same-site proxy:

- `/api/*` -> backend
- `/auth/*` -> backend
- `/webhooks/*` -> backend
- `/docs/api/*` -> backend public API-key Swagger UI
- frontend UI paths -> external frontend app

## Environment

Set production values for:

- `APP_ENV=production`
- `APP_URL`
- database connection
- `SESSION_EXPIRY`
- token expiries
- frontend redirect paths
- Stripe secrets and price IDs
- Resend, S3-compatible storage, analytics, and Sentry as needed

Keep object storage private to the app network unless a deployment explicitly
uses direct browser object access. The default avatar flow serves the current
user's avatar through a backend route.

## Build

```bash
go build ./cmd/server
```

Run the resulting server with the configured `PORT`.
