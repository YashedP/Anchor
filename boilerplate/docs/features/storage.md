---
title: "Storage"
description: "S3-compatible object storage"
order: 13
---

# Storage

The backend uses S3-compatible object storage for user files such as avatars.
The object store can remain private because the application controls file access
and streams user-owned files through authenticated backend behavior.

## Product Behavior

Avatar uploads are validated, normalized, and associated with the current
profile. Replacing or deleting an avatar updates both product state and object
storage best-effort.

## Deployment Model

Any S3-compatible provider can be used, including AWS S3, Cloudflare R2,
DigitalOcean Spaces, Backblaze B2, MinIO, or SeaweedFS. Products that need large
direct browser transfers can add presigned URLs later with provider-specific
hardening.

## Maintenance

Because object storage and the database are separate systems, production should
eventually include reconciliation that reports or removes objects no longer
referenced by product records.
