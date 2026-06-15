---
title: "Installation"
description: "Install and run the backend API service"
order: 2
---

# Installation

## Requirements

- Go 1.25+
- Optional: `golangci-lint` for `make lint`

## Setup

```bash
git clone https://github.com/YashedP/go-boilerplate.git
cd go-boilerplate/boilerplate
cp .env.example .env
make run
```

The server listens on `http://localhost:8090` by default.

## Common Commands

```bash
go test ./...
go build ./cmd/server
make docs
make lint
```

`make docs` regenerates Swagger files in `docs/`.

## Frontend Development

This repo does not include frontend UI. Run your frontend separately and proxy `/api/*`, `/auth/*`, and `/webhooks/*` to this backend.
