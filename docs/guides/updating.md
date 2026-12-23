---
title: "Updating"
description: "Update an application based on Boilerplate"
order: 35
---

# Updating

Preserve Git ancestry so derived products can merge future boilerplate updates.

## Create A Spin-Off

Clone this repository, rename its remote to `boilerplate`, and add the product repository as `origin`.
Never use a file copy plus `git init`.

## Synchronize Boilerplate Changes

When authorized to synchronize a product:

1. Require a clean worktree.
2. Fetch `boilerplate/main`, record the original branch and SHA, and create a temporary local branch from it.
3. Run `git merge --no-ff boilerplate/main`; resolve only real conflicts while preserving product behavior.
4. Prove inclusion with `git merge-base --is-ancestor boilerplate/main HEAD` and review the complete diff.
5. Run `make verify` and fix introduced failures.
6. Fast-forward the original branch to the verified branch and push only when authorized.
7. Delete only the temporary local branch.

Do not cherry-pick or manually recreate changes; the merge commit records upstream ancestry.

When a merge brings in the identity boundary (`internal/identity`), product code that imported identity repositories from `internal/repository` or queried identity tables fails `make verify`; move that work behind an `internal/identity` method, a `TxHook`, or `AccountLocker` rather than adding lint or test exceptions.

When a merge brings in `internal/telemetry`:

- Every binary's `logger.Init` call needs the two new arguments, `cfg.ServiceName` and `cfg.AppEnv`; a missed call fails to compile.
- Each long-running binary other than `cmd/server` calls `telemetry.Setup` after `logger.Init` and defers the returned function, as `cmd/server/main.go` does.
- A product that replaced the pool opening in `db.Init` opens it through `telemetry.OpenDB`, or `telemetry.OpenDBConnector` for a driver connector such as pgx's `stdlib.GetConnector`.
- Remove `service`, `env`, `trace_id`, and `span_id` from the product's own log calls; they are added to every line.
- A product-owned HTTP client that calls another of our services wraps its transport in `telemetry.HTTPTransport`; one that calls anyone else's site uses `telemetry.ExternalHTTPTransport`.
- Background work runs through `telemetry.RunJob`, or its database statements are not traced. See [Logging](../features/logging.md#background-jobs).
- `job.runs` and `job.duration` are labelled `job.name` (`job_name` in Prometheus), no longer `job`, and `outcome` gained `interrupted`. Change dashboards and alerts that read the old label.
- Spans hold an error's kind and never its text. Remove the product's own `span.RecordError` calls and status descriptions, and log the text inside the job. See [Tracing your own work](../features/logging.md#tracing-your-own-work).
- Log an error from an outbound call through `internal/logger/logtext`, and check the product's log lines against the [levels](../features/logging.md#levels).
- `cmd/dbcleanup` sends metrics and traces: prefix its scheduled command with `OTEL_SERVICE_NAME=<product>-cleanup`.
- The request line has `route`, not `path`. Change dashboards, alerts, and saved searches that read `path` on `http request`, `rate limit exceeded`, or `csrf validation failed`.
- On the `failed to delete file from storage` line the field `path` is now `storage_path`. Change saved searches that read it.
- Pass the product's router to `telemetry.HTTPMiddleware(telemetry.WithRoutes(mux, patterns...))`, with every pattern registered on it (`router.Patterns()`). A product whose router registers on the mux in methods of its own sends those through `handleApp` too. Without the patterns nothing of a raw path is recorded, and one left out is not protected. Name every path parameter whose value is a credential in `telemetry.WithSecretPathParameters` (see [Secret path parameters](../features/logging.md#secret-path-parameters)), and remove any log line of the product's own that prints `r.URL.Path`.
- A client whose path or query holds a credential or a personal identifier uses a plain transport and `telemetry.StartClientCall`.
- Requests have span budgets by default: 200 statements, 50 outside calls. A request therefore stops recording statement spans after its first 200; the rest still run and are counted in `db.spans_refused` on its span. A goroutine that outlives its request, when it keeps the request's context values, takes from the same budgets, and what it is refused after the request ended is counted nowhere: run such work through `telemetry.RunJob`. A product with larger requests sets `telemetry.WithRequestSpanBudgets`.
- Replace the product's own wait spans and client-span budget with `telemetry.StartWait` and `telemetry.WithClientSpanBudget`; keep its reasons as `telemetry.WaitReason` constants.
- Every binary calls `logger.Flush()` last, before `os.Exit` too.
- Object keys are recorded on storage spans. A product whose keys hold more than internal ids removes `storage.key` in `internal/storage/trace.go`.
- `compose.yaml` now sets `OTEL_SERVICE_NAME: boilerplate-api`, the endpoint, `dokploy-network`, and a `logging` block. In the Compose file the product deploys, on every service:
  - set `OTEL_SERVICE_NAME` to the process's own name, `<product>-api`, `<product>-worker`, and so on; never keep `boilerplate-api` and never share one name between two processes;
  - set `OTEL_EXPORTER_OTLP_ENDPOINT: http://otelcol-agent:4318`, the full OTLP/HTTP URL; without it only the log fields change;
  - list both `default` and the external `dokploy-network` under `networks`;
  - add `logging` with `driver: json-file` and options `labels: "com.docker.compose.project,com.docker.compose.service"`, `max-size: "20m"`, `max-file: "3"`.
- A product that deploys a different Compose file applies the same four settings there and resolves the `compose.yaml` conflict in favour of its own services. [Deployment](deployment.md#monitoring) explains each setting.

## Merging The Observability Pass Into An App

The checklist for an app that merges the template's request line, span budgets,
decisions, and guide. Each step names what to do; the sections above and
[Logging](../features/logging.md) say why. An app that has done a step already
skips it.

Requests:

1. Pass the router and all its patterns: `telemetry.HTTPMiddleware(telemetry.WithRoutes(mux, patterns...), decision.PerRequest("request"))`. Send every registration through the one function that collects the patterns.
2. Name every path parameter whose value is a credential in `telemetry.WithSecretPathParameters`. `{token}` is always marked.
3. Remove every line of the app's own that prints `r.URL.Path`. A line names its route with `telemetry.RequestRoute(r)`.
4. Change dashboards, alerts, and saved searches from `path` to `route`.
5. Set `telemetry.WithRequestSpanBudgets` if one request runs more than 200 statements or 50 outside calls on purpose. Run work that outlives its request through `telemetry.RunJob`.
6. Next to an answer that does not go through `api.WriteError`, call `telemetry.RecordProblem`.

Outside calls and jobs:

7. Use a plain transport and `telemetry.StartClientCall` for a client whose path or query holds a credential or a personal identifier.
8. Check what the app's object keys hold. If it is more than internal ids, take `storage.key` out.
9. Give every background job `decision.PerJob("job")` beside its span budgets, and append `decision.RecorderOf(ctx).LogAttrs()` to its own line.
10. Read job metrics by `job_name`; the old label `job` is Prometheus's own.

Processes and the image:

11. Call `logger.Flush()` last in every binary, also before `os.Exit`.
12. Check the `Dockerfile` and `.dockerignore` as described [below](#the-build-version).

Decisions:

13. Declare the app's kinds, each a constant named like its value, and call `decision.Configure` once at start-up in every binary. Use a kind of the template's where it fits, and list only the reasons the app adds.
14. An app with a decision helper of its own replaces it. Keep its message and metric name with `Config.Message` and `Config.Metric`, so searches and dashboards go on working.
15. List in `Config.Without` the template's reasons of the parts the app removed.
16. Record the app's decision points. Never put a reason for a refused credential in an answer, and never an address or a credential in a fact.
17. `BlogService.Posts`, `Post`, and `PostsByTag`, and `LegalService.LoadPages` and `Page`, take a context first. An app that calls them passes the request's.

The guide:

18. Extend [Investigating](investigating.md#extending-this-guide-in-an-app): the process names, the app's questions with queries that were run, and its rows in tables with the same marks.
19. Keep `internal/guidetest/investigating_test.go`, with `decision.Configure` at its start and the app's helpers in `ProblemCalls`, `SpanCalls`, and `AttributeCalls`. It fails until the tables and the code agree. A documented name passes only when it is recorded in the place its table is about (listed at `guidetest.Check`); the same word elsewhere in the code does not count. `Check` is called as before. If it reports a name the app does record, name the helper that records it, or put a name built from parts in `Elsewhere` with the reason beside it.
20. Link the guide from the app's `AGENTS.md`.

Then run `make verify`, and after the deploy ask the guide's questions once about
real requests.

### What The Blind Test Added

A merge brings all of it. Check these by hand:

- `middleware.CORS(app.Cfg, app.ClientIPResolver)` in the app's routes, where the merge conflicted there. Without the resolver a refused origin has no request line.
- Searches, dashboards, and alerts that read `ip` on `csrf validation failed` or `rate limit exceeded` (now `remote_addr`), the `http_route` `unmatched` for refused requests (now their route), or `path_prefix` for a scanner's own words (no longer recorded).
- An app whose middleware runs in another order changes the table `checks` in its guide, and the test in `internal/routes/burst_test.go`.
- `telemetry.WithJobLastSuccess()` can stay or go; every job records it now.

### The Build Version

When a merge brings in the build version (`APP_VERSION`, `internal/telemetry/version.go`), check the product's `Dockerfile` and `.dockerignore` together, also when both merged without a conflict:

- **Its own build lines.** `.dockerignore` now lets `.git/HEAD` and the refs into the build and nothing else of `.git`, and on such a `.git` a plain `go build` fails with `error obtaining VCS status`. `ENV GOFLAGS=-buildvcs=false` in the build stage covers every build line below it. Every stage that builds needs it, and a product that sets `GOFLAGS` itself adds the flag to its own value.
- **The version in its own binaries.** A product's extra command says `unknown` unless its build line is in the same `RUN` as the template's and has `-ldflags "$flags"`. The flag's path starts with `$(go list -m)`, the product's own module; never write a module path there, because the linker ignores a wrong one silently. Build the image and read `version` on the `server starting` line.
- **Its own `.dockerignore`.** A product that keeps `.git` out completely still builds, and its version is `unknown` unless it passes `APP_VERSION`. Never let in `.git/config`, which can hold a token.
- **A product with its own version step keeps it.** One that reads the version with `git rev-parse` on a bind mount of the repository, as Suzu does, needs the objects of `.git` there: it keeps its own `.dockerignore` and its own version step, and takes neither from the template.
- `APP_VERSION` may hold letters, digits and `. _ + : / @ ~ -`. Anything else, such as a space, builds as `unknown`.

## Repair A Legacy Copied Repository

Use `--allow-unrelated-histories` only for the first repair of a copied repository, review that merge closely, and preserve its ancestry thereafter.
