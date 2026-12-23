# AGENTS.md

<!-- ============================================================================ -->
<!-- YOUR CUSTOM RULES                                                            -->
<!-- This block is yours. Add project-specific rules below.                       -->
<!-- Anchor specialization updates should not touch this block.                  -->
<!-- Rules in this block take precedence over the defaults below.                 -->
<!-- ============================================================================ -->

## Custom rules

### Project-specific implementation rules

- Before specializing this boilerplate, inventory each existing subsystem as keep, replace, or remove. Trace code, commands, runtime assets, Docker/Compose references, migrations, public content, OpenAPI, and Bruno before deleting anything. A product requirement's silence is not authorization to remove reusable platform or operational capabilities.
- Before schema or API implementation, define the canonical product glossary, concrete user scenarios, and route access matrix across session, API-key, capability-token, and webhook trust boundaries. Do not persist speculative resources, states, enums, or policy controls without a concrete user or operational purpose.
- Keep Handler -> Service -> Repository responsibilities strict: handlers parse HTTP input, normalize request values, validate DTOs, and write responses; services own business workflows and invariants; repositories own SQL scoping and persistence behavior.
- Propagate `context.Context` through handlers, services, repositories, providers, and storage operations. Use context-aware database and logging APIs; do not replace a request context with `context.Background()` inside a request flow.
- Normalize request data before validation, then use the same normalized value downstream. Do not validate one value and persist, authenticate, or query with another.
- Keep defaults and cross-field normalization backend-authoritative. Clients may omit values they do not intend to override; services resolve complete final state and enforce invariants before persistence.
- Use the shared API infrastructure instead of hand-rolling request and response behavior: `api.Handle` for error-returning API handlers; `api.DecodeJSON`, `api.ParseQuery`, `api.MergePatch`, and `api.Validate` for input; and `api.WriteJSON`, `api.WriteNoContent`, and Problem Details for output.
- Define request validation with DTO tags and optional `Validate() error` methods for cross-field or domain checks. Public validation fields must use JSON/query names and safe client-facing messages.
- Keep public reusable API response/resource structs in `internal/model`, colocated with the matching domain model when possible. Avoid generic catch-all response files unless the shape is genuinely cross-domain. Handlers own request DTOs and endpoint-specific validation shapes, while services own workflow structs only when they are not serialized API resources.
- For RFC 7396 merge-patch endpoints, use `api.MergePatch[T, V](r, current)`: `T` is the resource/model being patched, `V` is the API request DTO that constrains allowed patch fields, and callers validate the returned `V` for request contract validation.
- Keep merge-patch semantics in handlers/API helpers, not services. Services should receive final domain state or explicit final values.
- Use PATCH with `application/merge-patch+json` only when partial update semantics are intended. If an endpoint expects full JSON, document and test it as `application/json`.
- Keep routes, Swag annotations, generated OpenAPI documents, Scalar reference pages, and Bruno requests in sync whenever endpoint methods, content types, status codes, or response shapes change. `make verify` regenerates and validates these contracts; review its generated diff.
- Prefer returning updated domain objects from mutation services when the service already has updated state. Reuse known state instead of reloading the same resource just to build a response.
- Wrap internal errors with `%w`, preserve sentinel errors for `errors.Is`, and translate them into API errors at handler boundaries. Do not compare error strings or expose wrapped internal errors to clients.
- Keep repository SQL explicit and predictable: use context-aware `sqlx` methods, select explicit column lists instead of `SELECT *`, qualify shared columns in joined queries, translate `sql.ErrNoRows` and zero affected rows into sentinel errors, and wrap other database failures with operation context.
- Scope child-resource repository operations through parent ownership. Use joins or `EXISTS` checks against the parent owner instead of yielding another user's data.
- Ownership matters at the persistence boundary. Repository methods that read, update, or delete owned data should accept the owner/user scope when possible and enforce it in SQL.
- Avoid preflight ownership reads before mutations when the repository method already scopes by owner and checks rows affected.
- Make one-time credential consumption and state transitions atomic. Prefer conditional `UPDATE ... RETURNING` operations over separate read-then-write steps.
- Store opaque session and browser-handoff secrets as hashes, keep raw secrets limited to the client cookie or link that needs them, and use constant-time comparisons for security tokens where applicable.
- API and DB timestamps controlled by this app must use `internal/timestamp`: emit RFC 3339 UTC second-precision strings such as `2026-07-05T15:19:23Z`, never expose timezone offsets or fractional seconds in API responses, and never rely on DB `CURRENT_TIMESTAMP` for app-owned timestamps. Use `timestamp.Time`/`*timestamp.Time` for serialized or persisted model, DTO, and service-boundary timestamp values; keep plain `time.Time` for internal clocks, durations, request timing, rate-limit windows, HTTP cache metadata, and other values that are not part of the API/DB timestamp contract. SQLite timestamp columns use `TEXT`; Postgres timestamp columns use `TIMESTAMPTZ(0)`. Date-only domains such as blog publish dates, sitemap `lastmod`, and legal display dates stay date-only.
- Sanitize data at exposure boundaries: put only `Config.Sanitized()` into request context, mark sensitive model fields with `json:"-"`, and prepare account models before returning them so credentials cannot serialize.
- Treat onboarding as frontend/account UX state, not backend route authorization. The canonical onboarding flag is `profiles.onboarded_at`; never infer onboarding from other profile fields, store onboarding truth in request context, or add generic backend onboarding gates to Anchor routes. Keep `requires_onboarding` from `/v1/session` as frontend routing state only.
- Treat middleware order as application behavior. Preserve dependencies such as request correlation before logging, sanitized config before consumers, CSRF before protected handlers, and authentication context before authorization checks.
- Whenever browser code introduces a custom request header, update the CORS allowlist and add a preflight regression test that sends it through `Access-Control-Request-Headers`.
- Client IP resolution must be deployment-explicit: default to generic forwarded headers, never globally trust provider-specific headers for every deployment, and keep all forwarded/provider header strategies gated by trusted proxy CIDRs.
- Keep webhooks defensive: `/webhooks/*` is a reserved server-to-server namespace that bypasses CSRF by convention; never place browser/session/API routes there, verify provider signatures or equivalent authentication before processing, handle duplicate or out-of-order events idempotently when safe, and document intentionally ignored errors with narrow lint comments.
- Keep environment-specific implementation selection in `internal/app/app.go`. Production wires Pushover and email providers with required configuration; development uses explicit local implementations without leaking concrete infrastructure through service APIs.
- Keep migrations and repository SQL compatible with both SQLite and PostgreSQL unless a change explicitly narrows database support.
- Determine migration mutability from deployment reality, not release labels. Once a migration has run against any retained database, never edit, delete, renumber, or fold it into another file; append a permanent forward migration. Preserve embedded Goose migrations during server startup unless the user explicitly changes that architecture.
- Model asynchronous provider acceptance, acknowledgment, expiration, retries, and cancellation as distinct lifecycle events. Verify provider semantics against official documentation and cover the complete lifecycle with fakes or local test servers.
- Do not add DB enum/check constraints for app-owned constants by default; validate user-controlled values at app boundaries.
- Client-facing bad-request errors should be generic enough to avoid leaking parser or internal details; keep detailed wrapped errors internal for logs/debugging.
- Do not log sensitive values. Never log raw tokens, secrets, credentials, auth headers, or arbitrary unsanitized request-derived values. Normalized account and recipient email addresses are the sole intentional PII exception for authentication and email-delivery diagnostics; production log access and retention must reflect that exposure. Dev-only workflow logs must be intentional and must not leak into production behavior; internal IDs may be logged only when needed for diagnostics or audit trails.

### Spin-off Git workflow

- New projects that should receive future boilerplate updates must clone this repository, rename its remote to `boilerplate`, and add the product repository as `origin`. Never copy the files into a new `git init` repository.
- When asked to sync a spin-off, require a clean worktree, fetch `boilerplate/main`, record the original branch and SHA, create a temporary sync branch, and merge with `git merge --no-ff boilerplate/main`. Do not cherry-pick or manually recreate upstream changes.
- Resolve only actual conflicts while preserving product behavior. Prove ancestry with `git merge-base --is-ancestor boilerplate/main HEAD`, review the complete diff, and run `make verify` before fast-forwarding and pushing the original branch and deleting only the temporary local branch.
- Use `--allow-unrelated-histories` only for the first repair of a legacy copied repository so the merge permanently records upstream ancestry.

### Testing methodology

- Start every robust test from a concrete bug hypothesis: an auth bypass, ownership leak, forbidden field persistence, cross-database mismatch, duplicate webhook application, rate-limit bypass, or similar reusable failure mode.
- Test reusable foundation behavior, not coverage for coverage's sake. If no meaningful bug can be named, use a light smoke test or skip the test.
- Avoid robust tests for plain DTO fields, simple getters, thin command wrappers, and framework glue.
- Do not cargo-cult test helpers or fixtures from another package. Read the local package, callers, callees, routes, and migrations first; then shape the test around that boundary's actual invariant.
- Use the smallest test tier that can catch the bug: unit tests for pure logic, `httptest` for HTTP/auth boundaries, migration-backed repository tests for SQL behavior, fake providers for external boundaries, and fixture/golden tests for contract tooling.
- Repository tests should use real migrations by default. Optional Postgres compatibility tests must be gated behind `GOBOILERPLATE_POSTGRES_TEST_DSN` and skipped cleanly by default.
- Every appended migration needs an upgrade test that starts at the immediately previous version with representative data, applies the migration, and proves unrelated data survives.
- External provider tests must use fakes or local test servers only. Do not require live Pushover, Resend, OAuth, network credentials, or production services.
- Robust test sets should cover the meaningful risk shape: success, denial, invalid input, missing/empty values, state transitions or idempotency, sentinel/API error mapping, and at least one regression case for the riskiest known failure mode.
- Assert behavior and durable effects rather than incidental implementation details: authorization outcome, response contract, repository/service inputs, persisted state, wrapped sentinel errors, and absence of leaked secrets.
- Test handoffs should summarize bug hypotheses covered, tests added, bugs found or production behavior changed, verification commands run, and known gaps intentionally deferred. Report baseline verification failures separately from failures introduced by the current change.

## Repo conventions

- Consumers own dependency interfaces. Define interfaces in the package/type that consumes the dependency, not next to the concrete implementation.
- Keep dependency interfaces narrow. Include only the methods the consumer calls.
- Constructors that accept dependencies should accept the consumer-owned interface, not the concrete implementation.
- Concrete implementations remain structs and satisfy interfaces implicitly. Add explicit compile-time assertions only for important cross-package contracts or where breakage would be easy to miss; avoid repetitive assertions for every local fake or trivial helper.
- `internal/app/app.go` is the composition root. It constructs concrete implementations and wires them into interface-accepting constructors.
- Handlers define service interfaces they consume. Middleware defines service interfaces it consumes. Services define narrow interfaces for other services they consume.
- Repositories are the persistence boundary exception: `internal/repository` owns cohesive `*Repository` interfaces, and concrete SQL repositories assert they satisfy them. Services should depend on `repository.*Repository` for database access.
- Avoid broad producer-owned interfaces such as exported "all methods" service contracts unless the package is defining a true infrastructure or provider boundary.
- Mark intentional producer-owned repository or provider contracts with `//consumeriface:ignore` directly above the interface declaration. Do not add package-path or interface-name exceptions to the analyzer.

<!-- ============================================================================ -->
<!-- END CUSTOM RULES. Anchor-maintained content below.                          -->
<!-- ============================================================================ -->

You are working inside **Anchor**, a backend-only Go API. This repo owns Anchor behavior, durable orchestration, and API contracts. Frontend screens, routing, components, and client state live in `Anchor-Frontend`.

## Stack

- **Go 1.27**, standard library `net/http` router.
- **sqlx** with raw SQL. SQLite by default, PostgreSQL through `DB_DRIVER=pgx`.
- **goose** migrations embedded and run on startup.
- **Signed JWT access tokens** (five minutes, ML-DSA-44 by default) and rotating opaque refresh tokens in HttpOnly cookies, anchored to server-side session rows; the API is the token issuer.
- **Problem Details JSON** for API errors.
- **Pushover** for notification delivery, **Resend** for authentication email, and optional Sentry error tracking.
- **OpenTelemetry** traces and metrics over OTLP/HTTP through `internal/telemetry`; logs stay JSON on stdout.
- **OpenAPI 3.1** generated with `swaggo/swag` and presented with Scalar; public API-key docs are served at `/docs/api/*`, and non-production browser/session development docs are served at `/docs/session/*`.

## House Rules

- Use the stdlib router. Do not add Chi, Gin, Echo, or another web framework.
- Keep Handler -> Service -> Repository boundaries clear.
- Keep the identity boundary: only `internal/identity/store` names identity tables (`users`, `sessions`, `superseded_refresh_tokens`, `email_auth_challenges`, `auth_grants`, `auth_identities`); product code reaches identity through interfaces it declares; `internal/identity` never imports service, repository, handler, middleware, or routes packages. `users` holds identity columns only; `LockUserOwning` is the one place product SQL text crosses into identity storage. `depguard` and `internal/identity/boundary_test.go` enforce it.
- API routes live under `/v1/*` and return JSON resources or Problem Details errors.
- New internal JSON keys use lower snake_case unless an external contract requires otherwise.
- API mutations require `X-CSRF-Token`; `/v1/session` returns the current CSRF token.
- Browser auth uses access- and refresh-token cookies backed by a session row. Accept access tokens only from their cookie, never from `Authorization`; recent-auth routes and `GET /v1/session` read the session row. Do not add browser credentials that are not backed by a session row.
- Handlers read the caller only from the request principal; product code depends on its subject alone.
- Do not add backend-rendered product UI, frontend assets, server-rendered product files, or frontend routes.
- The stdlib-served Scalar shell under `/docs/*` is the narrow exception for presenting backend-owned API contracts; `/.well-known/jwks.json` and `/.well-known/oauth-authorization-server` live outside `/v1` because their specifications fix the paths.
- Keep dependencies boring and justified.
- Preserve the independent response-capability, session-cookie, and scoped API-key trust boundaries.
- Never use a live Pushover provider in automated tests.

## Architecture

```text
HTTP request
  -> Handler     (internal/handler)        parse, validate, serialize API responses
  -> Service     (internal/service)        product business logic and transactions
                 (internal/identity)       sign-in, sessions, tokens, credentials
  -> Repository  (internal/repository)     product raw SQL
                 (internal/identity/store) identity raw SQL
  -> Database
```

One process plays three roles: identity (`internal/identity`, a future auth server), the web session (cookies, CSRF, and auth handlers turning identity results into browser responses), and the product API (resource server; sees only the principal). Everything is wired in `internal/app/app.go`; routes are registered in `internal/routes/routes.go`, with identity-owned routes in `registerIdentityRoutes`.

## Adding a Backend Feature

1. Add model types in `internal/model`.
2. Add raw SQL repository methods in `internal/repository` (identity tables: `internal/identity/store`, called only from `internal/identity`).
3. Add service behavior in `internal/service`; reach identity through a narrow interface over `*identity.Service`.
4. Add JSON handler methods in `internal/handler`.
5. Wire dependencies in `internal/app/app.go`.
6. Register `/v1/*` routes in `internal/routes/routes.go`.
7. Add Swag annotations and focused tests.
8. Add a migration if persistent storage changes.

## Recording What Happened

- A choice that is not an error and changes what is sent, when, or what a caller is told is a decision with a registered reason (`internal/vocabulary`), notable or routine. The rules are in `docs/operations.md`, "Decisions".
- A name that is recorded (span, attribute, outcome, log line, decision reason, problem code, metric, wait reason) goes in the tables of `docs/guides/investigating.md` in the same change; `go test ./internal/guidetest` compares them.
- No title, message, rule name, timezone, receipt id or Pushover text in a decision, a line or a span.

## Commands

- `make run` starts the API server.
- `make verify` is the single complete release gate: tests, race detection, coverage, vulnerability scanning, linting, generated API contracts, all shipped binaries, Compose configurations, and the production Docker image.

Use targeted Make targets for fast iteration when useful, but before every commit or handoff run `make verify` and fix all introduced failures. Credential-dependent live provider smoke tests remain separate and require explicit user initiation.

## Where To Look

| Topic | Code |
| --- | --- |
| Routes | `internal/routes/routes.go` |
| Dependency wiring | `internal/app/app.go` |
| Config | `internal/config/config.go`, `.env.example` |
| **Finding out what happened** in a running deployment: a late, missing or repeated notification, a refused or slow request, a loop that stopped | [`docs/guides/investigating.md`](docs/guides/investigating.md); start there, not in the code |
| Decisions (why something happened), and the tests that hold the guide to the code | `internal/vocabulary/`, `internal/decision/`, `internal/guidetest/`, `docs/operations.md` ("Decisions") |
| Logging, tracing, metrics | `docs/operations.md` (the rules), `docs/guides/investigating.md` (every name), `internal/metrics/`, `internal/logger/`, `internal/telemetry/`, `internal/middleware/{logging,trace}.go`, `internal/service/{worker,delivery}_telemetry.go` |
| API helpers | `internal/api/` |
| Identity (sign-in, sessions, refresh, recent auth) | `internal/identity/`, `internal/identity/store/`, `internal/authtoken/`, `internal/oidcverify/` |
| Web session (cookies, CSRF, auth handlers) | `internal/httpcookie/`, `internal/middleware/`, `internal/handler/{auth,account,session}.go`, `internal/model/principal.go` |
| Identity/product boundary | `internal/identity/identity.go` (`accountProducts`), `internal/service/account_hooks.go`, `internal/repository/account.go`, `.golangci.yml` (`depguard`), `internal/identity/boundary_test.go` |
| Anchor automations and notifications | `internal/service/anchor.go`, `internal/repository/anchor.go` |
| Reminders and birthday policies | `internal/service/reminder.go`, `internal/repository/reminder.go` |
| Durable workers | `internal/service/workers.go`, `internal/repository/anchor_delivery.go` |
| Pushover | `internal/pushover/`, `internal/service/pushover_connection.go` |
| Response capabilities | `internal/service/response_token.go`, `internal/handler/notification_response.go` |
| Migrations | `internal/db/migrations/` |

## Existing Backend Surface

The repo includes auth with JWT access tokens and JWKS discovery, account/profile APIs, scoped API keys, Anchor settings,
automations, schedules, notifications, durable delivery workers, Pushover receipts and
callbacks, secure mobile response capabilities, Scalar API reference pages backed by generated OpenAPI, structured
logging with trace ids, OpenTelemetry traces and metrics, health checks, and optional Sentry error tracking.
