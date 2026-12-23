---
title: "Deployment"
description: "Deploy the backend API service"
order: 31
---

# Deployment

Deploy Boilerplate as the backend half of a product. The frontend owns user
screens, while the backend owns APIs, browser auth handoffs, webhooks, storage,
email, billing, and content data.

## Routing Model

Use a clear split between frontend pages and backend-owned traffic. Browser
users should land on the frontend. OAuth callbacks, API requests, and provider
webhooks should reach the backend; credential emails use codes submitted by the
frontend rather than backend verification links.

## Production Readiness

Before production, configure real database, storage, email, OAuth, cookie,
CORS, access-token signing key, and secret values. Every instance must use the
same `ACCESS_TOKEN_SIGNING_KEY`; see [Configuration](../configuration.md) for
generation and rotation. Set `BILLING_ENABLED` explicitly; Stripe configuration
is required only when enabled.

Instances sharing a database must keep their clocks synchronised (NTP) to well
within the 30-second refresh grace window, because refresh-token classification
compares timestamps written by different instances. They must also use the same
billing setting. Clear
provider-linked subscriptions and pending or completed checkout reservations
before disabling billing.

The base server does not embed Go's IANA timezone database because its current
features do not resolve named zones on the server. A derived product that calls
`time.LoadLocation` with IANA names such as `America/New_York` must blank-import
`time/tzdata` from its server main package so those zones remain available in
minimal container images.

## Dokploy Compose

Dokploy deploys the repository through its Compose definition and supplies
production configuration through its environment editor. The backend exposes
only its internal port; routing and certificates remain deployment concerns.
Configure Dokploy to use `compose.yaml` alone. The
`compose.development.yaml` overlay is reserved for local Make targets because it
publishes the API on the host development port.

Use externally managed PostgreSQL and S3-compatible storage. Configure an
hourly cleanup job, database and bucket backups, and the deployment-specific
trusted proxy network.

The cleanup command processes both expired database state and durable
object-deletion jobs left by account removal. It requires the same object
storage configuration as the API; failed deletions remain queued with capped
backoff and make the cleanup run report failure for operational alerting.

The process-only health check bypasses application middleware and external
dependencies. After deployment, verify authentication callbacks, webhooks,
storage operations, cleanup logs, and client IP resolution.

## Monitoring

The container prints JSON lines and the host's collector reads Docker's log
files; traces and metrics are sent to that collector over OTLP/HTTP. A collector
that is down never blocks a deploy or a request; the telemetry is dropped.

`compose.yaml` turns monitoring on for the boilerplate's own deployment. These
settings live in the Compose file, not in Dokploy's environment editor, and
`environment` wins over the same name in `.env`:

| Setting | Value in `compose.yaml` | Purpose |
| --- | --- | --- |
| `OTEL_SERVICE_NAME` | `boilerplate-api` | Names the process in the `service` log field, traces, and metrics |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://otelcol-agent:4318` | The host's collector, OTLP/HTTP (not the gRPC port, 4317) |
| `networks` | `default` and `dokploy-network` (external) | `dokploy-network` is the network the collector and Traefik share with the app |
| `logging` | `json-file`; `labels: "com.docker.compose.project,com.docker.compose.service"`, `max-size: "20m"`, `max-file: "3"` | Docker copies the labels into each log line and keeps at most 60 MB per container |

A spin-off sets all four on every service in the Compose file Dokploy deploys:

- Give each long-running process its own `OTEL_SERVICE_NAME`, as `<product>-<role>`: `<product>-api`, `<product>-worker`. Two processes must not share a name, or their logs, traces, and metrics merge.
- Use the same endpoint on every service that runs this code.
- Keep every such service on `dokploy-network`, the only network where the name `otelcol-agent` resolves. Name it on every service, a worker included, and do not rely on Dokploy to attach it. List `default` beside it: a service that names any network leaves the default one, and with it the private services of the same file, such as a database. Traefik must route over `dokploy-network`, through its Docker provider's `network` setting or a `traefik.docker.network` label.
- Add the same `logging` block to every service, databases and other third-party images included. Their lines carry no `service` field, so the labels are the only way the collector can name them; the same holds for anything an app prints before its logger starts.

A command run inside a running container, such as the scheduled cleanup run
with `docker exec`, inherits that container's `OTEL_SERVICE_NAME`. Its output
goes to whatever ran the command, not to the container's log file, so the
collector does not read it. The cleanup command sends its own metrics, and a
trace when it deleted something or failed, also when it failed before it could
start; `job_last_run_seconds` and `job_last_success_seconds` say when it last
ran and last succeeded, also when it found nothing. Its last line has the
`outcome`. To have its lines in Loki too, send them to the container's own log:
`sh -c './dbcleanup > /proc/1/fd/1 2>&1'`. Prefix the
command with its own name, such as
`OTEL_SERVICE_NAME=<product>-cleanup`; under the container's name its metrics
would mix with the API's.

`compose.development.yaml` keeps local runs self-contained: it turns
`dokploy-network` into a private network of the project and takes the endpoint
from `.env`, so export is off unless `.env` sets it.

Undo by deleting the two `OTEL_` lines from `compose.yaml` and deploying: export
stops and only the log fields remain. See
[Configuration](../configuration.md#monitoring) for the variables.

The image names its build with the commit, read from `.git` in the build
context, or with the `APP_VERSION` build argument when one is given. It is on
the `server starting` line and in `service.version`. `.dockerignore` lets only
the files that name the commit into the build, never `.git/config`.

## Operational Expectations

Keep object storage private unless the product intentionally supports direct
browser file access. Run database migrations, health checks, logs, backups, and
provider webhook monitoring as normal production operations.

The public Scalar API reference loads a pinned browser bundle from jsDelivr, while its OpenAPI document and all request-testing traffic remain on the deployed API origin.
Verify `/docs/api/` after deployment and confirm `/docs/session/` returns `404` in production.
Verify `/.well-known/jwks.json` publishes the expected `kid`. Deploying the
JWT-session release ends existing browser sessions, so users sign in once.
