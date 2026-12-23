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
| `trace_id`, `span_id` | The span in the log call's context | Inside a request |
| `request_id`, `user_id`, `session_id` | Request context | When known |

- Keep `msg` a fixed phrase and put changing values in fields.
- Use the context forms (`slog.InfoContext`) so request lines carry the trace.
- Do not pass `service`, `env`, `trace_id`, or `span_id` as log fields; `slog` would print the key twice.
- Every binary calls `logger.Init(isDev, sentryDSN, service, env)` once after loading configuration. Only a start that fails before that, such as a configuration error, prints plain text; a normal start prints none, so `config.Load` logs nothing and each binary reports a missing `.env` file after `logger.Init`.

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
- An incoming `traceparent` continues the caller's trace. Every trace is kept; a caller's sampled flag is ignored. Baggage is not propagated.
- Spans never hold the query string (`url.query` is `REDACTED`, and it is cut from outbound `url.full`, along with credentials and the fragment), and a path matched by a `{token}` pattern is recorded as the pattern. Headers, cookies, and bodies are never recorded.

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
- `telemetry.WithJobSpanBudget(n)` records at most `n` database spans; later statements run untraced and are counted in `db.spans_refused` on the job's span. `telemetry.WithSpanBudget` does the same for any context.
- An error is recorded on the span with the query strings of its URLs cut out. A panic marks the span failed and carries on.
- Each run counts in `job.runs` and `job.duration`, labelled `job` and `outcome` (`ok`, `error`, or `idle`).
- Wait for goroutines the function starts before it returns.

`cmd/dbcleanup` is the working example.

### Outbound HTTP

Every outbound client wraps its transport in one of two functions. The question
is who runs the server:

| The server is | Use | `traceparent` sent |
| --- | --- | --- |
| Ours | `telemetry.HTTPTransport(base)` | Yes, so the trace continues there |
| Anyone else's | `telemetry.ExternalHTTPTransport(base)` | No; the request is sent byte for byte as without the wrapper |

- Both record a client span named `GET host` with the method, host, path, status code, and error type. Neither records query strings, headers, cookies, or bodies.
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
