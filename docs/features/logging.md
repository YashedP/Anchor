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
| `request_id`, `user_id`, `session_id` | Request context | When known |

- Keep `msg` a fixed phrase and put changing values in fields.
- Use the context forms (`slog.InfoContext`) so lines carry the trace. The plain forms are for code no context reaches.
- Do not pass `service`, `env`, `trace_id`, or `span_id` as log fields; `slog` would print the key twice.
- Every binary calls `logger.Init(isDev, sentryDSN, service, env)` once after loading configuration. What happens before that prints plain text: a start that fails there, and a `config invalid ..., using default` warning for each setting that cannot be read, which names the setting and not its value. A normal start prints none, so each binary reports a missing `.env` file after `logger.Init`.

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

## Traces And Metrics

`internal/telemetry` is the one shared setup, built on OpenTelemetry.
`telemetry.Setup` installs the tracer and meter providers and the W3C
trace-context propagator, and returns the shutdown function the caller defers.

- `OTEL_EXPORTER_OTLP_ENDPOINT` is the collector's OTLP/HTTP base URL, such as `http://otelcol-agent:4318`. Empty means export is off: spans still get ids for log lines, and nothing is recorded or sent. A value that is not an `http` or `https` URL with a host, or that holds credentials, a query string, or a fragment, also keeps export off and logs one `telemetry export disabled` warning that does not quote the value. Port 4317 is the collector's gRPC port; it logs a warning at start-up because only OTLP over HTTP (4318) is spoken.
- The resource carries `service.name` from `OTEL_SERVICE_NAME` and `deployment.environment.name` from `APP_ENV`.
- `telemetry.HTTPMiddleware` is the outermost application middleware and `telemetry.RouteMiddleware` wraps the mux. Each request gets a server span and the standard `http.server.request.duration` metric, labelled only with method, status code, and `http.route`. The route is the pattern, such as `/v1/goals/{id}`, never the raw path.
- A request that ends with no matched pattern gets the fixed `http.route` label `unmatched` on its metrics: one a middleware answered before the router, such as a refused CORS preflight, or one the mux answered by itself. Its span has no `http.route`. A path no route serves still matches the fallback pattern `/{path...}`.
- `GET /health` bypasses the application chain, so health probes make no spans or metrics.
- `db.Init` opens the pool through `telemetry.OpenDB`; a pool built from a driver connector uses `telemetry.OpenDBConnector`. Queries inside a request or a traced job become child spans holding the SQL text with its placeholders, never argument values; work with no span in its context, such as migrations, is not traced. Connection-pool metrics are always registered.
- A failed statement's span has the error status and `error.type`: `sqlstate_22P02`, or `telemetry.ErrorKind`'s word for an error that is not PostgreSQL's. The error's text is never on the span, because PostgreSQL quotes the value it refused. `sql.ErrNoRows` and `driver.ErrSkip` are not failures.
- An incoming `traceparent` continues the caller's trace. Every trace is kept; a caller's sampled flag is ignored. Baggage is not propagated.
- Spans never hold the query string (`url.query` is `REDACTED`, and it is cut from outbound `url.full`, along with credentials and the fragment), and a path matched by a `{token}` pattern is recorded as the pattern. Headers, cookies, and bodies are never recorded.

### Tracing Your Own Work

The method, for a new app or a new feature:

1. **Wrap the chokepoints.** Incoming requests, the database, and outbound clients are each wrapped once, and everything behind them is covered: `telemetry.HTTPMiddleware`, `telemetry.OpenDB`, and the [two transports](#outbound-http).
2. **Give every background job a root span** with [`telemetry.RunJob`](#background-jobs), and call `Idle()` when it found nothing to do.
3. **Name a few real phases** inside long work with `telemetry.Tracer().Start(ctx, "fetch feeds")`, and end them. Not one span per function.
4. **Record ids on spans and logs, never in metric labels.** A label comes from a [fixed list](#app-metrics).
5. **Never put an error's text on a span.** It can quote a URL, a stored value or what a provider answered. Set the error status with no description and `error.type` from `telemetry.ErrorKind(err)`; the text goes, [cleaned](#errors-in-lines), on the log line with the same `trace_id`. Do not call `span.RecordError`.
6. **Cap anything unbounded.** Work whose statement count has no fixed bound gets a [span budget](#background-jobs), and says on its span what was left out.

### Who Made The Request

The server span names the caller, so traces can be searched by user
(`internal/middleware/trace.go`):

| Attribute | Value | Present |
| --- | --- | --- |
| `user.id` | The user's id | A session or API key authenticated the request |
| `session.id` | The session row's id | A session did |
| `api_key.id` | The key's id | An API key did, rate-limited requests included |
| `request.id` | The `X-Request-ID` of the response | Always |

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

- Both record a client span named `GET host` with the method, host, path, status code, and error type. Neither records query strings, headers, cookies, bodies, or an error's text.
- The path is recorded. Do not wrap a client whose URLs hold a credential in the path, such as a chat webhook.
- The span ends when the response body is read to its end or closed.
- Connection reuse, timeouts, and redirects stay as the base transport and client define them. Each redirect hop has its own span.
- Only `HTTPTransport` records the `http.client.request.duration` metric. Other parties' hosts are not a fixed list, so they must not become labels.
- Google, GitHub, Resend, and Stripe calls go through `ExternalHTTPTransport`. The S3 client is not wrapped: the AWS SDK applies its own timeouts and redirect rules only to its own client type.

## Monitoring Never Breaks The App

- `telemetry.Setup` returns no error. A bad endpoint or a failed exporter is logged as a warning and the app starts without export.
- Exports run in the background from bounded queues. When the collector is down or unreachable, requests are served as usual and the telemetry is dropped.
- Export failures log `telemetry dropped` at warn level at most once a minute.
- OpenTelemetry's own diagnostics go through `slog` as `telemetry internal` warn lines, at most once a minute, so nothing reaches stdout or stderr as plain text. Its info and debug lines are dropped.
- Shutdown flushes with a five-second deadline, after the server and database have stopped. Traces and metrics flush side by side, so a slow collector cannot use up the time the other signal needs.

## App Metrics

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
