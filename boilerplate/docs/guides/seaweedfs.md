---
title: "SeaweedFS"
description: "Run SeaweedFS as private S3-compatible object storage"
order: 32
---

# SeaweedFS

SeaweedFS can run as the shared S3-compatible object store for one or more
Boilerplate applications. Keep the S3 API private to the app network by default;
the backend streams the current user's avatar through an account route.

## Ground Zero Server

Start with a pinned SeaweedFS image and persistent host data:

```bash
docker volume create seaweedfs-data

docker run -d --name seaweedfs \
  --restart unless-stopped \
  -p 127.0.0.1:8333:8333 \
  -v seaweedfs-data:/data \
  -e AWS_ACCESS_KEY_ID=my-app-dev-key \
  -e AWS_SECRET_ACCESS_KEY=my-app-dev-secret \
  -e S3_BUCKET=my-app-dev \
  chrislusf/seaweedfs:latest \
  server -dir=/data -s3
```

For a production server, pin a specific SeaweedFS image tag instead of `latest`,
place `/data` on durable storage, and add backups before storing real user data.

## Application Environment

Point the app at the SeaweedFS S3 endpoint:

```env
S3_ENDPOINT=http://seaweedfs:8333
S3_REGION=us-east-1
S3_BUCKET=my-app-dev
S3_ACCESS_KEY=my-app-dev-key
S3_SECRET_KEY=my-app-dev-secret
S3_FORCE_PATH_STYLE=true
```

SeaweedFS ignores region for storage placement, but AWS SDKs still require a
non-empty region. Use `us-east-1` unless you have a reason to standardize on
another value.

## Validate Access

Use the AWS CLI with an explicit endpoint:

```bash
AWS_ACCESS_KEY_ID=my-app-dev-key \
AWS_SECRET_ACCESS_KEY=my-app-dev-secret \
aws --endpoint-url http://localhost:8333 s3 ls

AWS_ACCESS_KEY_ID=my-app-dev-key \
AWS_SECRET_ACCESS_KEY=my-app-dev-secret \
aws --endpoint-url http://localhost:8333 s3 cp ./avatar.jpg s3://my-app-dev/test/avatar.jpg
```

The app should be able to create or access its configured bucket at startup.

## App Isolation

Prefer one bucket per app and environment:

```text
law-of-100-dev
law-of-100-prod
crm-dev
crm-prod
```

Give each app its own access key and secret. Do not share a broad admin key
across apps. Keep object keys opaque and avoid user emails, tenant names, or
other sensitive identifiers in paths.

If you intentionally use a shared bucket, isolate with an app/environment prefix:

```text
law-of-100/dev/public/avatars/...
crm/prod/private/documents/...
```

Bucket-per-app is easier to reason about and audit.

## Network And Security

Bind SeaweedFS to localhost or a private Docker/network interface. Do not expose
the S3 API directly to the public internet for the default app-streaming model.

If you later choose direct browser access or presigned URLs, put SeaweedFS behind
a TLS reverse proxy and configure SeaweedFS with the public external URL used by
clients so S3 signatures are generated and verified against the same host.

## Operations Checklist

- Persist SeaweedFS data outside the container lifecycle.
- Back up bucket data and test restore before production use.
- Pin SeaweedFS versions and upgrade deliberately.
- Monitor disk capacity, process health, and request errors.
- Keep app-specific credentials out of source control.
- Rotate credentials per app if a single application is compromised.
