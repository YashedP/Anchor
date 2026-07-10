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
users should land on the frontend. Verification links, OAuth callbacks, API
requests, and provider webhooks should reach the backend.

## Production Readiness

Before production, configure real database, storage, email, billing, OAuth,
cookie, CORS, and secret values. Production startup should fail rather than run
with missing provider credentials or unsafe defaults.

## Dokploy Compose

Create a Dokploy Compose resource for this repository and set its Compose path
to `./boilerplate/compose.yaml`. Configure production variables in Dokploy's
Compose environment editor; Dokploy writes them to the `.env` file loaded by
the service.

The backend container listens on port `80`. The Compose file uses `expose`
instead of publishing a host port, leaving domains, certificates, Cloudflare
tunnels, and Traefik routing to the deployment environment. Do not set `PORT`
in Dokploy because the Compose service sets it explicitly.

Use separately managed PostgreSQL and S3-compatible storage:

```env
DB_DRIVER=pgx
DB_CONNECTION=postgres://user:password@postgres-host:5432/database
S3_ENDPOINT=https://s3.example.com
S3_REGION=us-east-1
S3_BUCKET=my-app-prod
S3_ACCESS_KEY=my-app-prod-key
S3_SECRET_KEY=replace-me
S3_FORCE_PATH_STYLE=true
```

Use provider-appropriate TLS parameters in the PostgreSQL connection string and
create the S3 bucket before deployment. For the home infrastructure SeaweedFS
service, use its private S3 endpoint and a bucket and credentials dedicated to
this application.

Dokploy should report the service healthy through `GET /health`. The probe is
deliberately process-only: configuration validation, database connectivity,
migrations, and storage initialization complete before the HTTP server starts,
while restarting the process cannot repair a transient external dependency
outage. The exact health route bypasses application middleware, so it never
reads session or API-key state, generates CSRF cookies or CSP nonces, or depends
on the database after startup.

Configure an hourly Dokploy Compose scheduled job for service `boilerplate`:

```text
./dbcleanup -batch-size=500 -max-batches=10
```

After deployment, verify `/health`, `/api/v1/session`, OAuth callback URLs,
Stripe webhook delivery, S3 avatar operations, cleanup-job logs, and resolved
client IPs. `TRUSTED_PROXY_CIDRS` must match the actual proxy network used by
the deployment; do not copy an unrelated CIDR.

## Operational Expectations

Keep object storage private unless the product intentionally supports direct
browser file access. Run database migrations, health checks, logs, backups, and
provider webhook monitoring as normal production operations.
