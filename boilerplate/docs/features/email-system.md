---
title: "Email System"
description: "Transactional email and newsletter signup"
order: 14
---

# Email System

Email is handled by Resend in production and logged in development when no API key is configured.

## Transactional Email

Auth and account flows send emails for verification, magic links, password recovery, and email changes. Email links point to backend-owned verification routes, which then redirect to the frontend.

## Newsletter

```text
POST /api/v1/newsletter/subscribe
```

The endpoint accepts JSON `{ "email": "person@example.com" }`, normalizes the email, and returns `202 Accepted` for valid requests.
