---
title: "SeaweedFS"
description: "Run SeaweedFS as private S3-compatible object storage"
order: 32
---

# SeaweedFS

SeaweedFS is a lightweight S3-compatible storage option for local development or
self-hosted deployments.

## When To Use It

Use SeaweedFS when you want an object store that behaves like S3 without relying
on a cloud provider during development. Production deployments should still pin
versions, persist data outside containers, back up buckets, and monitor disk
capacity.

## App Isolation

Prefer one bucket per app and environment. Separate buckets make ownership,
cleanup, backup, and incident response easier to reason about.

One SeaweedFS instance can host separate buckets for multiple applications and
environments. After adding the shared endpoint and administrative credentials to
the application's `.env`, provision its bucket with:

```bash
make create-bucket BUCKET=my-app-dev
```

The command creates the bucket when needed and updates that application's
`S3_BUCKET`. The backend does not create buckets during startup.

Avoid putting emails, tenant names, or other sensitive identifiers into object
paths. The application should use opaque storage keys.

## Network Model

Keep the S3 API private to the application network by default. If a product later
needs direct browser uploads or downloads, expose storage through a hardened
HTTPS path and add presigned URL rules intentionally.
