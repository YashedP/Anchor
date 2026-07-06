---
title: "Installation"
description: "Install and run the backend API service"
order: 2
---

# Installation

## Requirements

- Go 1.25+
- S3-compatible object storage, such as SeaweedFS
- Optional: `golangci-lint` for `make lint`

## Setup

```bash
git clone https://github.com/YashedP/go-boilerplate.git
cd go-boilerplate/boilerplate
cp .env.example .env
make run
```

The server listens on `http://localhost:8090` by default.
Start SeaweedFS or another S3-compatible backend before running the app; see the
SeaweedFS guide for a local single-server setup.

## Common Commands

```bash
go test ./...
go build ./cmd/server
make docs
make lint
make verify
```

`make docs` regenerates Swagger files in `docs/`, normalizes known Swag OpenAPI
3 gaps, derives the public API-key specification from the full session
specification, and audits route and Bruno coverage.

`make verify` is the local release gate. It runs whitespace checks, normal and
race-enabled tests, a coverage profile, build, stable Swagger generation, and a
clean-cache lint pass. It writes `coverage.out`; use `make coverage` to print a
human-readable coverage summary. Review and commit generated Swagger diffs when
API contracts intentionally change.

`make docker-build` verifies the production container image when Docker is
available locally. It is separate from `make verify` because Docker is optional
for local development.

## Frontend Development

This repo does not include frontend UI. Run your frontend separately and proxy `/api/*`, `/auth/*`, and `/webhooks/*` to this backend.
