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

## Operational Expectations

Keep object storage private unless the product intentionally supports direct
browser file access. Run database migrations, health checks, logs, backups, and
provider webhook monitoring as normal production operations.
