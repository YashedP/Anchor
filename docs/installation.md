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
The default workflow uses Docker Compose, with direct Go execution available for
developers who do not want to run the container. `make run` combines the
internal-only base Compose definition with the development overlay and publishes
the API at `http://localhost:8090`.

Development does not need an access-token signing key: without
`ACCESS_TOKEN_SIGNING_KEY` the backend generates an ephemeral ML-DSA-44 key at
startup, so browsers refresh their access tokens after a restart.

For file features, start a local S3-compatible service or point the backend at an
existing development bucket. Create the configured bucket before starting the
backend; the application does not create or manage buckets.

## Verification

Before handing code to another developer, run the project checks for tests,
build, generated API docs, and lint. Generated API docs should be committed only
when the public contract intentionally changes.

## Frontend Development

This repo does not include frontend UI. Run the frontend separately and point
browser API, auth handoff, and provider callback traffic to the backend as
appropriate for your local environment.
