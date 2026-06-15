---
title: "PostgreSQL"
description: "Use PostgreSQL instead of SQLite"
order: 32
---

# PostgreSQL

SQLite is the default. Use PostgreSQL for multi-server deployments or when your product needs PostgreSQL-specific operations.

## Config

```env
DB_DRIVER=pgx
DB_CONNECTION=postgres://boilerplate:dev_password@localhost:5432/boilerplate?sslmode=disable
```

Migrations run automatically on startup through goose.

## Development

Create a local database, update `.env`, then run:

```bash
make run
```
