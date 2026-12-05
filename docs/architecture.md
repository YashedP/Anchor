---
title: "Architecture"
description: "Backend architecture and layering"
order: 4
---

# Architecture

Boilerplate keeps ownership explicit: handlers own HTTP contracts, services own workflows, repositories own SQL, and models own shared domain state.

## Request And Service Boundaries

- Handlers parse input, normalize values, validate DTOs, call services, and serialize responses.
- Use shared `api.Handle`, `api.DecodeJSON`, `api.ParseQuery`, `api.MergePatch`, `api.Validate`, `api.WriteJSON`, `api.WriteNoContent`, and Problem Details instead of endpoint-specific infrastructure.
- Normalize before validation and use the same value for persistence, authentication, and queries.
- Define DTO validation with tags and optional `Validate() error` methods; expose safe JSON or query field names and messages.
- Handlers own request DTOs; `internal/model` owns reusable public resources colocated with their domain; services own non-serialized workflow types; avoid catch-all response files unless genuinely cross-domain.
- For RFC 7396, use `api.MergePatch[T, V](r, current)`, where `T` is the resource and `V` constrains allowed request fields; validate `V` and pass final state to services.
- Use PATCH with `application/merge-patch+json` only for partial updates; document and test full JSON endpoints as `application/json`.
- Keep routes, Swagger annotations, generated OpenAPI, and Bruno synchronized through repository tooling; review generated diffs and never edit them manually.
- Wrap errors with `%w`, preserve sentinels for `errors.Is`, translate them at handler boundaries, and never compare error strings or expose internals.
- Services resolve defaults, cross-field normalization, complete final state, workflows, and invariants before persistence; clients may omit values they do not intend to override.
- Return known updated domain state instead of reloading it only to build a response.
- Read the caller only from the request principal (`ctxkeys.Principal`); product handlers and services depend on its subject alone, while credential kind, session ID, and scopes stay in auth code.
- Model provider acceptance, acknowledgment, expiration, retry, and cancellation separately; verify official semantics and test with fakes or local servers.

## Identity And Product Boundary

- Identity owns credentials, `users.email`, OAuth identities, sessions, email challenges, auth grants, API keys, signing keys, and the principal: `AuthService`, `APIKeyService`, `authtoken`, `oidcverify`, auth middleware, and the auth, session, and account-security handlers.
- Product owns profiles, subscriptions and entitlements, goals, files, and content; its handlers and services take only the principal's subject as an owner ID.
- `UserService` owns account lifecycle (onboarding and deletion); every credential change, including password change, lives in `AuthService`.
- Route trust (session-only, recent-auth, API-key actions) lives in `internal/routes` and middleware, never in product code.

Deliberate couplings, the map for extracting an auth service:

- **Provisioning**: email-code and OAuth sign-up insert the user, an empty profile, and a free subscription in one auth transaction, so every account has product rows. A split needs product-side provisioning on first sight of a subject.
- **Session contract**: `GET /v1/session` and the password, email-code, and reset sign-in responses return user, profile, subscription, and entitlements; `GET /v1/me` does the same for API keys. A split needs a composing endpoint.
- **Display names**: auth emails (email change, OAuth connect and disconnect) read `profiles.name` for the greeting, falling back to `User`.
- **Checkout email**: checkout reads `users.email` for the Stripe customer; access tokens carry no email claim.
- **Deletion**: account deletion is product-led. `DeleteAccountIfAllowed` blocks on billing state, queues file cleanup, and deletes the user row, cascading identity rows and sessions.
- **Onboarding**: `POST /v1/auth/onboarding` sets `users.onboarded_at` and `profiles.name` together; the path is contract, the code is account-owned.

## Persistence And Composition

- Use context-aware `sqlx`, explicit columns, qualified shared columns in joins, `sql.ErrNoRows` and zero-row sentinel translations, and wrapped operational errors.
- Pass owner scope into repository operations and enforce it in SQL, including child resources through joins or `EXISTS`; avoid preflight reads when a scoped mutation can inspect affected rows.
- Make one-time consumption and transitions atomic, preferably with conditional `UPDATE ... RETURNING`.
- Do not add enum or check constraints for app-owned constants by default; validate them at application boundaries.
- Keep SQL and migrations compatible with SQLite and PostgreSQL unless support is explicitly narrowed.
- Propagate request `context.Context` through handlers, services, repositories, providers, storage, database calls, and logs; never replace it with `context.Background()`.
- `internal/app/app.go` is the composition root for concrete dependencies and environment-specific implementations.
- Production wires real providers and required configuration; development wires explicit development or disabled implementations without leaking infrastructure into service APIs.

## Dependency Interfaces

- Consumers define narrow interfaces containing only methods they call, and constructors accept those interfaces while concrete implementations remain structs.
- Handlers and middleware define consumed service interfaces; services define interfaces for consumed services.
- Repositories are the exception: `internal/repository` owns cohesive `*Repository` interfaces, concrete SQL repositories assert them, and services depend on them.
- Use compile-time assertions only for important cross-package contracts; avoid broad producer interfaces and assertions for every fake.
- Put `//consumeriface:ignore` directly above intentional producer-owned repository, storage, or provider contracts; never add analyzer exceptions by path or name.

## Time And Migrations

- Use `internal/timestamp` for app-controlled API and database timestamps, emitting RFC 3339 UTC at second precision without offsets or fractions.
- Use `timestamp.Time` or `*timestamp.Time` for serialized, persisted, DTO, and service-boundary values; use plain `time.Time` for internal clocks, durations, request timing, rate limits, and HTTP metadata.
- Supply app-owned timestamps instead of database `CURRENT_TIMESTAMP`; use SQLite `TEXT`, PostgreSQL `TIMESTAMPTZ(0)`, and preserve date-only domains such as publish dates, sitemap `lastmod`, and legal display dates.
- Deployment history, not release labels, determines migration immutability; once a migration reaches any retained database, never edit, delete, renumber, or fold it, and append a forward migration instead.
- Preserve embedded Goose startup migrations unless the architecture is explicitly changed.

## Adding Product Behavior

Define terminology, scenarios, and trust boundaries; then add the domain, persistence, service invariants, smallest coherent API, and focused risk tests.
