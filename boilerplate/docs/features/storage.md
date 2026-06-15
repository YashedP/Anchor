---
title: "Storage"
description: "S3-compatible file storage"
order: 13
---

# Storage

Boilerplate supports S3-compatible storage for avatar uploads and future file features.

## Config

```env
S3_REGION=auto
S3_BUCKET=my-app-dev
S3_ACCESS_KEY=
S3_SECRET_KEY=
S3_ENDPOINT=https://<account-id>.r2.cloudflarestorage.com
```

Use Cloudflare R2, AWS S3, DigitalOcean Spaces, Backblaze B2, or another compatible service.

## Avatar API

- `POST /api/v1/account/avatar` uploads multipart field `avatar`.
- `DELETE /api/v1/account/avatar` removes the current avatar.

Returned user resources include the canonical avatar URL when present.
