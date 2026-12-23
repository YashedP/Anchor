# Test Coverage Audit

## Purpose

Protect reusable behavior without mirroring implementation details.

## What Deserves Strong Tests

Use robust tests where regressions would affect most derived products:

- browser authentication and account safety
- CSRF, CORS, cookies, rate limits, and request security boundaries
- API-key authorization and machine access limits
- billing state, entitlements, and provider event handling
- ownership checks for user-owned data
- database transactions, uniqueness, and one-time token consumption
- storage ownership and file safety
- public API response and error contracts

## What Should Stay Light

Keep plain DTOs, getters, thin commands, framework glue, behavior-free SDK adapters, and downstream product behavior to smoke tests or no test.

## Method

- Start from a named bug hypothesis such as takeover, ownership leak, forbidden persistence, cross-database mismatch, duplicate events, rate-limit bypass, unsafe cookies, invalid transitions, or contract drift.
- If no meaningful reusable failure can be named, use a smoke test or skip it.
- Do not copy helpers or fixtures from another package before reading the package, callers, callees, routes, and migrations.
- Use the smallest effective tier: unit tests for pure logic, `httptest` for HTTP and auth, migration-backed repository tests for SQL, fakes or local servers for providers, and fixtures or goldens for contract tooling.
- Where relevant, cover success, denial, invalid, missing, and empty input, transitions, idempotency, sentinel and API mapping, and the highest-risk regression.
- Assert authorization, contracts, dependency inputs, persisted state, wrapped sentinels, and absence of leaked secrets rather than implementation details.

## Databases And Migrations

- Use real migrations for repository tests; gate optional PostgreSQL coverage behind `GOBOILERPLATE_POSTGRES_TEST_DSN` and skip cleanly without it.
- For each appended migration, upgrade representative data from the immediately previous version and prove unrelated data survives.
- `internal/identity/boundary_test.go` checks table ownership: product tables come from the migrations, identity tables from its list, so add a new identity-owned table there.
- Use fakes or local servers for Stripe, email, storage, and other providers; normal tests must not require live services, external network access, or credentials.
- Read what code logged with `internal/logger/logtest`, not with a buffer of the test's own.
- Test telemetry with OpenTelemetry's in-memory span exporter and manual metric reader, never a real collector. Assert the log fields, the route label, the absence of secrets in span attributes, that requests succeed when the endpoint is unreachable, and that a malformed endpoint turns export off with one JSON warning.

## Handoff Evidence

Report hypotheses, tests, discovered behavior changes, verification results, intentional gaps, and baseline failures separately from introduced failures.

## Priority

Prioritize request security, public contracts, workflows, persistence, then providers; test generated contracts enough to prevent silent drift.
