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
CORS, access-token signing key, and secret values. Every instance must use the
same `ACCESS_TOKEN_SIGNING_KEY`; see [Configuration](../configuration.md) for
generation and rotation. Set `BILLING_ENABLED` explicitly; Stripe configuration
is required only when enabled.

Instances sharing a database must keep their clocks synchronised (NTP) to well
within the 30-second refresh grace window, because refresh-token classification
compares timestamps written by different instances. They must also use the same
billing setting. Clear
provider-linked subscriptions and pending or completed checkout reservations
before disabling billing.

The base server does not embed Go's IANA timezone database because its current
features do not resolve named zones on the server. A derived product that calls
`time.LoadLocation` with IANA names such as `America/New_York` must blank-import
`time/tzdata` from its server main package so those zones remain available in
minimal container images.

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

## Monitoring

Logs need no setup: the container prints JSON lines and the host's collector
reads Docker's log files. To send traces and metrics, set
`OTEL_EXPORTER_OTLP_ENDPOINT` to the OTLP/HTTP address of a collector the
container can reach, such as `http://otelcol-agent:4318` (not the gRPC port,
4317), and `OTEL_SERVICE_NAME` to the process name; see
[Configuration](../configuration.md#monitoring). A collector that is down never
blocks a deploy or a request; the telemetry is dropped.

## Operational Expectations

Keep object storage private unless the product intentionally supports direct
browser file access. Run database migrations, health checks, logs, backups, and
provider webhook monitoring as normal production operations.

The public Scalar API reference loads a pinned browser bundle from jsDelivr, while its OpenAPI document and all request-testing traffic remain on the deployed API origin.
Verify `/docs/api/` after deployment and confirm `/docs/session/` returns `404` in production.
Verify `/.well-known/jwks.json` publishes the expected `kid`. Deploying the
JWT-session release ends existing browser sessions, so users sign in once.
