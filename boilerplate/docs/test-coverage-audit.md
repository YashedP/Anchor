# Test Coverage Audit

## Purpose

This document maps each Go package to a clear test investment decision for the boilerplate.

`Yes` means the package should have robust tests in the boilerplate because it protects reusable behavior, security boundaries, data integrity, public API contracts, or tooling guarantees that future products inherit.

`No` means the package should not receive broad boilerplate-level test coverage. Keep coverage to build checks, small smoke tests, or downstream product-specific tests.

## Current Test Footprint

The current focused test coverage is concentrated around the API credentials work:

- `internal/handler/api_key_test.go`
- `internal/middleware/api_key_auth_test.go`
- `internal/repository/api_key_test.go`
- `internal/service/api_key_test.go`

That coverage is valuable and should stay. The broader codebase still needs an intentional package-by-package coverage plan so future agents do not add tests everywhere without a reason.

## Package Map

| Package | Robust tests? | Reason | Agent action |
| --- | --- | --- | --- |
| `cmd/consumeriface` | No | Thin CLI wrapper over internal tooling. Robust behavior belongs in `internal/tools/consumeriface`. | Keep covered by `go test ./...` build/package checks. Do not add broad command tests unless CLI flags become complex. |
| `cmd/openapicontract` | No | Thin CLI wrapper over internal tooling. The contract logic should be tested below the command boundary. | Keep command coverage minimal. Add robust fixture tests in `internal/tools/openapicontract` instead. |
| `cmd/server` | No | Bootstrapping entrypoint. Most behavior is delegated to config, app wiring, routes, services, and middleware. | Rely on build checks. Add only a narrow startup smoke test if server boot behavior becomes easy to isolate without real external dependencies. |
| `internal/api` | Yes | Central HTTP request/response helpers affect every handler. Bugs here can weaken validation, merge-patch behavior, error shape, or query parsing across the product. | Add table tests for JSON decode failures, unknown fields, validation errors, merge-patch semantics, Problem Details output, query pagination/defaults, and response helpers. |
| `internal/app` | No | Application wiring is integration-heavy and touches config, DB, storage, routes, middleware, and services. Robust unit tests here would be brittle and duplicate lower-level tests. | Avoid broad tests. Consider one smoke test only if dependencies can be injected cleanly and cheaply. |
| `internal/clientip` | Yes | Client IP detection affects rate limiting, audit metadata, auth failure throttling, and trust boundaries behind proxies. | Add tests for trusted proxy behavior, `X-Forwarded-For`, `X-Real-IP`, malformed IPs, multiple hops, direct remote address fallback, and IPv4/IPv6 cases. |
| `internal/config` | Yes | Config controls production safety, secrets, defaults, provider wiring, and sanitized output. Regressions can leak secrets or boot with unsafe defaults. | Add tests for env parsing, defaults, required production settings, base64 secret validation, URL parsing, rate-limit defaults, provider toggles, and `Sanitized()` redaction. |
| `internal/ctxkeys` | No | Low-risk typed context key helpers with little behavior. Over-testing would add noise. | Do not add robust tests. Rely on callers' tests to prove context behavior where it matters. |
| `internal/db` | Yes | DSN normalization, migration dialects, and connection setup are deployment-critical. SQLite/Postgres differences are easy to break. | Add tests for DSN normalization, dialect detection, migration loading/order, idempotent migration behavior, and SQLite/Postgres-compatible SQL assumptions where feasible. |
| `internal/handler` | Yes | Handlers define public API contracts, auth requirements, ownership boundaries, and response shapes. This is one of the highest-value test areas. | Add robust tests for auth/account/security handlers, API-key management, `/me`, goals, billing subscription, checkout/portal protection, webhooks, validation failures, response bodies, and ownership scoping. Keep static/content handlers light. |
| `internal/httpcookie` | Yes | Session and CSRF cookie behavior is a security contract. Small flag regressions can create real exposure. | Add tests for cookie names, prefixes, domain behavior, `Secure`, `HttpOnly`, `SameSite`, expiration, clearing semantics, and environment-specific settings. |
| `internal/logger` | No | Logging setup is mostly adapter/wiring code. The exact output should not become a brittle boilerplate contract unless the project commits to structured log schema guarantees. | Keep smoke-only. Add tests only if request IDs or security audit fields become contractual. |
| `internal/markdown` | Yes | Markdown/content parsing can affect docs, legal pages, help content, and rendered static content inherited by products. | Add fixture tests for frontmatter parsing, invalid frontmatter, date handling, slug behavior, ordering, empty content, and unsafe or malformed markdown inputs. |
| `internal/middleware` | Yes | Middleware owns the most sensitive request boundary: session auth, API-key auth, CSRF, CORS, security headers, request IDs, logging, and rate-limit integration. | Maintain robust table tests for auth ordering, CSRF bypass only after verified API-key auth, session-only route rejection, CORS/security headers, onboarding gates, recent-auth gates, duplicate headers, and limiter behavior. |
| `internal/model` | Yes | Most structs are data containers, but model methods/constants encode authorization, entitlement, token, and status behavior. | Add robust tests only for behavior: API action grants, subscription entitlement/status helpers, token/session validity helpers, login-attempt lockout helpers, and status constants. Do not test plain DTO fields. |
| `internal/ratelimit` | Yes | Rate limiting protects auth and API-key abuse surfaces. Incorrect behavior can either block valid users or allow brute force. | Add tests for allow/deny behavior, reset windows, retry-after values, key isolation, cleanup, zero/invalid limits, and concurrency with `-race` when practical. |
| `internal/repository` | Yes | Repositories enforce SQL-level ownership, uniqueness, soft deletion, token/session validity, provider idempotency, and stale metadata updates. | Add DB-backed tests for user/account/session/token/goals/subscription/api-key repositories, ownership filters, transaction behavior, unique constraints, soft deletes, stale update intervals, and provider event idempotency. |
| `internal/routes` | Yes | Route registration is an authorization contract. A wrong middleware chain can accidentally expose session-only endpoints to API keys or skip CSRF. | Add route-policy table tests mirroring registered routes: public, session-only, API-key-capable, recent-auth-required, CSRF-required, webhook-exempt, and Swagger/doc route behavior. |
| `internal/service` | Yes | Services hold business rules for auth, users, goals, subscriptions, API keys, files, profiles, and cross-repository flows. | Add robust tests for auth flows, password reset/verification, recent auth, user updates/deletion, subscription state decisions, goal ownership/status changes, API-key verification, file ownership, and error mapping. Keep pass-through methods light. |
| `internal/service/email` | No | Email provider adapters and templates are useful but not worth broad robust tests in a boilerplate unless exact copy/layout is product-critical. Live provider behavior should not be tested here. | Add only lightweight template/render smoke tests and fake-provider tests for caller behavior. Do not test Resend over the network. |
| `internal/service/payment` | Yes | Billing/payment code affects money, entitlements, webhook correctness, and provider state reconciliation. It should be robust without live network calls. | Add tests for disabled provider behavior, provider registry selection, Stripe price mapping, checkout/portal request validation, webhook signature/error mapping via fakes, subscription event application, and idempotency. |
| `internal/storage` | Yes | Storage handles user files and external object-store behavior. Mistakes can expose or lose user data. | Add tests with fake clients for key generation, path traversal rejection, content type handling, size handling, upload/delete error mapping, public URL behavior, and no live S3 dependency. |
| `internal/tools/consumeriface` | Yes | Static analysis tooling can silently produce wrong generated interfaces or break CI. It is deterministic and well-suited for fixture tests. | Add analyzer/golden tests with positive and negative fixtures, embedded interfaces, ignored files, generics if supported, and stable output checks. |
| `internal/tools/openapicontract` | Yes | This protects generated OpenAPI and Bruno contracts from drifting away from routes and auth policy. | Add fixture tests for security scheme normalization, route/security mismatch detection, Bruno request/env validation, bearer/session/CSRF combinations, and useful failure messages. |
| `internal/validation` | Yes | Validation behavior gates every public API request. Broken field validation turns into bad user-facing contracts or security gaps. | Add table tests for custom validators, required fields, enum/access-group validation, URL/email/password rules, nested structs, field-name mapping, and error message consistency. |

## Highest Priority Work

1. `internal/middleware`, `internal/routes`, `internal/httpcookie`, `internal/clientip`, `internal/config`
   - These packages define the request security boundary.

2. `internal/api`, `internal/validation`, `internal/handler`
   - These packages define public API contracts and user-facing error behavior.

3. `internal/repository`, `internal/service`, `internal/model`, `internal/ratelimit`
   - These packages define business rules, ownership, persistence correctness, and abuse controls.

4. `internal/service/payment`, `internal/storage`
   - These packages touch money and user data. Use fakes, not live external services.

5. `internal/tools/openapicontract`, `internal/tools/consumeriface`
   - These packages protect generated artifacts and CI quality gates.

## What To Avoid

- Do not add robust tests to every plain struct or simple getter.
- Do not test command wrappers when the internal package has the real behavior.
- Do not add brittle app boot tests that require real external services.
- Do not add live network tests for Stripe, Resend, or S3.
- Do not preserve tests in the boilerplate just because they were useful during one product's implementation. Keep tests only when they protect reusable boilerplate behavior.

## Suggested Agent Backlog

1. Add security-boundary tests for `internal/middleware`, `internal/routes`, `internal/httpcookie`, and `internal/clientip`.
2. Add API contract tests for `internal/api`, `internal/validation`, and high-risk `internal/handler` endpoints.
3. Add DB-backed repository tests for auth, users, sessions, tokens, goals, subscriptions, and API keys.
4. Add service tests for auth, API keys, subscriptions, goals, users, and files.
5. Add payment and storage tests using fake provider/client implementations.
6. Add fixture/golden tests for `internal/tools/openapicontract` and `internal/tools/consumeriface`.

## Final Rule

Keep robust tests in the boilerplate only where a regression would be inherited by most products built from it. For product-specific behavior, add tests in the downstream product instead.
