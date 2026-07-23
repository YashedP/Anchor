---
title: "PR #3 Blocking Review Findings"
description: "Living checklist for final-review P0 and P1 findings"
order: 3
---

# PR #3 Blocking Review Findings

This is the living checklist for every P0/P1 finding from the final review of
PR #3. Keep an item unchecked until its production behavior, regression tests,
public contracts, and relevant cross-layer effects have all been verified.

## Review State

- Original review head: `0be6cf8dbd830c12360fa019f215d9ca75dfeb2b`
- Original merge base: `a3e5ff03a7358dc54597b5378868c1398edf94f9`
- Last audited branch: `fix/publish-compose-development-port` (based on `yash_work`)
- Last audited baseline: `yash_work` at `6e7180f7`
- Last audited: 2026-07-23
- Progress: **18 of 19 resolved**

Checkbox rules:

- `[ ]` means open or only partially addressed.
- `[x]` means the triggering scenario is closed in production code, a focused
  regression test exists, affected contracts are synchronized, and relevant
  verification passes.
- Add a dated entry to the resolution log whenever a box changes.

## Authentication And HTTP Security

### [x] P0 — Replace requester-approved magic links with scanner-safe authentication

**Original failure:** An attacker could request a magic link for a victim and
retain the initiating-browser secret. A victim click or email scanner GET then
approved the attacker's browser, which could complete sign-in or recent auth.

**Resolved state:** Sign-in and recent auth now use emailed codes verified by
POST. Verification requires both the code and an HttpOnly secret held by the
initiating browser; recent-auth challenges are additionally bound to the user
and session. The old magic-link, login-attempt, and approval-GET routes and
models were removed.

**Evidence:**

- [`internal/service/auth.go`](../internal/service/auth.go)
- [`internal/repository/auth.go`](../internal/repository/auth.go)
- [`internal/repository/email_auth_challenge.go`](../internal/repository/email_auth_challenge.go)
- [`internal/repository/email_auth_challenge_test.go`](../internal/repository/email_auth_challenge_test.go)
- [`internal/routes/routes.go`](../internal/routes/routes.go)
- [`internal/routes/routes_test.go`](../internal/routes/routes_test.go)
- [`auth/start-email-challenge.bru`](../../bruno/auth/start-email-challenge.bru)
- [`auth/verify-email-challenge.bru`](../../bruno/auth/verify-email-challenge.bru)

**Regression coverage:** Wrong-browser rejection, wrong-code exhaustion,
single-use consumption, concurrent completion, account provisioning rollback,
current email-owner resolution, and recent-auth user/session binding.

### [x] P1 — Make password-reset links scanner resistant

**Resolved state:** Password recovery now emails a code without a URL.
Verification is an explicit POST requiring the challenge ID, code, and an
HttpOnly secret held by the initiating browser. Only successful verification
creates the browser-bound reset grant, so a mailbox scanner cannot consume the
credential.

**Evidence:** [`internal/handler/auth.go`](../internal/handler/auth.go),
[`internal/service/auth.go`](../internal/service/auth.go), and
[`internal/repository/auth.go`](../internal/repository/auth.go).

**Regression coverage:** Wrong-browser rejection, wrong-code exhaustion,
single-use challenge and grant consumption, unknown/passwordless account
indistinguishability, and transactional grant creation.

### [x] P1 — Invalidate old-address credentials when email changes

**Resolved state:** Completing an email-change challenge promotes the pending
address and atomically invalidates password-reset grants and every user-bound
email challenge while holding the user lock. Challenge creation and consumption
share the same user-first lock order, preventing a former-address proof from
being created or consumed after promotion wins the race.

**Evidence:** [`internal/repository/auth.go`](../internal/repository/auth.go) and
[`internal/repository/email_auth_challenge.go`](../internal/repository/email_auth_challenge.go).

**Regression coverage:** Tests seed reset, sign-in, and recent-auth challenges
plus an already-created reset grant, complete the email change, and prove none
can be consumed afterward while established sessions remain. PostgreSQL
coverage verifies email promotion wins safely against concurrent consumers.

### [x] P1 — Make auth rate-limit identity decoding match handler decoding

**Current failure:** The rate limiter recognizes only the exact JSON key
`"email"`, while Go's handler decoder accepts case-insensitive field aliases and
later duplicates. A decoy `email` followed by a victim `Email` can charge one
identity bucket while authenticating another.

**Evidence:** [`internal/middleware/ratelimit.go`](../internal/middleware/ratelimit.go).

**Done when:** Limiter and handler use identical JSON semantics, or aliases and
duplicates are rejected consistently. A mixed-case duplicate-key test proves
the victim identity cannot be attempted outside its bucket.

### [x] P1 — Prevent caching of authenticated responses and portal URLs

**Current failure:** `GET /api/v1/billing/portal` creates and returns a
user-bound Stripe portal URL without `Cache-Control: private, no-store` or an
appropriate `Vary` policy. Other authenticated GET responses containing
account, session, API-key, subscription, and goal data have the same gap.

**Evidence:** [`internal/handler/billing.go`](../internal/handler/billing.go) and
[`internal/handler/session.go`](../internal/handler/session.go), which already
contains the desired policy for the session bootstrap response.

**Done when:** Portal creation is a session-and-CSRF-protected POST, or otherwise
has equivalent safe semantics, and a common authenticated-response cache policy
covers every private representation. Route tests assert the policy.

### [x] P1 — Propagate durable logout failures

**Resolved state:** Logout treats an already-missing session as idempotent
success, but propagates every other deletion failure through the shared API
error handler. The browser cookie is cleared only after durable deletion or an
already-absent session, so infrastructure failures return a sanitized `500`
without reporting successful revocation.

**Evidence:** [`internal/handler/auth.go`](../internal/handler/auth.go),
[`internal/handler/contract_test.go`](../internal/handler/contract_test.go), and
[`internal/service/auth_business_test.go`](../internal/service/auth_business_test.go).

**Regression coverage:** Service tests prove repository failures remain
identifiable through the service boundary. Handler contract tests prove they
produce `500 internal_error`, do not clear the cookie, and do not expose the
underlying error; success and `ErrSessionNotFound` retain their `204` behavior.

### [x] P1 — Remove request-derived display names from production logs

**Current failure:** Onboarding logs the request-derived display name. The
project's intentional PII exception covers normalized account and recipient
emails only.

**Evidence:** [`internal/service/auth.go`](../internal/service/auth.go).

**Done when:** The log contains only the internal user ID and outcome. A
captured-log test proves the name is absent.

## Product State And Persistence

### [x] P1 — Preserve concurrent goal progress during metadata PATCH

**Original failure:** Goal PATCH exposed title and description, but repository
`Update` also wrote a previously read `status` and `current_step`. A concurrent
entry completion could therefore be overwritten by stale metadata state.

**Resolved state:** Metadata PATCH now passes only owner scope, goal ID, title,
and description through the service boundary. The repository updates only
title, description, and `updated_at`, then returns the complete durable goal
with current progress.

**Evidence:** [`internal/handler/goal.go`](../internal/handler/goal.go) and
[`internal/repository/goal.go`](../internal/repository/goal.go).

**Regression coverage:** Migration-backed SQLite and PostgreSQL tests apply
metadata from a stale snapshot after `CompleteEntry` and prove active and
completed progress remains durable. Service and HTTP contract tests cover
owner scoping, explicit metadata inputs, managed-field rejection, and returned
progress.

### [x] P1 — Block account deletion for every live Stripe relationship

**Original failure:** The deletion guard permitted locally free subscriptions
even when provider identifiers existed and incompletely handled recoverable
statuses such as `trialing`, `past_due`, `incomplete`, `paused`, and `unpaid`.

**Resolved state:** Account deletion now fails closed for every locally known
nonterminal or unknown Stripe state once a billing relationship exists. A paid
plan, Stripe provider assignment, customer ID, or subscription ID establishes
that relationship even when the local plan is still free. `incomplete_expired`
is terminal; `canceled` remains blocked only while its current period is in the
future. Scheduled period-end cancellations remain active and blocked until
Stripe ends the subscription.

**Evidence:** [`internal/model/subscription.go`](../internal/model/subscription.go),
[`internal/repository/user.go`](../internal/repository/user.go), and
[`internal/repository/subscription.go`](../internal/repository/subscription.go).

**Regression coverage:** Model tests cover all public statuses, unknown status,
provider/customer/subscription identifier-only relationships, and
nil/past/exact/future periods. Migration-backed SQLite tests verify blocked
accounts remain durable and terminal accounts are deleted. PostgreSQL race
coverage proves Checkout identifier reconciliation and account deletion
serialize so only one operation can win.

### [x] P1 — Order equal-time Stripe events deterministically

**Original failure:** Distinct Stripe events with the same second-precision
timestamp and semantic rank were not ordered. The first delivered update won
permanently, even when a different valid event followed in the same second.

**Resolved state:** Subscription state now stores and compares the complete
provider-event tuple `(created_at, semantic_rank, event_id)`. A later timestamp,
higher semantic rank, or lexicographically greater event ID wins in that order.
Checkout reconciliation has rank `50`, while lifecycle ranks retain their
existing ordering and terminal deletion remains rank `400`.

**Evidence:**

- [`internal/repository/subscription.go`](../internal/repository/subscription.go)
- [`internal/service/payment/stripe.go`](../internal/service/payment/stripe.go)
- [`internal/db/migrations/sqlite/001_initial_schema.sql`](../internal/db/migrations/sqlite/001_initial_schema.sql)
- [`internal/db/migrations/postgres/001_initial_schema.sql`](../internal/db/migrations/postgres/001_initial_schema.sql)
- [`internal/repository/subscription_test.go`](../internal/repository/subscription_test.go)

**Regression coverage:** Equal-time/equal-rank permutations converge on the
same event, lower IDs are stale after a higher ID, replays remain idempotent,
concurrent delivery converges, and checkout reconciliation cannot revive an
equal-time terminal deletion. The same suite passes on SQLite and PostgreSQL,
including the PostgreSQL race detector.

### [x] P1 — Persist failed object cleanup after account deletion

**Original failure:** Account deletion committed database removal before
best-effort object deletion. Storage failures left private objects untracked,
with no outbox, retry record, reconciler, or lifecycle guarantee.

**Resolved state:** Account deletion now inserts one durable cleanup job per
storage path in the same transaction that removes the user. The request attempts
those jobs immediately, while failed or cancelled work remains independent of
the deleted user and is retried by the bounded database-cleanup command with
deterministic capped backoff.

**Evidence:** [`internal/repository/user.go`](../internal/repository/user.go),
[`internal/repository/object_cleanup.go`](../internal/repository/object_cleanup.go),
[`internal/service/object_cleanup.go`](../internal/service/object_cleanup.go),
and [`cmd/dbcleanup/main.go`](../cmd/dbcleanup/main.go).

**Regression coverage:** Transaction rollback and blocked-deletion behavior,
deduplicated paths, unrelated-user isolation, partial storage failure, request
cancellation, durable retry scheduling, bounded batches, eventual successful
reconciliation, SQLite, and PostgreSQL.

## Billing And External Providers

### [x] P1 — Reserve Checkout creation and account-deletion state durably

**Original failure:** Checkout creation neither changed local subscription
state nor used a stable cross-request idempotency reservation. Concurrent calls
could create multiple paid subscriptions, and a user could create Checkout,
delete the still-free account, then complete the hosted session.

**Resolved state:** Each local subscription now owns one durable Checkout
reservation. Acquisition and account deletion serialize through the same user
lock. Identical plan and interval retries reuse the reservation and URL, while
different pending selections return `409 checkout_pending`. Stripe creation
uses a 30-minute lifetime, the reservation UUID as its idempotency key, and a
persisted request snapshot so ambiguous retries remain byte-for-byte stable.
Only Stripe-confirmed expiration or full subscription reconciliation releases
the slot.

**Evidence:** [`internal/repository/checkout_reservation.go`](../internal/repository/checkout_reservation.go),
[`internal/service/payment/stripe.go`](../internal/service/payment/stripe.go),
[`internal/repository/user.go`](../internal/repository/user.go), and the
SQLite/PostgreSQL initial migrations.

**Regression coverage:** Migration-backed tests cover one-slot reuse,
selection conflicts, provider-confirmed expiration, completion and expiration
metadata validation, replay, reconciliation, and deletion blocking.
PostgreSQL races prove concurrent acquisition creates one reservation and that
reservation acquisition versus deletion has exactly one winner. Stripe fake
tests cover stable idempotency and request parameters, finalization retry,
30-minute expiry, provider status recovery, and completion/expiration
webhooks. Handler contracts cover `checkout_pending` for Checkout and account
deletion.

### [x] P1 — Reject or quarantine unknown Stripe prices

**Original failure:** Unknown Price IDs left `plan_id` unchanged while provider
status, amount, period, identifiers, and the event watermark are still applied.
This can charge a user without granting entitlements or preserve an obsolete
higher plan.

**Resolved state:** Subscription creation and update events now require exactly
one Stripe Price whose ID and recurring interval match the unique configured
catalog. Unknown prices and catalog drift return a retryable `500` before any
subscription update, provider-event record, or event watermark is persisted.

**Evidence:** [`internal/service/payment/stripe.go`](../internal/service/payment/stripe.go).

**Regression coverage:** Provider tests cover all configured mappings, creation
and update rejection without mutation, empty and multiple items, interval
mismatch, duplicate configuration, and successful replay of the original event
after configuration correction. Handler contracts preserve sanitized `500`
responses for retryable failures and `400` for malformed webhooks.

### [x] P1 — Preserve Stripe subscriptions across Price rotation

**Original failure:** Replacing a configured Price ID caused legitimate
webhooks from existing subscriptions and durable Checkout retries to be
rejected indefinitely as unknown. The catalog could represent only the current
Price for each plan and interval.

**Resolved state:** Each plan and interval now has one current Price for new
Checkout sessions and an optional list of historical Prices accepted only from
subscription webhooks. All current and historical IDs remain globally unique,
and unknown or interval-mismatched events retain retryable rejection without
state mutation.

**Evidence:** [`internal/config/config.go`](../internal/config/config.go),
[`internal/service/payment/stripe.go`](../internal/service/payment/stripe.go),
and [`docs/guides/stripe.md`](guides/stripe.md).

**Regression coverage:** Configuration tests cover parsing, empty values, and
duplicates within and across current/historical mappings. Provider tests cover
multiple generations, every plan/interval mapping, interval mismatch, stable
reservation retries after rotation, and successful application of the
resulting historical-price webhook.

### [ ] P1 — Do not accept newsletter signups when the feature is globally disabled

**Current failure:** Production permits an empty `RESEND_AUDIENCE_ID`, while the
newsletter route remains advertised and returns `202 accepted` even though no
contact, queue item, or retryable work is created.

**Evidence:** [`internal/config/config.go`](../internal/config/config.go),
[`internal/service/email/email.go`](../internal/service/email/email.go), and
[`internal/handler/newsletter.go`](../internal/handler/newsletter.go).

**Done when:** Production either requires the audience when the route is enabled
or explicitly disables the route and documents that state. Tests cover startup
and request behavior for both configurations.

### [x] P1 — Make Managed Payments an explicit deployment choice

**Original failure:** Every Checkout Session unconditionally enabled Stripe
Managed Payments, while setup documentation describes ordinary Stripe Billing
and does not cover eligibility, activation, product/tax requirements, or
merchant-of-record consequences.

**Resolved state:** Checkout now uses standard Stripe Billing without Managed
Payments or automatic tax. The deployment guide makes merchant-of-record and
tax responsibilities explicit and does not claim that Checkout restricts
customers to the United States.

**Evidence:** [`internal/service/payment/stripe.go`](../internal/service/payment/stripe.go)
and [`docs/guides/stripe.md`](guides/stripe.md).

**Regression coverage:** Provider request tests assert that neither Managed
Payments nor automatic tax is enabled while preserving prices, reservation
metadata, promotion codes, URLs, expiry, and idempotency.

## Contracts And Operations

### [x] P1 — Synchronize executable Bruno response assertions

**Original failure:** Four requests asserted obsolete contracts. The original
email-change fixture was subsequently replaced by challenge-based requests, but
three stale assertions remained:

- [`account/change-password.bru`](../../bruno/account/change-password.bru)
  expected `200`; implementation and OpenAPI return empty `204`.
- [`account/set-password.bru`](../../bruno/account/set-password.bru) expected a
  `200` body; implementation and OpenAPI return empty `204`.
- [`auth/complete-onboarding.bru`](../../bruno/auth/complete-onboarding.bru)
  expected a `200` session body and still claimed backend onboarding gates;
  implementation returns empty `204`, and onboarding is frontend UX state.

**Resolved state:** All three fixtures now assert their empty `204` response,
and onboarding documentation matches frontend-routing semantics. The contract
verifier preserves every Bruno request, requires a response assertion for
deterministic requests, supports declarative and JavaScript status assertions,
compares statuses with OpenAPI, and rejects body assertions for bodyless
responses. OAuth and sample-webhook requests remain narrowly exempt because
their checked-in inputs cannot produce a stable success response.

**Evidence:** [`internal/tools/openapicontract/contract.go`](../internal/tools/openapicontract/contract.go),
[`internal/tools/openapicontract/contract_test.go`](../internal/tools/openapicontract/contract_test.go),
[`account/change-password.bru`](../../bruno/account/change-password.bru),
[`account/set-password.bru`](../../bruno/account/set-password.bru), and
[`auth/complete-onboarding.bru`](../../bruno/auth/complete-onboarding.bru).

**Regression coverage:** Declarative and JavaScript assertion parsing, missing
assertions, undocumented statuses, duplicate-request drift, body assertions
against bodyless responses, documentation-only route expectations, and the
five intentional exemptions.

### [x] P1 — Publish the documented Compose development port

**Resolved state:** Local Make targets combine the internal-only base Compose
definition with a development overlay that publishes container port 80 on
`127.0.0.1:8090`. Dokploy continues using `compose.yaml` alone, so production
routing remains internal to the deployment network.

**Evidence:** [`compose.development.yaml`](../compose.development.yaml),
[`Makefile`](../Makefile), and [`README.md`](../README.md).

**Regression coverage:** A clean host-level smoke test ran `make setup`, verified
the loopback-only port mapping, started the service to healthy status, reached
`/health`, ran bounded in-container cleanup, and removed the Compose project.

### [x] P1 — Derive email expiration copy from effective configuration

**Resolved state:** Every authentication email template receives the same
effective expiry used to persist its challenge and formats that duration in the
message copy. Password-reset and email-change templates no longer contain
hard-coded lifetimes.

**Evidence:** [`internal/service/email/email_templates.go`](../internal/service/email/email_templates.go)
and [`internal/service/auth.go`](../internal/service/auth.go).

**Regression coverage:** Email service tests exercise configured nondefault
durations for the code templates and assert the rendered copy.

## Resolution Log

### 2026-07-23 — Stripe billing consolidation completed

- Kept one current Price per plan and interval for new Checkout sessions.
- Added optional historical Price lists for existing subscriptions, delayed
  webhooks, and durable reservation retries.
- Preserved global catalog uniqueness and retryable rejection of unknown or
  interval-mismatched events.
- Propagated request cancellation into Customer Portal calls and documented the
  route's enforced CSRF requirement in generated OpenAPI.
- Removed unused Checkout profile loading and the unused provider webhook
  capability flag.
- Passed `make verify` plus fresh PostgreSQL migration, repository, and
  repository race suites.

### 2026-07-23 — Stripe Managed Payments removed

- Made standard Stripe Checkout and Billing the only fresh-install billing
  mode.
- Documented that the deploying business is the merchant of record, automatic
  tax is disabled, and customer geography is not restricted by Checkout.
- Added request-level regression coverage proving billing parameters and
  durable reservation behavior remain intact.

### 2026-07-16 — Executable Bruno response assertions synchronized

- Corrected password-change, password-setup, and onboarding fixtures to assert
  their empty `204` responses and removed obsolete body expectations.
- Made the OpenAPI contract verifier validate every deterministic Bruno
  request's response status without collapsing duplicate operations.
- Added bodyless-response enforcement, JavaScript assertion support, narrow
  OAuth/webhook exemptions, and focused drift regressions.

### 2026-07-14 — Scanner-followable magic-link authentication resolved

- Replaced emailed approval links with browser-bound one-time email codes.
- Removed login-attempt persistence and legacy magic-link routes/contracts.
- Added sign-in and recent-auth browser/session binding, replay, exhaustion,
  concurrency, rollback, SQLite, and optional PostgreSQL coverage.
- Kept password-reset scanner resistance and old-address recovery invalidation
  open because those flows still use the separate token/grant implementation.

### 2026-07-14 — Password recovery and email change converted to codes

- Replaced password-reset and email-change GET links with browser-bound code
  challenges verified through explicit POST requests.
- Removed legacy token persistence, routes, handlers, templates, and Bruno
  fixtures from the fresh-install baseline.
- Made email promotion invalidate former-address reset grants and every
  user-bound email challenge atomically, with user-first lock ordering shared by
  challenge creation and completion.
- Derived all credential-email expiry copy from the configured challenge
  lifetime and added focused regression coverage.

### 2026-07-16 — Auth rate limiting and private response caching hardened

- Aligned rate-limit identity decoding with the handler's case-insensitive,
  last-key-wins JSON behavior and added mixed-case duplicate-key coverage.
- Applied non-storable cache headers and credential-specific `Vary` values at
  the shared API authentication guards while preserving private avatar caching.
- Converted customer portal session creation to a session-only, CSRF-protected
  POST and synchronized route, Swagger, and Bruno contracts.

### 2026-07-16 — Durable logout failures propagated

- Kept missing-session logout idempotent while returning infrastructure
  failures through the shared sanitized API error path.
- Preserved the browser cookie when durable revocation fails so clients can
  retry instead of receiving a false-success response.
- Added service-boundary and HTTP contract regression coverage and documented
  the logout `500` response in generated OpenAPI contracts.

### 2026-07-16 — Compose development port published

- Added a local-only Compose overlay that binds `127.0.0.1:8090` to the
  container's internal port 80.
- Routed `make setup` and `make run` through the base and development Compose
  files while keeping Dokploy on the internal-only base definition.
- Verified clean setup, container health, host `/health`, bounded cleanup, and
  complete teardown.

### 2026-07-16 — Unknown Stripe prices rejected before state mutation

- Required subscription creation and update events to contain exactly one
  configured Price ID with its expected recurring interval.
- Rejected unknown prices and catalog drift with a retryable `500` before
  subscription fields, provider event identity, or event watermarks can change.
- Validated unique configured Price IDs, documented recovery through Stripe
  redelivery, and added creation, update, replay, configuration, and handler
  regression coverage.
- Passed the full `make verify` release gate with stable generated contracts.

### 2026-07-16 — Stripe Checkout creation reserved durably

- Added one bounded reservation slot per subscription with pending, completed,
  reconciled, and provider-confirmed expired states.
- Serialized reservation creation and account deletion through the user lock;
  pending and completed reservations now return `409 checkout_pending`.
- Reused a reservation UUID as Stripe's cross-request idempotency key and
  persisted the full creation snapshot for identical retries.
- Added completion and expiration webhook validation, replay safety,
  subscription-event reconciliation, SQLite/PostgreSQL migration coverage, and
  PostgreSQL acquisition/deletion race tests.

### 2026-07-16 — Account object cleanup made durable

- Added dialect-equivalent cleanup-job tables to the initial schemas without a
  user foreign key so
  queued work survives account deletion.
- Enqueued storage paths atomically with user deletion, attempted them
  immediately, and retained failures for bounded retries with capped backoff.
- Added rollback, isolation, partial-failure, cancellation, eventual-success,
  SQLite, PostgreSQL, and PostgreSQL race coverage.
- Verified the Compose image, health check, and bounded cleanup command against
  a clean generated development configuration.

### 2026-07-16 — Equal-time Stripe events ordered deterministically

- Added a durable Stripe event-ID watermark to SQLite and PostgreSQL
  subscriptions.
- Ordered provider mutations by timestamp, semantic rank, then event ID while
  preserving terminal deletion precedence.
- Added permutation, stale/replay, checkout/deletion, concurrent-delivery, and
  cross-database regression coverage.

### 2026-07-16 — Live Stripe relationships block account deletion

- Made every nonterminal or unknown locally known Stripe relationship block
  account deletion, including free-plan rows with reconciled identifiers.
- Preserved period-end cancellation semantics and allowed only terminal
  `incomplete_expired` or elapsed `canceled` relationships.
- Added full status/period model coverage, migration-backed SQLite durability
  checks, and PostgreSQL reconciliation-versus-deletion race coverage.

### 2026-07-16 — Goal metadata updates isolated from progress

- Replaced the broad goal update boundary with explicit owner, ID, title, and
  description inputs.
- Updated only metadata columns while returning durable status and progress.
- Added stale-snapshot regressions for active and completed goals in SQLite and
  PostgreSQL, plus service and HTTP contract coverage.
- Reconciled the summary total with all twelve findings marked resolved.
