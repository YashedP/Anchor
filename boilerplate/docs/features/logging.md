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

Normalized account and recipient email addresses are an intentional operational
PII exception for authentication and email-delivery diagnostics. Production log
stores must restrict access, define retention, and support deletion obligations.
This exception never extends to tokens, credentials, or arbitrary request data.

Error tracking can be enabled in production when the product needs external
alerting and issue aggregation.
