# Anchor backend

Anchor is a private notification orchestration and accountability service. This
Go API owns automations, schedules, notifications, durable Pushover delivery, response
capabilities, browser authentication, and scoped API keys. The companion UI is
in `Anchor-Frontend`.

## Local development

Requirements: Go 1.26, Docker with Compose, and `openssl`.

```bash
cp .env.example .env
make setup
make run
```

`make setup` creates development encryption keys when absent. The API is at
`http://localhost:8090`; the process-only health endpoint is `/health`.
Alternatively, use `make run-native`. The server applies embedded migrations
during startup. SQLite is the development default.

Configure the frontend origin in `FRONTEND_URL` and
`CORS_ALLOWED_ORIGINS`. Pushover credentials are entered per owner in the UI,
not in server environment variables. Automated tests never contact Pushover.

## Contracts and verification

The Scalar API reference at `/docs/api/` presents the API-key contract and
includes the full owner-scoped Anchor product surface. Non-production
environments also serve the browser/session reference at `/docs/session/`.
The generated OpenAPI documents remain available at each reference page's
`doc.json` URL. Run `make docs` after changing Swag annotations.

The public frontend reads product guides and legal pages from
`/v1/content/docs` and `/v1/content/legal/{page}`. Their Markdown sources live
under `content/` and are copied into the production image.

```bash
make help
make verify
```

`make verify` runs the complete release gate, including tests, race detection,
coverage, vulnerability scanning, linting, generated API contract checks, every
shipped binary build, Compose validation, and the production Docker image build.

Operational architecture, deployment, backup/restore, security boundaries, and
incident procedures are documented in [docs/operations.md](docs/operations.md).

Backend startup applies any pending embedded Goose migrations before serving
traffic.

## Monitoring

Every process logs JSON lines with `service`, `env` and trace ids, and the
server sends OpenTelemetry traces and metrics to the collector named by
`OTEL_EXPORTER_OTLP_ENDPOINT`. Leave it empty, the local default, to keep
export off. Each delivery dispatch is one trace. See
[Logs, traces and metrics](docs/operations.md#logs-traces-and-metrics).

## Scheduled authentication cleanup

Expired authentication grants, email challenges, and sessions are removed by a
bounded maintenance command:

```bash
make db-cleanup BATCH_SIZE=500 MAX_BATCHES=10
```

The production image includes `/app/dbcleanup`. Invoke it hourly through the
deployment platform's scheduler with the same database configuration as the
server:

```bash
/app/dbcleanup -batch-size=500 -max-batches=10
```

The command does not start the API server or require Pushover or object-storage
configuration. It exits non-zero if any resource cleanup fails.
