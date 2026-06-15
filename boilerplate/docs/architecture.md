---
title: "Architecture"
description: "Backend architecture and layering"
order: 4
---

# Architecture

Boilerplate is a single Go backend service with explicit layers.

```text
HTTP request
  -> Handler
  -> Service
  -> Repository
  -> Database
```

## Layers

- `internal/routes`: stdlib `net/http` route registration and middleware chain.
- `internal/handler`: JSON request parsing, validation, and response serialization.
- `internal/service`: business rules, transactions, external services.
- `internal/repository`: raw SQL data access through sqlx.
- `internal/model`: shared domain/data structs.
- `internal/api`: response, request, pagination, and Problem Details helpers.

## API Surface

All application APIs live under `/api/v1/*`. Non-API backend-owned routes are limited to OAuth/verification callbacks, payment webhooks, SEO endpoints, and Swagger.

## Adding A Feature

Add model, repository, service, handler, route, migration, Swagger annotations, and tests. Keep the response shape resource-oriented and use Problem Details for errors.
