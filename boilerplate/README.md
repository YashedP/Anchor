# boilerplate

Backend-only Go API boilerplate for SaaS applications.

This service owns authentication, account management, billing, content APIs, storage, email, observability, and example product data. Any frontend stack can live outside this repo and call the backend through a same-site proxy.

## Quick Start

```bash
make setup
make run
```

The API server listens on `http://localhost:8090` by default.

## API Docs

Swagger UI is available at `/docs/` when the server is running.

Useful commands:

```bash
make help
make test
make build
make docs
make lint
```
