# AGENTS.md

<!-- ============================================================================ -->
<!-- YOUR CUSTOM RULES                                                            -->
<!-- This block is yours. Add project-specific rules below.                       -->
<!-- boilerplate updates should not touch this block.                             -->
<!-- Rules in this block take precedence over the defaults below.                 -->
<!-- ============================================================================ -->

## Custom rules

// TODO: Before merging into main, we have to define all of our custom rules and codebase patterns that we declared in this merge
## Repo conventions

- Consumers own dependency interfaces. Define interfaces in the package/type that consumes the dependency, not next to the concrete implementation.
- Keep dependency interfaces narrow. Include only the methods the consumer calls.
- Constructors that accept dependencies should accept the consumer-owned interface, not the concrete implementation.
- Concrete implementations remain structs and satisfy interfaces implicitly. Do not add explicit implementation plumbing unless it is useful as a compile-time assertion.
- `internal/app/app.go` is the composition root. It constructs concrete implementations and wires them into interface-accepting constructors.
- Handlers define service interfaces they consume. Middleware defines service interfaces it consumes. Services define narrow interfaces for other services they consume.
- Repositories are the persistence boundary exception: `internal/repository` owns cohesive `*Repository` interfaces, and concrete SQL repositories assert they satisfy them. Services should depend on `repository.*Repository` for database access.
- Avoid broad producer-owned interfaces such as exported "all methods" service contracts unless the package is defining a true infrastructure or provider boundary, such as repositories or `payment.Provider`.
- Mark intentional producer-owned repository, storage, or provider contracts with `//consumeriface:ignore` directly above the interface declaration. Do not add package-path or interface-name exceptions to the analyzer.
- Do not log sensitive values. Never log raw tokens, secrets, credentials, auth headers, or unsanitized request-derived values. Internal IDs may be logged only when needed for diagnostics or audit trails.

<!-- ============================================================================ -->
<!-- END CUSTOM RULES. boilerplate-maintained content below.                      -->
<!-- ============================================================================ -->

You are working inside **boilerplate**, a backend-only Go API boilerplate. This repo owns backend behavior and API contracts. Frontend screens, routing, components, and client state live outside this repo.

## Stack

- **Go 1.25**, standard library `net/http` router.
- **sqlx** with raw SQL. SQLite by default, PostgreSQL through `DB_DRIVER=pgx`.
- **goose** migrations embedded and run on startup.
- **Server-side opaque sessions** stored in the database and sent as `session_id` HttpOnly cookies.
- **Problem Details JSON** for API errors.
- **Stripe** for billing, **Resend** for email, S3-compatible storage, optional Sentry and analytics.
- **Swagger 2.0** generated with `swaggo/swag` and served at `/docs/*`.

## House Rules

- Use the stdlib router. Do not add Chi, Gin, Echo, or another web framework.
- Keep Handler -> Service -> Repository boundaries clear.
- API routes live under `/api/v1/*` and return JSON resources or Problem Details errors.
- New internal JSON keys use lower snake_case unless an external contract requires otherwise.
- API mutations require `X-CSRF-Token`; `/api/v1/session` returns the current CSRF token.
- Browser auth uses `session_id` cookies only. Do not reintroduce stateless browser token sessions.
- Billing is Stripe-only. Do not reintroduce payment-provider abstractions for removed providers.
- Do not add backend-rendered UI, frontend assets, server-rendered files, or frontend routes.
- Keep dependencies boring and justified.

## Architecture

```text
HTTP request
  -> Handler     (internal/handler)     parse, validate, serialize API responses
  -> Service     (internal/service)     business logic and transactions
  -> Repository  (internal/repository)  raw SQL data access
  -> Database
```

Everything is wired in `internal/app/app.go`; routes are registered in `internal/routes/routes.go`.

## Adding a Backend Feature

1. Add model types in `internal/model`.
2. Add raw SQL repository methods in `internal/repository`.
3. Add service behavior in `internal/service`.
4. Add JSON handler methods in `internal/handler`.
5. Wire dependencies in `internal/app/app.go`.
6. Register `/api/v1/*` routes in `internal/routes/routes.go`.
7. Add Swagger annotations and focused tests.
8. Add a migration if persistent storage changes.

## Commands

- `make run` starts the API server.
- `make test` runs tests.
- `make build` builds the server.
- `make docs` regenerates Swagger docs.
- `make lint` runs golangci-lint.
Run `make test`, `make build`, `make docs`, and `make lint` before handing off code changes.

## Where To Look

| Topic | Code |
| --- | --- |
| Routes | `internal/routes/routes.go` |
| Dependency wiring | `internal/app/app.go` |
| Config | `internal/config/config.go`, `.env.example` |
| API helpers | `internal/api/` |
| Auth/session/CSRF | `internal/service/auth.go`, `internal/repository/session.go`, `internal/middleware/` |
| Billing | `internal/service/payment/stripe.go`, `internal/service/subscription.go` |
| Content APIs | `internal/service/{blog,docs,legal}.go`, `internal/handler/content.go` |
| Storage | `internal/storage/`, `internal/service/file.go` |
| Migrations | `internal/db/migrations/` |

## Existing Backend Surface

The repo currently includes auth, account/profile APIs, subscription billing, goals APIs, content APIs for blog/docs/legal markdown, newsletter signup, SEO endpoints, file uploads, Swagger docs, structured logging, and optional analytics/error tracking.
