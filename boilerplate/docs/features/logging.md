---
title: "Logging"
description: "Structured logging and request logging"
order: 18
---

# Logging

The backend uses structured logs for request visibility, operational debugging,
and security-sensitive workflows.

Logs should help answer what happened without exposing secrets. Raw tokens,
credentials, authorization headers, provider secrets, and sensitive request
payloads should never be logged.

Error tracking can be enabled in production when the product needs external
alerting and issue aggregation.
