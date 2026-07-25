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
- `anchor:read` reads Anchor settings, automations, and notifications.
- `anchor:manage` manages settings, automations, and notification actions.
- `automations:trigger` invokes API triggers and creates notifications.

The automation API uses `automation_type` to distinguish a `reminder` from an
`api_trigger`. Notifications refer back to their reusable definition with
`automation_id`.

## API reference

Open the **API Docs** link in the public navigation for the deployed Swagger UI. It documents the complete API-key surface, authorization requirements, Problem Details errors, and schemas.
