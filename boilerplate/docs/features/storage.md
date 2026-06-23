---
title: "Storage"
description: "S3-compatible file storage"
order: 13
---

# Storage

Boilerplate uses local filesystem storage in development and S3-compatible
storage in production.

## Local Development

Development files are stored below `STORAGE_LOCAL_ROOT`. Public objects are
served by the backend from `/uploads/`; for example, a stored public avatar is
available beneath `http://localhost:8090/uploads/`. This mount is development
infrastructure and is not enabled in production.

## Production Config

```env
S3_REGION=auto
S3_BUCKET=my-app-dev
S3_ACCESS_KEY=
S3_SECRET_KEY=
S3_ENDPOINT=https://<account-id>.r2.cloudflarestorage.com
```

Use Cloudflare R2, AWS S3, DigitalOcean Spaces, Backblaze B2, or another compatible service.
Production requires the region and bucket. Static access and secret keys must
be supplied together; omit both to use the AWS SDK default credential chain,
including IAM roles, web identity, or container task roles.

## Avatar API

- `POST /api/v1/account/avatar` uploads multipart field `avatar`.
- `DELETE /api/v1/account/avatar` removes the current avatar.

Returned user resources include the canonical avatar URL when present.
Private URL generation fails closed: a presign error is returned instead of
falling back to a public or direct object URL.
