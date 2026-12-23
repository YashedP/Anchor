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
| `/app/dbcleanup` | The value of `OTEL_SERVICE_NAME` where it is run | The hourly authentication cleanup, one trace named `database cleanup` per run that deleted something, or failed |

`dbcleanup` run with `docker exec` inherits the container's `anchor-api`, and
its output goes to whatever ran it, not to the container's log file, so the
collector does not read it. To tell its lines apart there, run it as
`OTEL_SERVICE_NAME=anchor-dbcleanup /app/dbcleanup ...`. The cleanup sends its
trace and metrics too, and two processes should not share one name in them.

### Log line

Production prints one JSON object per line on stdout with `slog`'s default
keys; development prints the same fields as text. Logs are never sent over the
network: the host's collector reads Docker's log files.

| Field | Source | Present |
| --- | --- | --- |
| `time`, `level`, `msg` | `slog` | Always |
| `service` | `OTEL_SERVICE_NAME`, else `APP_NAME` in lower-kebab-case | Always |
| `env` | `APP_ENV` | Always |
| `trace_id`, `span_id` | The span in the log call's context | Inside a request or a background job |
| `request_id`, `user_id`, `session_id`, `api_key_id` | Request context | When known |

Lines about delivery work also have these. A Reminder's name is often a
person's name, so no line holds a rule's name, or a notification's title or
message.

| Field | Value |
| --- | --- |
| `notification_id`, `delivery_id`, `user_id` | Whose work it was. The same ids are on the traces |
| `origin`, `rule_id` | Where the notification came from (`automation`, `reminder`, `api`), and the id of its Automation or Reminder. `automation_id` or `reminder_id` repeats it where one is known |
| `worker` | The loop: `scheduler`, `dispatcher`, `notification_sweeper`, `receipt_reconciler` |
| `error_kind` | The word `error.type` has on the trace, such as `timeout`, `notification_conflict`, `sqlite_busy` |
| `safe_error` | What Pushover's answer meant: `invalid_credentials`, `invalid_content`, `provider_temporary`, `provider_missing_receipt`, `provider_rate_limited`, `provider_quota_exhausted` |
| `repeats` | How many times the same trouble came up since its last line |

Keep `msg` a fixed phrase and put changing values in fields. Do not pass
`service`, `env`, `trace_id` or `span_id` as log fields; `slog` would print the
key twice. Only a start that fails before the logger is set up, such as a
configuration error, prints plain text.

### The Request Line

Each request ends with one `http request` line at `INFO`:

| Field | Value | Present |
| --- | --- | --- |
| `method`, `status`, `duration_ms` | The request and its answer | Always |
| `route` | The matched pattern without its method, such as `/v1/notifications/{notification_id}` | Always; `unmatched` when there is none |
| `path_prefix` | The start of the path | Only when no route of the app's own matched |
| `remote_addr` | The client's address as `internal/clientip` checked it | Always |
| `problem_code` | The `code` of the Problem the request was answered with, such as `delivery_integration_required` | Refused and failed requests |
| `limiter` | The rate limiter that refused it, such as `password` or `api_key_per_user` | `429` answers |
| `user_id`, `session_id`, `api_key_id` | Who made the request | When known |

- **The raw path is never logged**, and neither is the query string: a path can hold a credential, such as the last part of a provider's callback. Do not log `r.URL.Path` anywhere. A line about a request names its route with `telemetry.RequestRoute(r)`, as the rate-limit and CSRF lines do.
- A request a middleware refused before the router still names the route it was for, because `telemetry.HTTPMiddleware` is given the router and its patterns with `telemetry.WithRoutes(router.appMux, router.Patterns()...)`.
- A path nobody serves is text its sender chose. `route` is then the catch-all's pattern, `/{path...}`, or `unmatched`, and `path_prefix` holds only the first of several segments, and only if it is at most 16 lower-case letters, digits, dots, dashes, and underscores: `/v1/`, `/wp-admin/`. That is enough to tell a frontend's mistake from a scan, and too little for most tokens. An encoded slash does not end a segment. There is no `path_prefix` when a registered route has a [secret parameter](#secret-path-parameters) in its first segment, because a short token would pass.
- `api.WriteError` records the problem's code, once, for every refusal. Next to an answer that does not go through it, call `telemetry.RecordProblem(ctx, "code")`.
- A request whose origin CORS refuses has a span with its `problem.code`, but no line.

A handler that panics gets one `request panicked` line at `ERROR` in place of
its request line. It has the same fields without `status`, and also
`error_kind` `panic`, the panic's value [cleaned](#errors-in-lines), and
`stack`: at most 20 functions with file and line, never their arguments. The
client sees the connection cut, as `net/http` does by itself.

### Levels

One rule for every process:

| Level | Meaning | Examples |
| --- | --- | --- |
| `ERROR` | The app is broken or lost work, and someone should look | A request failed for a reason the app did not expect, a job failed |
| `WARN` | The outside world misbehaved, or work was degraded, and the app handled it | A provider refused a sign-in code, a notification e-mail was not sent, a wrong password |
| `INFO` | A unit of work finished, or a state changed | A cleanup finished, a user signed in, the server started |
| `DEBUG` | Detail for a person debugging; not printed in production | An answer could not be written to a closed connection |

- Work a shutdown cut off is `INFO`, and so is a request its client cancelled. Work that ran into its own time limit failed.
- One failure is one line, written by whoever knows its subject and what happens next. The layers below return the error. A handler that returns an unexpected error does not log it: `api.WriteError` does.
- A line inside a loop is one summary with a count, or is limited in time.

### Errors In Lines

`internal/logger/logtext` cleans an error's text. Use it when the error came
from an outbound call or can quote a URL, because `net/http` puts the whole URL,
query string included, in its errors. Other errors are logged as they are.

- `logtext.Error(err)` is the text, for a line below `ERROR`. `logtext.Clean(err)` is for a line at `ERROR`: it stays an error value, which Sentry needs to record an exception. `logtext.Text(text)` cleans stored text.
- `error_kind`, where a line has it, is `telemetry.ErrorKind(err)`, the word `error.type` has on the trace. Search and group by it.
- At most the first 16 KiB are read, and the result is one line of at most 1,000 characters. It cuts exactly this:
  - The user info of a URL of any scheme (`postgres://user:pw@host/db` becomes `postgres://host/db`).
  - The query string and fragment of a URL or path, and the query string of a quoted relative URL (`"callback?code=abc"`).
  - The value after these names, in any case, written `name: value`, `name=value`, `name="value"` or as JSON, also inside a quoted string: `token`, `api_key`, `apikey`, `secret`, `password`, `passwd`, `authorization`, `cookie` and `signature`, also at the end of a longer name (`access_token`, `X-Api-Key`); and `key`, `session`, `sig` and `code` only as a whole word. The value becomes `[redacted]`. After `=`, the same goes for `auth`, `csrf` and `session_id`.
  - Not a `code` of one to four digits or in the shape of a SQLSTATE (`code: 503`, `code=22P02`).
  - What follows `bearer` or `basic`.
  - E-mail addresses, percent-encoded ones included, which become `[email]`.

A secret under another name, or with no name, is not recognised: do not put one
in an error.

### Other Packages' Output

A library that prints by itself is given a logger, so nothing reaches the log
as plain text:

| Library | Lines |
| --- | --- |
| goose | One `migration run` line for each migration that ran; the version is on `migrations completed successfully` |
| `net/http` | `http server complaint` at `WARN`, through `logger.StdLogger` |

With Sentry on, its events carry `service`, `env`, and the trace's ids. Each
binary calls `logger.Flush()` last, or the error that stopped it can be lost.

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
`stop_grace_period: 30s` gives a stopping container time for open requests (10 s)
and the last traces, metrics (5 s) and errors (2 s). The loops stop at once.
`compose.development.yaml` keeps local runs self-contained: it turns
`dokploy-network` into a private network of the same name and takes the
endpoint from `.env`, so export is off unless `.env` sets it.

### What is traced

Every request except `GET /health` gets a server span named by its route
pattern. Background work has these traces, each made by
[`telemetry.RunJob`](#background-jobs):

| Trace | One for each | Left out when |
| --- | --- | --- |
| `anchor.scheduler` | Tick of the scheduler, 30 s | Nothing was due |
| `anchor.scheduler.rule` | Due Automation or Reminder | It is held as at the last tick |
| `anchor.sweeper` | Tick of the sweeper, 10 s | Nothing was due |
| `anchor.sweeper.notification` | Notification whose prompt is due | It is held as at the last tick |
| `anchor.delivery` | Claimed delivery, its claim included | No delivery was due, or it is held as a minute ago |
| `anchor.reconciler` | Pass over the receipts: 30 s, and each callback | A timer's pass changed nothing |
| `anchor.reconciler.receipt` | Receipt that was canceled, expired, acknowledged, or failed | Pushover said nothing new |
| `database cleanup` | Run of `/app/dbcleanup` | Nothing had expired |

A run that is left out still counts in `job.runs` with outcome `idle`, which is
the proof that a quiet loop is alive.

**A held item** is due but cannot be worked on: the connection is unhealthy, the
credentials are missing or unreadable, Pushover fails for a moment. It is tried
again exactly as often as before, but it leaves a trace and a line only the
first time and then once an hour. `repeats` counts the tries in between. An item
that fails every time has an error trace at each tick, and a line the first
time and once an hour for each `error_kind`, so a new reason is said at once. A
restart starts the hour again.

#### Attributes

| Attribute | On | Value |
| --- | --- | --- |
| `anchor.notification_id` | Every trace about a notification, and requests that create, replay, read or answer one | The one id to search for |
| `anchor.delivery_id`, `anchor.delivery.cycle` | Deliveries, receipts, callbacks, queued prompts | |
| `user.id` | Jobs: whose work it is. Requests: who called | |
| `anchor.rule_id`, `anchor.rule_kind` | Jobs | The Automation or Reminder; kind is `automation`, `one_time`, `birthday`, or `expiration` |
| `anchor.origin`, `anchor.notification.state`, `urgency` | Notifications | |
| `outcome` | Jobs | See below. `job.outcome` only says whether the run ended with an error |
| `anchor.reason` | Jobs | Why the outcome is what it is |
| `anchor.due_at`, `anchor.lag_seconds` | Scheduler and sweeper | When the work was due and how late it began |
| `anchor.next_due_at`, `anchor.next_prompt_at` | Rules; prompts | What comes next, or `none` |
| `anchor.prompt.number`, `anchor.prompt.kind` | Sweeper | Kind is `escalation`, `calendar_step`, `snooze_replay`, or `completion_grace_replay` |
| `anchor.delivery.queued_seconds`, `anchor.delivery.attempt_lag_seconds` | Deliveries | Since the delivery was made; since this attempt was due |
| `anchor.delivery.attempt`, `.claim_order`, `.lease_recovered`, `.provider` | Deliveries | `lease_recovered` means the earlier send may have arrived too |
| `anchor.delivery.next_attempt_at`, `.retry_rule`, `.retry_clipped` | Deliveries that will be retried | Rule is `backoff`, `retry_after`, or `quota`; clipped means cut to the end of the recovery window |
| `anchor.trigger`, `anchor.request_trace_id` | Reconciler | `timer` or `callback`, and the callback's own trace |
| `anchor.receipt.step` | Receipts | `cancel`, `expire`, or `check` |
| `anchor.notification.replay` | Requests | The idempotency key was seen before: nothing new is sent |
| `anchor.action` | Requests | `acknowledge`, `complete`, `snooze`, `skip`, or `cancel` |
| `api_key.refused_reason`, `api_key.key_id` | Refused requests | `malformed_header`, `malformed`, `invalid` (unknown, or a wrong secret), `revoked`, `expired`, `suspended`, `not_yet_valid`, `ip_not_allowed`. The id is the key's public part |
| `anchor.response_link.refused_reason` | Refused response links | `missing`, `unknown_notification`, `unknown_token`, `link_expired`, `link_revoked`, `notification_ended`, `database_error` |
| `anchor.callback.refused_reason` | Refused callbacks | `unknown`, `no_credential`, `credential_mismatch`, `database_error` |
| `anchor.result_count` | `GET /v1/notifications` | |
| `anchor.due_automations`, `.due_reminders`, `.due_notifications`, `.oldest_batch`, `.failed`, `.receipts_canceled`, `.receipts_expired`, `.receipts_active`, `.receipts_recorded`, `.steps_expired` | Ticks and calendar prompts | Counts |

The caller of a refused request is told no more than before: the reasons are on
the span and in the log only.

#### Outcomes and reasons

| Trace | `outcome` | `anchor.reason` |
| --- | --- | --- |
| Rule | `created`, `replayed` (the occurrence existed), `suppressed`, `missed_late`, `occurrence_passed`, `conflict` (another write was first), `held`, `nothing_to_send` | `global_pause`, `past_catch_up_grace`, `cutoff_passed`, `no_integration` |
| Notification | `queued`, `deferred`, `missed`, `prompts_ended`, `step_expired`, `not_due`, `conflict`, `held` | `quiet_hours`, `delivery_window`, `quiet_hours_and_delivery_window`, `deadline_passed`, `no_allowed_time`, `maximum_prompts_used`, `cutoff_passed`, `no_integration` |
| Delivery | `accepted`, `retry_scheduled`, `suspended`, `failed`, `not_sent` | `notification_ended`, `deadline_passed`, `recovery_window_over`, `connection_unhealthy`, `no_integration`, `credentials_unreadable`, `refused_by_pushover` |
| Receipt | `canceled`, `receipt_expired`, `receipt_not_found`, `acknowledged`, `held` | `provider_temporary`, `no_integration`, `credentials_unreadable` |

#### Spans inside

| Span | Where | Says |
| --- | --- | --- |
| `prepare`, `store result` | `anchor.delivery` | The two steps around the send |
| `pushover.send`, `pushover.receipt`, `pushover.cancel` | Wherever Pushover is called, the connection test included | Host, method, `http.response.status_code`, `error.type`, and `pushover.accepted`, `.request_id`, `.acknowledged`, `.expired`, `.confirmed`, or `.unreadable_answer` |
| `wait provider_slot` | Before one of those | The wait for one of the two calls Anchor makes at once, from 50 ms up |
| `reconcile receipts` | A receipt callback's request | How long it waited for its pass, whose work has traces of its own because it covers every owner |
| `SELECT notifications` and the like | Everywhere | One statement, see [Database span names](#database-span-names) |

- **Pushover gets no `traceparent` and sees no difference.** Its spans are made by hand in `internal/pushover`, with [`telemetry.StartClientCall`](#calls-with-a-secret-address): the application token is in the query string of a receipt check, and the receipt id is in two paths. Never wrap that client's transport.
- No title, message, rule name, provider credential, response link, or callback id is on a span.
- A tick records at most 40 statements, an item 100 statements and 20 calls (5 held back for failed or slow ones).

### What is logged

Beside the request line, delivery work writes these. **One failure has one
line,** written where its ids are known.

| Line | Level | Meaning |
| --- | --- | --- |
| `Anchor notification created` | `INFO` | `state` is `queued`, or `suppressed` with `reason` `global_pause`: nothing will be sent |
| `Anchor notification answered` | `INFO` | `action` and the resulting `state`. `already_ended`: it changed nothing |
| `Anchor scheduler due-automation summary` | `INFO` | Once a tick with due Automations |
| `Anchor delivery queued` | `INFO` | A prompt became a delivery, with `next_prompt_at` |
| `Anchor delivery accepted` | `INFO` | Pushover took it, after `queued_seconds` |
| `Anchor delivery retry scheduled` | `WARN` | Pushover failed; `next_attempt_at`, `retry_rule`, `error_kind` |
| `Anchor delivery suspended for invalid credentials` | `WARN` | Every delivery of this owner now waits |
| `Anchor delivery failed`, `Anchor delivery recovery window exhausted` | `ERROR` | The message is lost for good |
| `Anchor delivery sent but not recorded` | `ERROR` | Pushover has the message and saving that failed. It may be sent again; with `receipt_lost` the phone rings until the receipt expires |
| `Anchor delivery lease recovered` | `WARN` | An earlier try was cut off, so the message may arrive twice |
| `Anchor queued delivery held because the Pushover connection is unhealthy` | `WARN` | Once an hour for each delivery |
| `Anchor queued delivery held because its Pushover credentials cannot be read` | `ERROR` | Once an hour for each; often a wrong `ANCHOR_DATA_ENCRYPTION_KEY` |
| `Anchor ... deferred because no integration is configured` (three lines) | `WARN` | Once an hour for each |
| `Anchor held delivery resumed` | `INFO` | After `held_seconds` |
| `Anchor automatic reminders ended` | `INFO` | All prompts were used |
| `Anchor emergency receipt acknowledged`, `... expired`, `... canceled`, `... retained` | `INFO` | `decided_by` on `expired` says whether Pushover or Anchor's clock did |
| `Anchor emergency receipt no longer available` | `WARN` | Pushover answered 404 |
| `Anchor emergency receipt left for the next pass` | `WARN`, or `ERROR` for unreadable credentials | `step` is `cancel` (the phone may go on ringing) or `check` (an answer is not seen yet). Once an hour |
| `Anchor emergency receipt cancellation accepted` | `INFO` | The reconciler does not report the same receipt again |
| `Pushover receipt cancellation failed`, `... skipped` | `WARN`, or `ERROR` for unreadable credentials | The reconciler tries again |
| `Pushover connection test passed`, `... failed` | `INFO`, `WARN` | |
| `Pushover connection health not saved`, `Anchor response links not revoked` | `WARN` | The work went on |
| `Anchor callback verified` | `INFO` | |
| `Anchor callback verification failed` | `WARN` | |
| `Anchor callback not checked`, `Anchor response link not checked` | `ERROR` | The database failed; the caller was told the link is invalid. The error's text is left out, because it can quote the credential |
| `api key refused` | `WARN` | `reason` and `key_id`. None when a limiter refused the request |
| `Anchor worker item failed` | `ERROR`, or `WARN` when Pushover refused | One rule, notification, delivery, or receipt, with its ids. The first time, then once an hour for each `error_kind` |
| `Anchor worker item interrupted` | `INFO` | A stop cut the work off |
| `Anchor sweeper failed for many notifications` | `ERROR` | More than 10 new failures in one tick, or known ones with a new `error_kind`; the rest get their line at the next ones |
| `Anchor worker iteration failed` | `ERROR` | A loop could not read its work. At most once a minute |
| `Anchor automation bulk action completed` | `INFO` | Counts |
| `Anchor automation bulk action failed for one` | `ERROR`, or `WARN` when Pushover did not confirm a cancel | At most 10 for each request |

**Count failed receipt callbacks from the request line** (`status` 500,
`problem_code` `internal_error`), not from `ERROR` lines. A callback runs the
same pass as the timer, so when its failure was logged within the spacing above
it answers 500 without a line of its own. Its `anchor.reconciler` trace has the
error every time, with `anchor.request_trace_id`.

### Delivery metrics

| Metric | Type | Labels |
| --- | --- | --- |
| `anchor.delivery.results` | Counter of dispatches | `outcome` (`accepted`, `retry_scheduled`, `suspended`, `failed`), `urgency` (`routine`, `important`, `emergency`), `error.type` (a safe error code, on failures) |
| `anchor.delivery.send.duration` | Histogram, seconds, of one Pushover send call, the wait for a slot included | `outcome` (`accepted`, `error`) |
| `anchor.delivery.time_to_accept` | Histogram, seconds, from a delivery being queued to Pushover accepting it, retries included | `urgency` |

Prometheus shows them as `anchor_delivery_results_total`,
`anchor_delivery_send_duration_seconds` and
`anchor_delivery_time_to_accept_seconds`. `job.runs` and `job.duration`, labelled
`job.name` with the trace names above, say whether each loop runs, and
`wait_seconds_total{reason="provider_slot"}` how long calls to Pushover waited
for each other. A label value must come from a short
fixed list written in the code. Never use an id, an email address, a URL or an
error message as a label; ids belong in logs and traces.

### Finding a slow or failed delivery

1. In Tempo, search `{ resource.service.name = "anchor-api" && name = "anchor.delivery" && span.outcome != "accepted" }` for failures, or add `duration > 2s` for slow ones.
2. Open the trace: `outcome` and `anchor.reason` say what happened, `pushover.send` the provider's time and HTTP status, and the statements the database's.
3. Copy `anchor.notification_id` and search `{ span.anchor.notification_id = "<id>" }`: the creating request or `anchor.scheduler.rule`, each prompt (`anchor.sweeper.notification`), each attempt, each receipt, and the answer. The same id in Loki gives the lines.
4. If it was late, compare `anchor.lag_seconds` on the rule and the prompts, a `deferred` prompt's `anchor.reason`, and `anchor.delivery.queued_seconds`.

### Secret Path Parameters

When a path parameter's value is a credential, name the parameter in
`telemetry.WithSecretPathParameters("delivery_public_id")`, an option of
`telemetry.HTTPMiddleware`. It marks `{delivery_public_id}` in every route; `{token}` is
always marked. The span of such a route shows the pattern as its `url.path`.

**Guaranteed:** a value in the place where a registered route has a marked
parameter is never on the request line, the panic line, or the request's span,
its name included. This holds for every method and host, whatever other route
or catch-all matched, with no match at all, when a middleware refused the
request, and however the path is encoded. The place is the position after the
same literal segments, so a path that goes on after the value is covered too.

**It rests on the list of patterns.** `ServeMux` does not list its routes, so
`telemetry.WithRoutes` takes them next to the router. `Router` in
`internal/routes` collects them. A route registered on the mux behind its back
is not in the list, and its secrets are not protected when another route or none
matched. With no list at all no part of a raw path is recorded: `url.path` is the
pattern or `REDACTED`, and there is no `path_prefix`.

**Not covered:** a value sent to another place, such as after a misspelled
literal; at most the first segment of such a path is shown, unless an ordinary
route matches it. Nor are the app's own log lines, spans, and errors.

### Tracing Your Own Work

The method, for a new app or a new feature:

1. **Wrap the chokepoints.** Incoming requests, the database, and outbound clients are each wrapped once, and everything behind them is covered: `telemetry.HTTPMiddleware`, `telemetry.OpenDB`, and the [two transports](#outbound-http).
2. **Give every background job a root span** with [`telemetry.RunJob`](#background-jobs), and call `Idle()` when it found nothing to do.
3. **Name a few real phases** inside long work with `telemetry.Tracer().Start(ctx, "fetch feeds")`, and end them. Not one span per function.
4. **Record ids on spans and logs, never in metric labels.** A label comes from a fixed list.
5. **Never put an error's text on a span.** It can quote a URL, a stored value or what a provider answered. Set the error status with no description and `error.type` from `telemetry.ErrorKind(err)`; the text goes, [cleaned](#errors-in-lines), on the log line with the same `trace_id`. Do not call `span.RecordError`.
6. **Cap anything unbounded.** Work whose statement or call count has no fixed bound gets a [span budget](#span-budgets), and says on its span what was left out.
7. **Name deliberate waits** with a [wait span](#deliberate-waits), so a pause is not taken for a slow server.
8. **Check every outside address.** If a path or query can hold a credential or a personal identifier, record the call [by hand](#calls-with-a-secret-address).

`telemetry.Phase(ctx, "fetch feeds", func(ctx context.Context) error { ... })`
is point 3 with point 5 built in: the step's span has the kind of the error it
returned. A panic that passes a span of `telemetry.Tracer()` marks it failed
with `error.type` `panic`; the panic's text is not kept.

### Who Made The Request

The server span names the caller, so traces can be searched by user
(`internal/middleware/trace.go`):

| Attribute | Value | Present |
| --- | --- | --- |
| `user.id` | The user's id | A session or API key authenticated the request |
| `session.id` | The session row's id | A session did |
| `api_key.id` | The key's id | An API key did, rate-limited requests included |
| `request.id` | The `X-Request-ID` of the response | Always |
| `problem.code` | The code of the Problem it was answered with | Refused and failed requests |
| `rate_limit.limiter` | The rate limiter that refused it | `429` answers |

An e-mail address, a token or a key is never recorded. A session id ends or
opens nothing by itself; the refresh token and its
stored hash are other values and are not recorded.

### Database Span Names

A statement's span is named for its operation and main table: `SELECT jobs`,
`INSERT deliveries`, `UPDATE boards`. The same two facts are in
`db.operation.name` and `db.collection.name`.

- The table is the target of an `INSERT`, `UPDATE`, `DELETE`, or `MERGE`, and the first table of the outermost `FROM` of a `SELECT`. Schema and quotes are left out.
- `WITH x AS (...) UPDATE t` is named for the outer statement, `UPDATE t`.
- With no table to name, such as `SELECT 1`, a function call, a derived table, or a `SELECT` from a `WITH` query, the name is the operation alone. A statement whose first word is not a known operation keeps the library's name, such as `sql.conn.exec`.
- Only the first 4096 bytes are read, and only a fixed keyword or a plain identifier of at most 63 bytes can reach the name, never a value or a literal.
- Transaction spans keep their names: `sql.conn.begin_tx`, `sql.tx.commit`, `sql.tx.rollback`.

### Span Budgets

One unit of work may record only so many spans; the rest of its work runs as
usual and is counted on the root of the trace. There are two budgets, one for
database statements and one for outside calls and waits:

| Unit | Statements | Outside calls and waits | Set with |
| --- | --- | --- | --- |
| A request | 200 | 50, the last 10 held back | On by default; `telemetry.WithRequestSpanBudgets` on `HTTPMiddleware` |
| A background job | No limit | No limit | `telemetry.WithJobSpanBudget(n)`, `telemetry.WithJobClientSpanBudget(n, reserve)` |
| `cmd/dbcleanup` | 200 | No limit | As a job |
| Any context | | | `telemetry.WithSpanBudget`, `telemetry.WithClientSpanBudget` |
| Left out, on the root | `db.spans_refused` | `client.spans_refused` | |

- An ordinary request runs fewer than twenty statements and at most a few outside calls. A timezone change, a credential change, a bulk action and an account deletion run a few statements for every rule, and can reach the budget.
- The reserve is for calls that failed or took two seconds or more (`telemetry.SlowClientCall`). They are what a reader looks for, and in long work they come last.
- A job started inside a request does not live on what is left of the request's budgets.
- The two transports, `StartClientCall`, and waits ask the budget by themselves. Code that makes its own client span uses `telemetry.StartClientSpan`, or asks once with `telemetry.TakeClientSpan(ctx, notable)` when the call is over.

### Deliberate Waits

Wrap a pause the app takes on purpose, such as a retry's back-off:

```go
const waitRetry telemetry.WaitReason = "retry"

err := telemetry.Wait(ctx, waitRetry, func(ctx context.Context) error {
	return sleep(ctx, delay)
})
```

`telemetry.StartWait(ctx, reason)` and `End(interrupted)` do the same around
code that is not one function. The span is named `wait retry`. A wait under
50 ms gets no span. Every wait adds to the metric `wait`
(`wait_seconds_total`), labelled `reason`, so an app declares its reasons as
constants. Do not wrap waiting for someone else, such as a lock or an answer.

### Background Jobs

Background work has no incoming request, so it is untraced until it runs
through `telemetry.RunJob`. Wrap one unit of work, such as one tick or one
item, not the loop around it:

```go
err := telemetry.RunJob(ctx, "link check", func(ctx context.Context, job *telemetry.Job) error {
	due, err := s.repo.DueLinks(ctx)
	if err != nil {
		return err
	}

	if len(due) == 0 {
		job.Idle()

		return nil
	}

	job.SetAttributes(attribute.Int("links", len(due)))

	return s.check(ctx, due)
}, telemetry.WithJobSpanBudget(50))
```

- The name is a span name and a metric label: a fixed phrase, never one with an id in it. Ids go on `job.SetAttributes`.
- Use the context the function receives. Statements, outbound calls, and log lines made with it join the job's trace.
- `job.Idle()` says the run found nothing to do. Its whole trace is dropped, earlier database spans included, and only the metrics count it. A run that fails after `Idle` is recorded as an error.
- An unfinished run holds at most 128 finished spans in memory. A run that passes 128 before calling `Idle` has done real work, so its trace is exported from then on and stays. A shorter run is exported when it ends, so a process that is killed mid-run loses that trace.
- `telemetry.WithJobSpanBudget(n)` records at most `n` database spans; later statements run untraced and are counted in `db.spans_refused` on the job's span. The run reads the same count with `job.SpanBudget().Refused()`. `telemetry.WithSpanBudget` does the same for any context.
- `telemetry.WithJobClientSpanBudget(n, reserve)` does it for outside calls and waits; see [Span budgets](#span-budgets).
- `telemetry.WithJobLastSuccess()` adds the gauge `job.last_success`: when the run last ended `ok` or `idle`, in Unix seconds, labelled `job.name`. Use it for a command that is a new process each time. Its `job.runs` starts at 1 on every run, so `increase()` never sees one; ask instead for `time() - max(last_over_time(job_last_success_seconds{job_name="database cleanup"}[3d]))`.
- `telemetry.WithoutStatementSpans(ctx)` keeps the app's own bookkeeping, such as a counter written after every request, out of the trace: its statements record no span and take nothing from the budget. `SpanBudget.Bookkeeping` counts them, and a job with a budget shows the count in `db.bookkeeping_calls`.
- A failed run has the error status and `error.type`: `telemetry.ErrorKind`'s word (`timeout`, `canceled`, `dns`, `connection_refused`, `sqlstate_40001`), else the word an `ErrorType() string` method gives, else the Go type. The error's text is never on the span and `RunJob` logs nothing, so log the error inside the function, where the line gets the trace's id. A panic marks the span failed and carries on.
- An error returned after the caller's context was cancelled, as at shutdown, is not a failure: outcome `interrupted`, `job.interrupted` on the span, no error status. An error returned after the context's deadline passed is a failure of kind `timeout`.
- Each run counts in `job.runs` and `job.duration`, labelled `job.name` and `outcome` (`ok`, `error`, `idle`, or `interrupted`). Prometheus shows the first as `job_name`.
- Wait for goroutines the function starts before it returns.

`cmd/dbcleanup` is the working example.

### Outbound HTTP

Every outbound client wraps its transport in one of two functions. The question
is who runs the server:

| The server is | Use | `traceparent` sent |
| --- | --- | --- |
| Ours | `telemetry.HTTPTransport(base)` | Yes, so the trace continues there |
| Anyone else's | `telemetry.ExternalHTTPTransport(base)` | No; the request is sent byte for byte as without the wrapper |
| Anyone else's, and its address is secret or personal | A plain transport, and [`telemetry.StartClientCall`](#calls-with-a-secret-address) around the call | No |

- Both record a client span named `GET host` with the method, host, path, status code, and error type. Neither records query strings, headers, cookies, bodies, or an error's text.
- The path is recorded. Do not wrap a client whose URLs hold a credential or a personal identifier in the path, such as a chat webhook.
- The span ends when the response body is read to its end or closed.
- Connection reuse, timeouts, and redirects stay as the base transport and client define them. Each redirect hop has its own span.
- Only `HTTPTransport` records the `http.client.request.duration` metric. Other parties' hosts are not a fixed list, so they must not become labels.
- Both count against the [client-span budget](#span-budgets). Past it, `HTTPTransport` still sends `traceparent`, with the parent's id.
- Google, GitHub and Resend calls go through `ExternalHTTPTransport`. Pushover calls never do.
- A Resend call sits in a span named `send email` with `email.type` and `email.message_id`, Resend's own id, which the `email sent` line has as `message_id`.

### Calls With A Secret Address

Rule of thumb: **if the path or the query can hold a credential or a personal
identifier, use `telemetry.StartClientCall`**, not a wrapped transport. Examples
are a token in the query, a car's identification number, or a person's account
id in the path.

```go
call := telemetry.StartClientCall(ctx, "pushover.receipt", http.MethodGet, "api.pushover.net")
response, err := client.Do(request)
call.End(telemetry.StatusCode(response), err)
```

- The span is named for the operation, a fixed name you choose, and holds the operation, method, host, status code, `error.type`, and duration. It is never given the request, so nothing of the path, query, headers, or body can reach it. A URL passed as the operation or host by mistake is recorded as `invalid`.
- `End` keeps only an error's kind. `net/http` quotes the whole URL in its errors, and `logtext` cuts query strings but not paths. So when the path is the secret, log `error_kind` and leave the error's text out.
- `call.SetAttributes` is for facts the app knows, such as its own ids or a count.
- The client's transport must not be wrapped, or it records the path after all.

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
Each dispatch is also one `anchor.delivery` trace carrying both ids, and
`anchor.delivery.lease_recovered` when it took over a claim; see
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
