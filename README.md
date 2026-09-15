# boilerplate

Backend-only Go API boilerplate for SaaS applications.

This service owns authentication, account management, billing, content APIs, storage, email, observability, and example product data. Any frontend stack can live outside this repo and call the backend through a same-site proxy.

See [`docs/capabilities.md`](docs/capabilities.md) for the reusable backend inventory.

## Quick Start

```bash
make setup
make run
```

Compose runs the API in the foreground and publishes it at
`http://localhost:8090`. For a direct Go process instead, use
`make run-native`; it uses the same address by default.

## API Docs

The public API-key Scalar reference is available at `/docs/api/` when the server is running.
Non-production environments also expose browser/session development docs at `/docs/session/`.
Both pages read the generated OpenAPI 3.1 documents served beside them.

Regenerate or check the committed contracts with:

```bash
make docs
make docs-check
```

See [`docs/guides/api-reference.md`](docs/guides/api-reference.md) for request authentication, generation, and Scalar upgrade details.

Useful commands:

```bash
make help
make verify
```

`make verify` runs the complete release gate, including tests, race detection,
coverage, vulnerability scanning, linting, generated API contract checks, every
shipped binary build, Compose validation, and the production Docker image build.

## Dokploy Deployment

Dokploy deploys the backend through the base `compose.yaml` definition only.
The local `compose.development.yaml` overlay publishes port 8090 and must not be
included in production. The container loads Dokploy-managed configuration,
exposes only its internal port, and includes a process health check and database
cleanup command. PostgreSQL, object storage, routing, certificates, and backups
remain external deployment concerns.

## Scheduled Cleanup

Expired authentication resources and queued object-storage deletions are
processed by a standalone maintenance command rather than during HTTP requests:

```bash
make db-cleanup
```

Each run deletes at most 10 batches of 500 rows per resource by default. Override those bounds when needed:

```bash
make db-cleanup BATCH_SIZE=250 MAX_BATCHES=4
```

Production deployments can build the command once and invoke it hourly from cron or a systemd timer:

```bash
go build -o dbcleanup ./cmd/dbcleanup
0 * * * * cd /path/to/app && ./dbcleanup -batch-size=500 -max-batches=10
```

The command uses the normal database and object-storage configuration, expects
migrations to already be applied, and does not start the API server. Object
deletions that still fail remain durable and are retried with capped backoff.
