# boilerplate

Backend-only Go API boilerplate for SaaS applications.

This service owns authentication, account management, billing, content APIs, storage, email, observability, and example product data. Any frontend stack can live outside this repo and call the backend through a same-site proxy.

For a developer-facing summary of the current branch overhaul, see `docs/branch-improvements.md`.

## Quick Start

```bash
make setup
make run
```

The API server listens on `http://localhost:8090` by default.

## API Docs

Public API-key Swagger UI is available at `/docs/api/` when the server is running.
Non-production environments also expose browser/session development docs at `/docs/session/`.

Useful commands:

```bash
make help
make test
make build
make docs
make lint
```
