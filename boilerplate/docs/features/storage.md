---
title: "Storage"
description: "S3-compatible object storage"
order: 13
---

# Storage

Boilerplate requires S3-compatible object storage in every environment. The
application owns file access and streams the authenticated user's avatar through
an account route, so the object store can stay private on the host or container
network.

Note: this is intentional. Avatar bytes flow through the backend response
because S3-compatible storage is expected to be reachable by the app, not
directly by public browsers.

## Configuration

```env
S3_REGION=us-east-1
S3_BUCKET=my-app-dev
S3_ACCESS_KEY=
S3_SECRET_KEY=
S3_ENDPOINT=http://localhost:8333
S3_FORCE_PATH_STYLE=true
```

Use SeaweedFS, AWS S3, Cloudflare R2, DigitalOcean Spaces, Backblaze B2, MinIO,
or another S3-compatible service. Static access and secret keys must be supplied
together; omit both only when the AWS SDK default credential chain provides
workload identity.

`S3_FORCE_PATH_STYLE` defaults to true when `S3_ENDPOINT` is set. SeaweedFS
requires path-style access. AWS S3 can leave `S3_ENDPOINT` empty and use virtual
host style.

## Avatar API

- `POST /api/v1/account/avatar` replaces the current profile avatar using
  multipart field `avatar` and returns `204 No Content`.
- Uploads are capped at 5 MB, validated as images, normalized to JPEG, and stored
  in object storage.
- Clients should refetch `GET /api/v1/account/avatar` after upload when they
  need the new image bytes.
- `GET /api/v1/account/avatar` streams the authenticated user's current avatar.
  Clients may use conditional requests to avoid downloading unchanged avatars;
  unchanged avatars return `304 Not Modified` with no body.
- `DELETE /api/v1/account/avatar` removes the current avatar record and object.

SeaweedFS and other object stores are not exposed directly to browsers in the
default application flow. Future products should add domain-specific file routes
case by case. Presigned URLs can be added later for large files or direct
browser transfers if the deployment intentionally exposes the object store
through a hardened HTTPS endpoint.
