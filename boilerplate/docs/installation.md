---
title: "Installation"
description: "Install and run the backend API service"
order: 2
---

# Installation

Boilerplate is a Go backend service. A local setup needs Go, a database, and
S3-compatible object storage.

## Local Setup

Clone the repository, copy the example environment file, fill in any required
local provider values, and run the backend from the boilerplate app directory.

For file features, start a local S3-compatible service or point the backend at an
existing development bucket. Create the configured bucket before starting the
backend; the application does not create or manage buckets.

After configuring the storage endpoint and credentials in `.env`, create or
select the application bucket with:

```bash
make create-bucket BUCKET=my-app-dev
```

The command creates the bucket when needed and updates `S3_BUCKET` in `.env`.

## Verification

Before handing code to another developer, run the project checks for tests,
build, generated API docs, and lint. Generated API docs should be committed only
when the public contract intentionally changes.

## Frontend Development

This repo does not include frontend UI. Run the frontend separately and point
browser API, auth handoff, and provider callback traffic to the backend as
appropriate for your local environment.
