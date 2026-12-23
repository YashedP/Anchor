---
title: "Logging"
description: "Structured logging, request tracing, and metrics"
order: 18
---

# Logging

The backend uses structured logs for request visibility, operational debugging,
and security-sensitive workflows.

Logs should help answer what happened without exposing secrets. Raw tokens,
credentials, authorization headers, provider secrets, and sensitive request
payloads should never be logged.

To find out what happened from what was recorded, read
[Investigating](../guides/investigating.md). It has the queries, and a table of
every name.

Normalized account and recipient email addresses are an intentional operational
PII exception for authentication and email-delivery diagnostics. Production log
stores must restrict access, define retention, and support deletion obligations.
This exception never extends to tokens, credentials, or arbitrary request data.

Error tracking can be enabled in production when the product needs external
alerting and issue aggregation.

## Log Line

Production prints one JSON object per line on stdout with `slog`'s default
keys; development prints the same fields as text. Logs are never sent over the
network: a collector reads them from Docker's log files.

| Field | Source | Present |
| --- | --- | --- |
| `time`, `level`, `msg` | `slog` | Always |
| `service` | `OTEL_SERVICE_NAME`, else `APP_NAME` in lower-kebab-case | Always |
| `env` | `APP_ENV` | Always |
| `trace_id`, `span_id` | The span in the log call's context | Inside a request or a background job |
| `request_id`, `user_id`, `session_id`, `api_key_id` | Request context | When known |

- Keep `msg` a fixed phrase and put changing values in fields.
- Use the context forms (`slog.InfoContext`) so lines carry the trace. The plain forms are for code no context reaches.
- Do not pass `service`, `env`, `trace_id`, or `span_id` as log fields; `slog` would print the key twice.
- Every binary calls `logger.Init(isDev, sentryDSN, service, env)` once after loading configuration. What happens before that prints plain text: a start that fails there, and a `config invalid ..., using default` warning for each setting that cannot be read, which names the setting and not its value. A normal start prints none, so each binary reports a missing `.env` file after `logger.Init`.

### The Request Line

Each request ends with one `http request` line at `INFO`:

| Field | Value | Present |
| --- | --- | --- |
| `method`, `status`, `duration_ms` | The request and its answer | Always |
| `route` | The matched pattern without its method, such as `/v1/goals/{id}` | Always; `unmatched` when there is none |
| `route_match` | `unknown_path`, or `method_not_allowed` for a path that has a route under another method | Only when no route of the app's own matched |
| `path_prefix` | The start of the path, as far as it is the app's own text | Only then, and when there is such a start |
| `remote_addr` | The client's address as `internal/clientip` checked it | Always |
| `problem_code` | The `code` of the Problem the request was answered with, such as `goal_limit_reached` | Refused and failed requests |
| `content_type` | The answer's media type | When it has one |
| `limiter` | The rate limiter that refused it, such as `password` or `api_key_per_user` | `429` answers |
| `credential`, `key_id` | What it came with: `api_key` with the key's public id, `bearer_other`, `session_cookie`, or `none` | A status of 400 or more |
| `user_id`, `session_id`, `api_key_id` | Who made the request | When known |
| `decisions`, `decisions_dropped`, `routine` | How many [decisions](#decisions) the request made: notable ones by kind, routine ones by reason | When it made any |

- **The raw path is never logged**, and neither is the query string: a path can hold a credential, such as the last part of a provider's callback. Do not log `r.URL.Path` anywhere. A line about a request names its route with `telemetry.RequestRoute(r)`, as the rate-limit and CSRF lines do.
- `credential` is read from the request's headers by shape alone (`internal/middleware/credential.go`). It never says whether the credential was good, and takes the same steps for a real key and a made-up one.
- A request a middleware refused before the router still names the route it was for, because `telemetry.HTTPMiddleware` is given the router and its patterns with `telemetry.WithRoutes(router.appMux, router.Patterns()...)`.
- A path nobody serves is text its sender chose. `route` is then the catch-all's pattern, `/{path...}`, or `unmatched`, and `path_prefix` holds only the leading segments that are the literal start of a registered pattern: `/webhooks/` for `/webhooks/typo`, and nothing for `/wp-admin/x`. It ends in a slash when the path goes on after it. It stops where a registered route has a [secret parameter](#secret-path-parameters), even at another route's literal.
- The router's own `404` and `405` get the `problem_code` `unknown_path` or `method_not_allowed` from `middleware.RequestLogging`. When another check refused the request first, its code stays and `route_match` says what the router would have found.
- `api.WriteError` records the problem's code, once, for every refusal. Next to an answer that does not go through it, call `telemetry.RecordProblem(ctx, "code")`. The payment webhook does so for its plain-text answers: `billing_unavailable`, `unknown_payment_provider`, `payload_too_large`, `webhook_unreadable`, `invalid_webhook_signature`, `invalid_webhook` (signed, but not usable), and `webhook_failed`.
- A request whose origin CORS refuses gets the same line, because `middleware.CORS` is given the client IP resolver; without it, only a span. A stranger can write such lines at will, but no more of them than by asking for a path nobody serves: one short line of fixed words for each request. The preflight of an allowed origin has a span and no line.

A handler that panics gets one `request panicked` line at `ERROR` in place of
its request line. It has the same fields without `status`, and also
`error_kind` `panic`, the panic's value [cleaned](#errors-in-lines), and
`stack`: at most 20 functions with file and line, never their arguments. The
client sees the connection cut, as `net/http` does by itself.

### Levels

One rule for every process:

| Level | Meaning | Examples |
| --- | --- | --- |
| `ERROR` | The app is broken or lost work, and someone should look | A request failed for a reason the app did not expect, a job failed, a webhook could not be applied |
| `WARN` | The outside world misbehaved, or work was degraded, and the app handled it | A provider refused a sign-in code, a notification e-mail was not sent, a wrong password |
| `INFO` | A unit of work finished, or a state changed | A cleanup finished, a user signed in, the server started |
| `DEBUG` | Detail for a person debugging; not printed in production | An answer could not be written to a closed connection |

- Work a shutdown cut off is `INFO`, and so is a request its client cancelled. Work that ran into its own time limit failed.
- One failure is one line, written by whoever knows its subject and what happens next. The layers below return the error. A handler that returns an unexpected error does not log it: `api.WriteError` does. A payment provider logs its own webhook failures, with the event.
- A line inside a loop is one summary with a count, or is limited in time.

### Decisions

A failure travels as an error. A **decision** is a choice that is not an error
and still changes the outcome: why a credential was refused, why an event was
ignored, why a mail was not sent. `internal/decision` records it:

```go
decision.Record(ctx, decision.New(decision.EventIgnored, "event_stale",
	decision.ID("subscription_id", subscription.ID)))
```

Each is one event named `decision` on the current span, one `INFO` line with that
message, and one in the counter `decisions`, labelled `kind`. The line has `kind`,
`reason`, and the facts. The template's kinds and reasons are listed in
[Investigating](../guides/investigating.md#decisions).

**When to record one.** When a person investigating would ask why, and nothing
recorded says it. Not for plain validation, not for a refusal whose
`problem_code` says it all, and not for an error.

**The kind and the reason are constants.** The kind is a constant named like its
value, and the reason a `lower_snake_case` literal at the call site. Both are
registered. One that is not is recorded as `unregistered`, and a test fails.

**Notable or routine.** Every reason is one or the other:

- **Notable:** a person investigating a problem would want the line.
- **Routine:** the expected outcome of healthy work, such as an expired access token. It is counted and put on the span, never written as a line.
- When in doubt it is notable. A routine reason belongs to one kind only.

A choice that has a line of its own already, one that can hold more, such as an
error's text, is `decision.New(...).LoggedElsewhere()`: counted, on the span, and
no second line.

**Facts are typed.** `Int`, `Float`, `Bool`, `Seconds`, `Time`; `Name` for a word
the code chose; `ID` for an identifier; `Path` for a URL without its query string.

- `ID` records `unusual` for anything not shaped like an identifier, and `Name` for anything with an `@`. A token is shaped like an identifier: never pass one.
- A key every line has already, and `to` and `email`, cannot name a fact. Texts are cut at 80 characters and paths at 200.
- Facts that belong to all choices of some work go on its context: `ctx = decision.With(ctx, decision.ID("event_id", event.ID))`.

**Credentials.** A reason may say why a credential was refused only here, never
in the body, status, headers, or timing of an answer. See
[Security](security.md#error-behavior).

**The caps.** A unit of work has a recorder: each request through
`decision.PerRequest("request")` on `telemetry.HTTPMiddleware`, and a job through
the option `decision.PerJob("job")`. It writes at most 50 notable decisions, the
same kind and reason at most 3 times, and 3 span events for each routine reason
(`decision.WithLimit`, `decision.WithRepeatLimit`). All are counted. The totals
are on the root span as `<prefix>.decisions.<kind>`,
`<prefix>.routine.<reason>`, and `<prefix>.decisions_dropped`. For a job's own
line, append `decision.RecorderOf(ctx).LogAttrs()`.

- With a trace and no recorder there is no cap. With neither, as in a command run by hand, nothing is written.
- A run that ends idle has no trace, so record nothing notable in one.

**Code without a context** returns `decision.Notes` on the value it returns
anyway (`Add`, `AddOnce`, `AddCount`), and the caller records them. Do one or the
other, never both.

**In an app.** Declare the kinds beside the constants, and register them once at
start-up, in every binary:

```go
const PagingStopped decision.Kind = "paging_stopped"

decision.Configure(decision.Config{
	Kinds: []decision.Definition{{
		Kind:    PagingStopped,
		Meaning: "Paging ended before the site's own end of the list.",
		Notable: []decision.Reason{"page_limit"},
		Routine: []decision.Reason{"known_jobs"},
	}},
})
```

They are added to the template's. For a kind both have, list only the new
reasons. `Config` can also set the line's message, the counter's name, one more
label with a fixed list of values, and the template's reasons the app does not
give (`Without`). `decisiontest.CheckVocabulary` fails when the call sites, the
registry, and the guide's table disagree, and `decisiontest.Record` and `Want`
check a single choice in a test.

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
| Stripe | `stripe package warning` at `WARN` for what it handled itself, such as a retry; `stripe package error` at `DEBUG`, because it also returns the error and the app logs that |
| `net/http` | `http server complaint` at `WARN`, through `logger.StdLogger` |

With Sentry on, its events carry `service`, `env`, and the trace's ids. Each
binary calls `logger.Flush()` last, or the error that stopped it can be lost.

## Traces And Metrics

`internal/telemetry` is the one shared setup, built on OpenTelemetry.
`telemetry.Setup` installs the tracer and meter providers and the W3C
trace-context propagator, and returns the shutdown function the caller defers.

- `OTEL_EXPORTER_OTLP_ENDPOINT` is the collector's OTLP/HTTP base URL, such as `http://otelcol-agent:4318`. Empty means export is off: spans still get ids for log lines, and nothing is recorded or sent. A value that is not an `http` or `https` URL with a host, or that holds credentials, a query string, or a fragment, also keeps export off and logs one `telemetry export disabled` warning that does not quote the value. Port 4317 is the collector's gRPC port; it logs a warning at start-up because only OTLP over HTTP (4318) is spoken.
- The resource carries `service.name` from `OTEL_SERVICE_NAME`, `deployment.environment.name` from `APP_ENV`, and `service.version` from `telemetry.Version()`: the `APP_VERSION` build argument, else the commit, else `unknown`. The `server starting` and `server stopped` lines say the version too.
- A connection to the collector is kept for 30 seconds without use. It must be less than the collector's own limit, 60 seconds by default: metrics leave every 60 seconds, so a connection that is kept longer is used at the very moment the collector closes it, and the export is lost with `connection reset by peer`, `broken pipe`, `EOF`, or `use of closed network connection`. An export that loses its connection all the same is sent once more, on a new one. That holds for the final flush of a short command too, within its five seconds. With one of OpenTelemetry's certificate variables set, the exporter keeps its own client and does neither.
- `telemetry.HTTPMiddleware` is the outermost application middleware and `telemetry.RouteMiddleware` wraps the mux. Each request gets a server span and the standard `http.server.request.duration` metric, labelled only with method, status code, and `http.route`. The route is the pattern, such as `/v1/goals/{id}`, never the raw path.
- A request a middleware answered before the router gets the route it was for all the same, as its span's name and `http.route` and as the metric's label. `unmatched` is the label of a request no pattern matches, and its span has no `http.route`. With the fallback pattern `/{path...}` there is none.
- `route.match` on the span is `route_match` on the line (`telemetry.RouteMatch`).
- `GET /health` bypasses the application chain, so health probes make no spans or metrics.
- `db.Init` opens the pool through `telemetry.OpenDB`; a pool built from a driver connector uses `telemetry.OpenDBConnector`. Queries inside a request or a traced job become child spans holding the SQL text with its placeholders, never argument values; work with no span in its context, such as migrations, is not traced. Connection-pool metrics are always registered.
- A failed statement's span has the error status and `error.type`: `sqlstate_22P02` for PostgreSQL, `sqlite_busy` or `sqlite_constraint_unique` for SQLite, or `telemetry.ErrorKind`'s word for any other error. SQLite's kinds come from its result code, never from its message: `busy`, `locked`, `readonly`, `interrupt`, `io_error`, `corrupt`, `full`, `cannot_open`, `not_a_database`, `error`, and `constraint` with `_check`, `_foreign_key`, `_not_null`, `_primary_key`, `_rowid`, `_trigger`, or `_unique`. The error's text is never on the span, because PostgreSQL quotes the value it refused. `sql.ErrNoRows` and `driver.ErrSkip` are not failures.
- An incoming `traceparent` continues the caller's trace. Every trace is kept; a caller's sampled flag is ignored. Baggage is not propagated.
- Spans never hold the query string (`url.query` is `REDACTED`, and it is cut from outbound `url.full`, along with credentials and the fragment), and the path follows the next rule. Headers, cookies, and bodies are never recorded.
- `url.path` holds the raw path of an ordinary route. A route that ends in `/` or `{name...}` shows its literal start and `REDACTED`, and a path no route of the app's own matched shows `path_prefix` and `REDACTED`, or the path if all of it is the start of a registered pattern. A path with percent-encoding, an empty segment, or a dot segment shows the route's pattern. See [Secret path parameters](#secret-path-parameters).
- `client.address` is the address on the request line, or empty for a request without one, such as an allowed preflight. It is never what the caller wrote in `X-Forwarded-For`.

### Secret Path Parameters

When a path parameter's value is a credential, name the parameter in
`telemetry.WithSecretPathParameters("receipt")`, an option of
`telemetry.HTTPMiddleware`. It marks `{receipt}` in every route; `{token}` is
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

**A path nobody serves** shows only literal starts of registered patterns, so a
value anywhere in it is not recorded either.

**Not covered:** a value sent where an ordinary route takes an ordinary
parameter, and the app's own log lines, spans, and errors.

### Tracing Your Own Work

The method, for a new app or a new feature:

1. **Wrap the chokepoints.** Incoming requests, the database, and outbound clients are each wrapped once, and everything behind them is covered: `telemetry.HTTPMiddleware`, `telemetry.OpenDB`, and the [two transports](#outbound-http).
2. **Give every background job a root span** with [`telemetry.RunJob`](#background-jobs), and call `Idle()` when it found nothing to do.
3. **Name a few real phases** inside long work with `telemetry.Tracer().Start(ctx, "fetch feeds")`, and end them. Not one span per function.
4. **Record ids on spans and logs, never in metric labels.** A label comes from a [fixed list](#app-metrics).
5. **Never put an error's text on a span.** It can quote a URL, a stored value or what a provider answered. Set the error status with no description and `error.type` from `telemetry.ErrorKind(err)`; the text goes, [cleaned](#errors-in-lines), on the log line with the same `trace_id`. Do not call `span.RecordError`.
6. **Cap anything unbounded.** Work whose statement or call count has no fixed bound gets a [span budget](#span-budgets), and says on its span what was left out.
7. **Name deliberate waits** with a [wait span](#deliberate-waits), so a pause is not taken for a slow server.
8. **Check every outside address.** If a path or query can hold a credential or a personal identifier, record the call [by hand](#calls-with-a-secret-address).
9. **Record every choice that is not an error** as a [decision](#decisions), with a registered reason. Traces say where the time went; this says why.
10. **Write it down in the [guide](../guides/investigating.md#extending-this-guide-in-an-app).** A test compares its tables with the code.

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
| `credential.kind`, `api_key.key_id` | `credential` and `key_id` of the line | Refused and failed requests |
| `rate_limit.limiter` | The rate limiter that refused it | `429` answers |
| `client.address_source` | Where the client's address came from: `provider_header`, `forwarded_header`, `peer`, or `none` | Requests with a line |
| `payment.event_id`, `payment.event_type`, `payment.outcome` | The provider's event and what became of it | Payment webhooks whose signature was accepted |

An e-mail address, a token or a key is never recorded. A session id ends or
opens nothing by itself ([Security](security.md)); the refresh token and its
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
| `cmd/dbcleanup` | 200 | 100, the last 20 held back | As a job |
| Any context | | | `telemetry.WithSpanBudget`, `telemetry.WithClientSpanBudget` |
| Left out, on the root | `db.spans_refused` | `client.spans_refused` | |

- The template's largest request, creating a goal, runs about 108 statements, and an ordinary one fewer than ten and at most a few outside calls. So the request budgets cut off only a request that has gone wrong.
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
- Every run sets the gauge `job.last_run`, and one that ended `ok` or `idle` also `job.last_success`: when it ended, in Unix seconds, labelled `job.name`. They are for a command that is a new process each time. Its `job.runs` starts at 1 on every run, so `increase()` never sees one; ask instead for `time() - max(last_over_time(job_last_success_seconds{job_name="database cleanup"}[3d]))`. `telemetry.WithJobLastSuccess()` asked for the second gauge and does nothing any more.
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
- Google, GitHub, Resend, and Stripe calls go through `ExternalHTTPTransport`.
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

Object storage uses the same helper for another reason: the AWS SDK applies its
own timeouts and redirect rules only to its own client type, so its transport
cannot be wrapped. `internal/storage` records `storage.put`, `storage.get`, and
`storage.delete` with `storage.bucket`, `storage.key`, and `storage.attempts`.
One span covers the SDK's retries, and `storage.get` ends when the store
answers, before the body is read. The keys hold internal ids alone; a product
that puts more in them, such as an uploaded file's name, takes `storage.key`
out.

## Monitoring Never Breaks The App

- `telemetry.Setup` returns no error. A bad endpoint or a failed exporter is logged as a warning and the app starts without export.
- Exports run in the background from bounded queues. When the collector is down or unreachable, requests are served as usual and the telemetry is dropped.
- Export failures log `telemetry dropped` at warn level at most once a minute. A lost connection is tried once more before it counts as one.
- OpenTelemetry's own diagnostics go through `slog` as `telemetry internal` warn lines, at most once a minute, so nothing reaches stdout or stderr as plain text. Its info and debug lines are dropped.
- Shutdown flushes with a five-second deadline, after the server and database have stopped. Traces and metrics flush side by side, so a slow collector cannot use up the time the other signal needs.

## App Metrics

The template's own are in `internal/metrics`: `auth.attempts`, `emails.sent`,
`webhooks.received`, and `rate_limit.refused`. An app adds its own in a file
beside it or in a package of its own.

Define product metrics with `telemetry.Counter`, `telemetry.Histogram`, or
`telemetry.Meter`. Give `telemetry.Histogram` bucket boundaries when it
measures seconds; the defaults suit milliseconds.

Label rule: a label value must come from a short fixed list written in the
code, such as a status or a platform. Never use an id, an email address, a URL,
a raw path, or an error message as a label: every distinct value becomes a new
time series. Ids belong in logs and traces.

Reserved names: never call a label `job` or `instance`. Prometheus sets both on
every series, and its value replaces the app's, so every job would read
`job="<service>"`. Say what the label names, as in `job.name`. Leave out `le`,
`quantile`, and names that begin with `__` too.
