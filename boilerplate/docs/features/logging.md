---
title: "Logging"
description: "Structured logging and request logging"
order: 18
---

# Logging

Boilerplate uses structured logging through `log/slog`.

## Request Logging

The request logging middleware records method, path, status, duration, and request metadata. No secrets should be logged.

## Error Tracking

Set `SENTRY_DSN` to enable Sentry integration. Leave it empty to use local structured logs only.
