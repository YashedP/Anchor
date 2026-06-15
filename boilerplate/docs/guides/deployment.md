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
- `/docs/*` -> backend Swagger UI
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
- Resend, storage, analytics, and Sentry as needed

## Build

```bash
go build ./cmd/server
```

Run the resulting server with the configured `PORT`.
