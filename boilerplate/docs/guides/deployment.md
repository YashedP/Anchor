---
title: "Deployment"
description: "Deploy the backend API service"
order: 31
---

# Deployment

Deploy Boilerplate as the backend half of a product. The frontend owns user
screens, while the backend owns APIs, browser auth handoffs, webhooks, storage,
email, billing, and content data.

## Routing Model

Use a clear split between frontend pages and backend-owned traffic. Browser
users should land on the frontend. OAuth callbacks, API requests, and provider
webhooks should reach the backend; credential emails use codes submitted by the
frontend rather than backend verification links.

## Production Readiness

Before production, configure real database, storage, email, OAuth, cookie,
CORS, and secret values. Explicitly set `BILLING_ENABLED=true` or
`BILLING_ENABLED=false`; Stripe configuration is required only in the enabled
mode. Production startup should fail rather than run with missing required
provider credentials or unsafe defaults.

All application instances that share a database must use the same billing
setting. Before changing an existing Stripe deployment to disabled billing,
clear its provider-backed subscription relationships and pending or completed
checkout reservations. Startup rejects disabled billing while that durable
state remains; expired reservations do not block startup.

## Dokploy Compose

Dokploy deploys the repository through its Compose definition and supplies
production configuration through its environment editor. The backend exposes
only its internal port; routing and certificates remain deployment concerns.
Configure Dokploy to use `compose.yaml` alone. The
`compose.development.yaml` overlay is reserved for local Make targets because it
publishes the API on the host development port.

Use externally managed PostgreSQL and S3-compatible storage. Configure an
hourly cleanup job, database and bucket backups, and the deployment-specific
trusted proxy network.

The cleanup command processes both expired database state and durable
object-deletion jobs left by account removal. It requires the same object
storage configuration as the API; failed deletions remain queued with capped
backoff and make the cleanup run report failure for operational alerting.

The process-only health check bypasses application middleware and external
dependencies. After deployment, verify authentication callbacks, webhooks,
storage operations, cleanup logs, and client IP resolution.

## Operational Expectations

Keep object storage private unless the product intentionally supports direct
browser file access. Run database migrations, health checks, logs, backups, and
provider webhook monitoring as normal production operations.
