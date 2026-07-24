---
title: API keys
description: Create scoped API credentials and call Anchor safely.
order: 10
---

## Create a key

Open **Settings**, choose **API credentials**, and create a key with only the actions the integration needs. The raw secret is shown once; Anchor stores only its hash.

Send the key in the `Authorization` header:

```http
Authorization: Bearer anchor_your_key
Accept: application/json
```

Keys can have a not-before time, expiry, and IP allowlist. Revoke a key immediately if it may have been exposed.

## Permissions

- `account:read` reads the current account identity.
- `anchor:read` reads Anchor settings, rules, and notifications.
- `anchor:manage` manages settings, rules, and notification actions.
- `rules:trigger` triggers rules.

## API reference

Open the **API Docs** link in the public navigation for the deployed Swagger UI. It documents the complete API-key surface, authorization requirements, Problem Details errors, and schemas.
