# Anchor operations

## Architecture and trust boundaries

The public frontend uses cookie sessions and CSRF protection for owner actions.
Machine callers use one-time-visible, hashed API keys. `anchor:read` covers
settings, Automations, Reminders, and Notification reads; `anchor:manage` covers settings,
Pushover credentials and tests, Automation and Reminder management, and Notification actions; and
`notifications:create` creates complete notifications directly. The actions are independent.
Mobile response links carry an expiring, single-notification capability in the
URL fragment; the frontend moves it to an `X-Anchor-Response-Token` header and
removes the fragment without writing browser storage.
Capabilities expire at the Notification deadline when one exists, or seven days after issuance otherwise.

The backend runs four durable database-backed loops: scheduler, dispatcher,
notification sweeper, and Pushover receipt reconciler. Worker leases make claimed
delivery work recoverable after restart. Provider callbacks are only hints:
Anchor validates the delivery callback capability and confirms status through
Pushover's receipt API before changing notification state.

Owner Pushover application tokens and user keys are encrypted with AES-256-GCM.
`ANCHOR_DATA_ENCRYPTION_KEY` is not stored in the database and must be protected
and backed up separately. Logs contain IDs and safe state/error codes, never
notification bodies, trigger payloads, API keys, capabilities, or provider
credentials.

## Production deployment

Use externally managed PostgreSQL and deploy `compose.yaml` through Dokploy.
Do not include `compose.development.yaml` in production. Terminate TLS at the
reverse proxy and make both `APP_URL` and `FRONTEND_URL` public HTTPS origins.
The backend must be reachable for browser traffic and
`/webhooks/pushover/receipts/{delivery_public_id}`.

Required production values are listed in `.env.example`. In particular:

- `DB_DRIVER=pgx` and a TLS-enabled `DB_CONNECTION`;
- exact `APP_URL`, `FRONTEND_URL`, and `CORS_ALLOWED_ORIGINS`;
- independent 32-byte base64 values for OAuth state, API-key hashing, and
  Anchor data encryption;
- `RESEND_API_KEY` and `EMAIL_FROM`.

Keep PostgreSQL private to the application network. Start one backend instance
first so it can apply embedded Goose migrations, verify `/health`, and then
scale normally. A migration failure prevents that instance from serving
traffic. `/health` does not call Pushover; delivery health is shown separately
in Anchor settings.

Migration `006` moves Automation runtime state and policy into shared `notification_rules` and `notification_policies` records and adds Reminder storage.
Stop all old scheduler instances before starting the first binary that applies this migration.
Do not run old and new scheduler binaries concurrently.
The retained Automation state, policy, and cursor columns are transitional compatibility data and are no longer runtime sources of truth.
After the new runtime writes shared records, an old binary cannot safely resume from those stale columns.
Rollback requires a forward fix or restoration of a tested pre-upgrade backup, with any post-backup writes treated as lost.

Post-deploy smoke:

1. verify `/health`, sign-in, CSRF-protected settings reads, and API docs;
2. confirm scheduler/dispatcher logs have no repeated errors or excessive lag;
3. send a Pushover test notification;
4. trigger one Routine automation and complete its expected response;
5. restart the backend and confirm active work resumes without duplication.

## Logs, traces and metrics

`internal/telemetry` is the shared setup from the boilerplate, built on
OpenTelemetry. Monitoring never breaks Anchor: a bad endpoint or a collector
that is down is logged as a warning and the telemetry is dropped, while
requests and deliveries carry on.

### Processes and names

| Process | `service` | Runs |
| --- | --- | --- |
| `/app/server` | `anchor-api` | The API and, in the same process, the scheduler, dispatcher, notification sweeper and receipt reconciler |
| `/app/dbcleanup` | The value of `OTEL_SERVICE_NAME` where it is run | The hourly authentication cleanup; logs only, no traces or metrics |

`dbcleanup` run with `docker exec` inherits the container's `anchor-api`, and
its output goes to whatever ran it, not to the container's log file, so the
collector does not read it. To tell its lines apart there, run it as
`OTEL_SERVICE_NAME=anchor-dbcleanup /app/dbcleanup ...`.

### Log line

Production prints one JSON object per line on stdout with `slog`'s default
keys; development prints the same fields as text. Logs are never sent over the
network: the host's collector reads Docker's log files.

| Field | Source | Present |
| --- | --- | --- |
| `time`, `level`, `msg` | `slog` | Always |
| `service` | `OTEL_SERVICE_NAME`, else `APP_NAME` in lower-kebab-case | Always |
| `env` | `APP_ENV` | Always |
| `trace_id`, `span_id` | The span in the log call's context | Inside a request or a delivery dispatch |
| `request_id`, `user_id`, `session_id` | Request context | When known |

Keep `msg` a fixed phrase and put changing values in fields. Do not pass
`service`, `env`, `trace_id` or `span_id` as log fields; `slog` would print the
key twice. Only a start that fails before the logger is set up, such as a
configuration error, prints plain text.

### Settings

`compose.yaml` turns monitoring on for the deployment. The settings live in the
Compose file, not in Dokploy's environment editor, and `environment` wins over
the same name in `.env`:

| Setting | Value in `compose.yaml` | Purpose |
| --- | --- | --- |
| `OTEL_SERVICE_NAME` | `anchor-api` | Names the process in the `service` log field, traces and metrics |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://otelcol-agent:4318` | The host's collector, OTLP over HTTP. The gRPC port, 4317, does not work |
| `networks` | `dokploy-network`, external | The network the collector and Traefik share with the app |
| `logging` | `json-file` with `labels: "com.docker.compose.project,com.docker.compose.service"`, `max-size: "20m"`, `max-file: "3"` | Docker copies the labels into each log line, so a line printed before the logger starts still has a name; at most 60 MB of logs per container |

An empty endpoint keeps export off: log lines still carry trace ids and nothing
is sent. A value that is not an `http` or `https` URL with a host also keeps
export off and logs one `telemetry export disabled` warning.
`compose.development.yaml` keeps local runs self-contained: it turns
`dokploy-network` into a private network of the same name and takes the
endpoint from `.env`, so export is off unless `.env` sets it.

### What is traced

- Every request except `GET /health` gets a server span named by its route
  pattern, such as `POST /v1/notifications`, and the
  `http.server.request.duration` metric labelled with method, status code and
  route pattern only. Queries inside a request are child spans holding the SQL
  text with placeholders, never argument values.
- Each dispatch of a claimed delivery is one trace named `anchor.delivery`. It
  holds the dispatcher's queries and a `pushover.send` span around the provider
  call, and carries `anchor.notification_id`, `anchor.delivery_id`, `urgency`,
  `outcome`, the attempt number, how long the delivery waited in the queue, and
  the safe error code as `error.type` when the send failed. A retried delivery
  makes one trace per attempt.
- The request that creates a notification gets `anchor.notification_id` on its
  span. Searching traces for that attribute finds the creating request and
  every delivery attempt; searching logs for `notification_id` finds the same
  lines with their `trace_id`.
- The scheduler, sweeper and reconciler loops make no traces of their own, and
  neither does a dispatcher poll that claims nothing, so idle loops do not fill
  the trace store. Their log lines carry `notification_id` and `delivery_id`.
- The Pushover client is not instrumented at the HTTP layer: Pushover gets no
  `traceparent` header, and no provider URL, credential, message text or
  response link is put on a span. A receipt callback's span records the route
  pattern as its path, because the raw path holds the callback id.

### Delivery metrics

| Metric | Type | Labels |
| --- | --- | --- |
| `anchor.delivery.results` | Counter of dispatches | `outcome` (`accepted`, `retry_scheduled`, `suspended`, `failed`), `urgency` (`routine`, `important`, `emergency`), `error.type` (a safe error code, on failures) |
| `anchor.delivery.send.duration` | Histogram, seconds, of one Pushover send call | `outcome` (`accepted`, `error`) |
| `anchor.delivery.time_to_accept` | Histogram, seconds, from a delivery being queued to Pushover accepting it, retries included | `urgency` |

Prometheus shows them as `anchor_delivery_results_total`,
`anchor_delivery_send_duration_seconds` and
`anchor_delivery_time_to_accept_seconds`. A label value must come from a short
fixed list written in the code. Never use an id, an email address, a URL or an
error message as a label; ids belong in logs and traces.

### Finding a slow or failed delivery

1. In Tempo, search `{ resource.service.name = "anchor-api" && name = "anchor.delivery" && span.outcome != "accepted" }` for failures, or add `duration > 2s` for slow ones.
2. Open the trace: the `pushover.send` span shows the provider time and HTTP status, and the query spans show database time.
3. Copy `anchor.notification_id` and search `{ span.anchor.notification_id = "<id>" }` for the creating request and the other attempts, or search Loki for the same id.

## Scheduled authentication cleanup

Run `/app/dbcleanup -batch-size=500 -max-batches=10` hourly using the deployment
platform's scheduler. It removes expired authentication grants, email
challenges, and browser sessions in bounded batches, logs per-resource counts,
and exits non-zero on failure. It uses the normal database configuration but
does not start HTTP workers or contact Pushover.

Alert on repeated failures or `*_limit_reached=true`. A limit reached on one run
is safe—the next run continues—but repeated limits indicate that the schedule or
batch bounds are not keeping pace. Active authentication records and all Anchor
automation, notification, delivery, API-key, and response-token history are outside this
maintenance command.

## PostgreSQL backup and tested restore

Schedule encrypted daily custom-format backups and retain several generations:

```bash
pg_dump --format=custom --no-owner --file=anchor-$(date +%F).dump "$DB_CONNECTION"
pg_restore --list anchor-2026-07-24.dump >/dev/null
```

Test restoration regularly into an isolated empty database:

```bash
createdb anchor_restore_test
pg_restore --exit-on-error --no-owner --dbname=anchor_restore_test anchor-2026-07-24.dump
psql anchor_restore_test -c 'select count(*) from automations'
psql anchor_restore_test -c 'select count(*) from notification_rules'
psql anchor_restore_test -c 'select count(*) from notification_policies'
psql anchor_restore_test -c 'select count(*) from one_off_reminders'
psql anchor_restore_test -c 'select count(*) from birthdays'
psql anchor_restore_test -c 'select count(*) from notifications'
dropdb anchor_restore_test
```

The restore is accepted only when migrations, owner/settings counts, Automations,
rules, policies, Reminders, Notifications, deliveries, attempts, and response-token rows are readable and a
test backend can start against the restored database. Never run the restore
test against production. Separately back up the exact data-encryption key and
its version in a secret manager; a database backup alone cannot decrypt
Pushover credentials.

The Automation date-exception removal does not require a database wipe. Back up
the database and encryption key, deploy the frontend first, then start one
backend instance so permanent migration `002` removes only the obsolete
exception table. Verify owner, Automation, Notification, delivery, and settings
counts before scaling the backend normally. Former schedule-exclusion rows are
intentionally deleted and can be recovered only from the pre-deploy backup.

### Forward-only migration policy

Add a new forward migration for every later structural change. Use
expand/backfill/switch/contract releases: first add a compatible structure,
backfill in bounded batches, switch reads and writes, and remove the old
structure only in a later release. Server startup applies pending migrations
before repositories or workers are initialized.

For SQLite development, stop the process and use SQLite's online backup command:

```bash
sqlite3 data/anchor.db '.backup /tmp/anchor-backup.db'
sqlite3 /tmp/anchor-backup.db 'pragma integrity_check'
```

## Runbook

### Pushover credential rotation

Pause non-Emergency delivery globally, replace both owner credentials in
Settings, run Test Notification, then resume. Existing encrypted values are
replaced atomically; never paste credentials into logs or support tickets.

### Missing or cleared Pushover credentials

Owners may finish onboarding and create paused Automation drafts without a Pushover integration.
Delivery-producing actions return `delivery_integration_required` until both credentials are saved.
A provider test is recommended but is not an activation prerequisite.

Before clearing credentials, pause every Automation and Reminder that still has a future scheduled run.
Automations whose schedules have ended do not block credential clearing.
Credential clearing cancels active provider receipts, nonterminal Notifications, and queued deliveries while preserving Automation definitions and historical records.

Temporary Pushover network and server failures and `429` limits remain queued
durably for up to 24 hours from the delivery cycle's creation.
Retries use increasing delays and stop sooner when the Notification has a
deadline.
A `429` that reports no messages remaining means the account's monthly quota is
exhausted (`provider_quota_exhausted`). Anchor then checks again about hourly,
or at the reported reset if that is sooner; raise the quota in Pushover to
deliver earlier. Any other `429` is a short-term limit (`provider_rate_limited`).
Reaching the deadline marks the Notification Missed, while exhausting the
provider-recovery window marks it Delivery Failed.
Reaching the configured maximum prompt count only ends unattended automatic reminders.
Response-required Notifications stay Active and actionable until the owner responds or a fixed deadline ends them.
Anchor intentionally uses at-least-once delivery, so an ambiguous provider
timeout can produce a duplicate rather than silently losing a Notification.
Workers take Emergency work first, then Important, then Routine, oldest first within each.
After ten urgent deliveries in a row the oldest waiting delivery goes next, so Routine ones are delayed but not starved.
A failed Pushover test suspends deliveries only when Pushover refuses the credentials.
Workers treat missing credentials as an owner-specific configuration condition: they do not consume prompt counters or create deliveries, and they continue processing other owners.

### Reminder lag and recovery

Monitor due shared rules by feature kind and the oldest `next_due_at` lag.
One-time Reminders deliberately recover after the Automation catch-up grace, subject to an explicit deadline and provider recovery exhaustion.
Birthday recovery is bounded by the exclusive start of the local day after the birthday and sends at most one elapsed configured step before resuming future steps.
The Reminder management limiter is in-process and allows 120 writes per owner per 15 minutes.
Its counters reset on process restart and are not coordinated across multiple instances.
Creating notifications, testing Pushover, and triggering an Automation have no limiter of their own; API keys remain subject to the general `API_KEY_PER_KEY_RATE_LIMIT_REQUESTS` and `API_KEY_PER_USER_RATE_LIMIT_REQUESTS` limits.

### Data-encryption-key rotation

Create a database backup and retain the old key. Deploy code/config supporting
the next key version, decrypt each credential with its stored version and
re-encrypt with the new key, verify connection tests, then retire the old key
only after every row reports the new version. A config-only key swap will make
existing credentials unreadable.

### Stuck delivery and lease recovery

Inspect structured logs by `notification_id` or `delivery_id`, not message text.
Each dispatch is also one `anchor.delivery` trace carrying both ids; see
[Finding a slow or failed delivery](#finding-a-slow-or-failed-delivery).
Expired leases are reclaimed automatically. Confirm connection health and
Pushover availability before restarting a worker. Do not edit attempt history;
at-least-once submission means an ambiguous timeout can create a duplicate.

### Global pause

Use the Settings or Dashboard control. Routine and Important notifications are
suppressed while paused; explicitly configured Emergency Automations and birthday occurrences bypass it.
Resuming affects future work and does not resurrect suppressed notifications.
Automation pause stops new notifications but active notifications continue.

### Receipt reconciliation

Check verified-callback, active-receipt, and cancellation logs. The periodic
reconciler remains authoritative when callbacks are absent or spoofed. Terminal,
suspended, superseded, deleted, skipped, completed, and missed work must have
provider retries canceled before records disappear.

Emergency always uses Pushover-managed repetition, including when the response
requirement is Inform. An Emergency Inform notification becomes Sent after
provider acceptance while its receipt remains active; acknowledging it in
Pushover stops repetition without changing the notification from Sent. Receipts
are polled only until acknowledgment or expiration.

### Failed migration

Stop rollout, preserve the failed database, and inspect the exact Goose version.
Do not blindly run down migrations. Restore the pre-deploy backup, deploy the
prior image, diagnose in an isolated copy, and only then retry.

### Incident-safe diagnostics

Use bounded counts grouped by worker/state and narrow by Automation, Reminder, Notification, or
delivery ID. Never dump request headers, arbitrary trigger bodies, response
tokens, callback credentials, provider responses, or encrypted credential
columns. Monitor due-automation count, scheduler lag, active notifications, accepted and
failed deliveries, retries, callback verification failures, and recovered
leases and due Reminder lag by feature kind.
