# boilerplate

Backend-only Go API boilerplate for SaaS applications.

This service owns authentication, account management, billing, content APIs, storage, email, observability, and example product data. Any frontend stack can live outside this repo and call the backend through a same-site proxy.

For a developer-facing summary of the current branch overhaul, see
[`docs/Improvements.md`](docs/Improvements.md).

## Quick Start

```bash
make setup
make run
```

Compose runs the API in the foreground. For a direct Go process instead, use
`make run-native`; it listens on `http://localhost:8090` by default.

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

## Dokploy Deployment

Dokploy runs this backend from the Compose resource at `./boilerplate/compose.yaml`.
The Compose service loads variables configured in Dokploy through `.env`, listens
on internal port `80`, and exposes that port only to container networking.

Production PostgreSQL, S3-compatible storage, domains, certificates, and proxy
routing are managed separately. Set `DB_DRIVER=pgx`, provide the external
`DB_CONNECTION`, and configure the existing production variables from
`.env.example`. Do not set `PORT` in Dokploy; Compose owns the internal port.

Use `GET /health` as the Dokploy container health check. Schedule the following
Compose job hourly to remove expired authentication state:

```bash
./dbcleanup -batch-size=500 -max-batches=10
```

## Scheduled Database Cleanup

Expired authentication resources are removed by a standalone maintenance command rather than during HTTP requests:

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

The command uses the normal database environment configuration, expects migrations to already be applied, and does not start the API server or external providers.
