# AGENTS.md

<!-- ============================================================================ -->
<!-- YOUR CUSTOM RULES                                                            -->
<!-- This block is yours. Add project-specific rules below.                       -->
<!-- boilerplate updates should not touch this block.                             -->
<!-- Rules in this block take precedence over the defaults below.                 -->
<!-- ============================================================================ -->

## Custom rules

### Documentation contract

- Before editing, match the work to every routing row and read the union of matching documents completely.
- Linked documents are mandatory for their scope; `AGENTS.md` wins conflicts, which must be reconciled in the same change.
- Update this manifest when adding or renaming a subsystem or guide.
- Regenerate and review OpenAPI files through repository tooling; never edit them manually.

### Documentation routing

| Work involving | Required reading |
| --- | --- |
| Understanding or specializing the boilerplate, inventorying capabilities, or removing/replacing subsystems | [`docs/introduction.md`](docs/introduction.md), [`docs/capabilities.md`](docs/capabilities.md), [`docs/philosophy.md`](docs/philosophy.md) |
| Backend architecture, the identity/product boundary, handlers, services, repositories, API contracts, validation, contexts, timestamps, migrations, or dependency interfaces | [`docs/architecture.md`](docs/architecture.md) |
| Local setup, configuration, environment variables, secrets, or provider wiring | [`docs/installation.md`](docs/installation.md), [`docs/configuration.md`](docs/configuration.md), [`docs/features/security.md`](docs/features/security.md) |
| Authentication, OAuth, email codes, passwords, onboarding, sessions, access or refresh tokens, signing keys, principals, or recent auth | [`docs/features/authentication.md`](docs/features/authentication.md), [`docs/features/sessions.md`](docs/features/sessions.md), [`docs/features/security.md`](docs/features/security.md) |
| Cookies, CSRF, CORS, middleware, client IPs, rate limits, or webhooks | [`docs/features/security.md`](docs/features/security.md) |
| API credentials or machine authorization | [`docs/features/api-credentials.md`](docs/features/api-credentials.md), [`docs/features/security.md`](docs/features/security.md) |
| Billing, subscriptions, entitlements, Checkout, Portal, or Stripe webhooks | [`docs/features/subscriptions.md`](docs/features/subscriptions.md), [`docs/guides/stripe.md`](docs/guides/stripe.md), [`docs/features/security.md`](docs/features/security.md) |
| Transactional email or newsletters | [`docs/features/email-system.md`](docs/features/email-system.md), [`docs/features/security.md`](docs/features/security.md) |
| Object storage, avatars, uploads, downloads, or SeaweedFS | [`docs/features/storage.md`](docs/features/storage.md), [`docs/guides/seaweedfs.md`](docs/guides/seaweedfs.md), [`docs/features/security.md`](docs/features/security.md) |
| Markdown content, documentation APIs, legal content, or SEO | [`docs/features/markdown-content.md`](docs/features/markdown-content.md), [`docs/features/legal-pages.md`](docs/features/legal-pages.md), [`docs/features/seo.md`](docs/features/seo.md) |
| Logging, observability, decisions, metrics, Sentry, redaction, or operational PII | [`docs/features/logging.md`](docs/features/logging.md), [`docs/guides/investigating.md`](docs/guides/investigating.md), [`docs/features/security.md`](docs/features/security.md) |
| Finding out what happened in a running deployment: a refused or slow request, a sign-in, an e-mail, a webhook, the cleanup | [`docs/guides/investigating.md`](docs/guides/investigating.md); start there, not in the code |
| SQLite, PostgreSQL, repository SQL, or database migrations | [`docs/architecture.md`](docs/architecture.md), [`docs/guides/postgresql.md`](docs/guides/postgresql.md) |
| Deployment, containers, proxies, cleanup, runtime dependencies, or timezones | [`docs/guides/deployment.md`](docs/guides/deployment.md), [`docs/configuration.md`](docs/configuration.md), [`docs/features/security.md`](docs/features/security.md) |
| Creating a spin-off or synchronizing boilerplate changes into one | [`docs/guides/updating.md`](docs/guides/updating.md) |
| Tests, fixtures, provider fakes, migration verification, or coverage decisions | [`docs/test-coverage-audit.md`](docs/test-coverage-audit.md) |
| OpenAPI generation, Scalar API reference pages, or documentation routes | [`docs/guides/api-reference.md`](docs/guides/api-reference.md), [`docs/features/security.md`](docs/features/security.md) |

### Always-on project rules

- Before schema or API work, define the product glossary, user scenarios, and route access matrix across session, API-key, capability-token, and webhook trust; persist no speculative resources, states, enums, or policy without a concrete product or operational need.
- Keep routes, Swag annotations, generated OpenAPI documents, Scalar reference pages, and Bruno synchronized.
- Before every commit or handoff, run `make verify`, review generated diffs, and fix introduced failures.
- A name that is recorded (span, attribute, decision reason, problem code, metric, wait reason) goes in the tables of `docs/guides/investigating.md` in the same change; a test compares them.
- Never log or expose raw tokens, secrets, credentials, authorization headers, provider secrets, or arbitrary unsanitized request values.

<!-- ============================================================================ -->
<!-- END CUSTOM RULES. boilerplate-maintained content below.                      -->
<!-- ============================================================================ -->

You are working inside **boilerplate**, a backend-only Go API boilerplate. This repo owns backend behavior and API contracts. Frontend screens, routing, components, and client state live outside this repo.

## Stack

- **Go 1.27**, standard library `net/http` router.
- **sqlx** with raw SQL. SQLite by default, PostgreSQL through `DB_DRIVER=pgx`.
- **goose** migrations embedded and run on startup.
- **Signed JWT access tokens** (five minutes, ML-DSA-44 by default) and rotating opaque refresh tokens in HttpOnly cookies, anchored to server-side session rows; the API is the token issuer.
- **Problem Details JSON** for API errors.
- **Stripe** for billing, **Resend** for email, S3-compatible storage, and optional Sentry error tracking.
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
- Billing is Stripe-only. Do not reintroduce payment-provider abstractions for removed providers.
- Do not add backend-rendered product UI, frontend assets, server-rendered product files, or frontend routes.
- The stdlib-served Scalar shell under `/docs/*` is the narrow exception for presenting backend-owned API contracts; `/.well-known/jwks.json` and `/.well-known/oauth-authorization-server` live outside `/v1` because their specifications fix the paths.
- Keep dependencies boring and justified.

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
| Logging, tracing, metrics | `internal/logger/`, `internal/telemetry/`, `internal/metrics/`, `internal/middleware/logging.go` |
| Decisions, and the tests that hold the guide to the code | `internal/decision/`, `internal/guidetest/` |
| API helpers | `internal/api/` |
| Identity (sign-in, sessions, refresh, recent auth) | `internal/identity/`, `internal/identity/store/`, `internal/authtoken/`, `internal/oidcverify/` |
| Web session (cookies, CSRF, auth handlers) | `internal/httpcookie/`, `internal/middleware/`, `internal/handler/{auth,account,session}.go`, `internal/model/principal.go` |
| Identity/product boundary | `internal/identity/identity.go` (`accountProducts`), `internal/service/account_hooks.go`, `internal/repository/account.go` (`AccountLocker`), `.golangci.yml` (`depguard`), `internal/identity/boundary_test.go` |
| Billing | `internal/service/payment/stripe.go`, `internal/service/subscription.go` |
| Content APIs | `internal/service/{blog,docs,legal}.go`, `internal/handler/content.go` |
| Storage | `internal/storage/`, `internal/service/file.go` |
| Migrations | `internal/db/migrations/` |

## Existing Backend Surface

The repo currently includes auth with JWT access tokens and JWKS discovery, account/profile APIs, subscription billing, goals APIs, content APIs for blog/docs/legal markdown, newsletter signup, SEO endpoints, file uploads, Scalar API reference pages backed by generated OpenAPI, structured logging with trace ids, OpenTelemetry traces and metrics, and optional Sentry error tracking.
