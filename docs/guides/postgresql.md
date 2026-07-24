---
title: "PostgreSQL"
description: "Use PostgreSQL instead of SQLite"
order: 32
---

# PostgreSQL

SQLite is convenient for local development. PostgreSQL is the preferred choice
for production deployments that need multiple app instances, stronger
operational tooling, and mature backup/restore workflows.

The product behavior should be the same across supported databases. Database
differences should stay behind migrations and repositories, not leak into
frontend or product decisions.
