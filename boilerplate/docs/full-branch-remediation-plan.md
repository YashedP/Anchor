# Full Branch Remediation Plan

This document captures the remediation work identified by reviewing
`origin/main...HEAD`. Each plan should be discussed and made decision-complete
before implementation.

## Plan 1: Persistence And Transaction Integrity

### Summary

Strengthen authentication, account provisioning, goal state transitions,
session invalidation, ownership enforcement, subscription identity, and account
deletion. Database state is authoritative; related writes must be atomic where
partial completion would leave an invalid or insecure state.

### Authentication And Account Provisioning

- Keep both password and magic-link login available for existing users,
  regardless of whether a password is configured.
- In `SendMagicLink`, create an account only when the user lookup returns
  `repository.ErrUserNotFound`. Return all other lookup failures instead of
  treating them as an absent user.
- Add one transactional account-provisioning repository operation that creates
  the user, profile, and free subscription together.
- Reuse the same account-provisioning transaction for magic-link signup and
  first-time OAuth signup.
- Roll back the complete account when any required insert fails. Do not allow a
  user without a profile or free subscription.
- Keep email delivery outside the database transaction.

### Purpose-Bound Tokens And Password Recovery

- Add distinct token types for:
  - Magic-link authentication.
  - Forgot-password recovery.
  - Email-change verification.
- Change token consumption to require the expected token type in the atomic SQL
  update. A wrong-purpose token must be rejected without being consumed.
- Keep token consumption one-time and atomic with a conditional
  `UPDATE ... RETURNING`.
- Add a dedicated forgot-password verification service method and endpoint
  flow. Do not route recovery through `VerifyMagicLink`.
- Replace the current password-removal recovery behavior with a traditional
  reset:
  1. The email link consumes a dedicated forgot-password token.
  2. Verification creates a short-lived, single-purpose reset grant.
  3. The raw reset secret is stored only in an HttpOnly cookie; the database
     stores its hash.
  4. The browser is redirected to the frontend password-reset form.
  5. The reset API validates the grant and accepts the new password and
     confirmation.
  6. The password is overwritten only after the submitted replacement passes
     validation. The account is never temporarily made passwordless.
  7. Reset completion consumes the grant and revokes all existing sessions in
     the same authoritative workflow.
  8. One new session is created for the recovering browser after successful
     reset completion.
- Add a frontend reset path configuration value, defaulting to
  `/auth/reset-password`.
- Update email templates, Swagger, Bruno, and frontend auth notes for the new
  reset contract.

### Session Revocation

- Add session repository operations to revoke:
  - Every active session for a user.
  - Every active session for a user except a specified session ID.
- Password changes performed from an authenticated session must preserve the
  current session and revoke all other sessions.
- Password recovery must revoke all old sessions before creating the new
  recovery session.
- Pass the current session ID from request context into password-change
  workflows rather than deriving session behavior inside repositories.

### Goal Transactions And Concurrency

- Create a goal and all of its entries in one repository transaction. Remove
  compensating best-effort deletion as the rollback mechanism.
- Complete and uncomplete entry transitions in repository transactions so the
  entry and parent aggregate cannot diverge.
- Use conditional parent updates based on owner, expected current step, and
  expected status. Zero affected rows must reject stale, concurrent, invalid,
  or unowned transitions.
- Ensure two concurrent completion requests cannot both advance the same
  aggregate state.
- Return the updated aggregate state needed by the service without requiring a
  second mutation lookup.

### User Repository Semantics

- Make user updates inspect `RowsAffected`; zero rows returns
  `repository.ErrUserNotFound`.
- Classify duplicate-email constraint violations on both create and update as
  `repository.ErrDuplicateEmail`.
- Use one shared SQLite/PostgreSQL duplicate-email classifier so create and
  update expose the same sentinel-error contract.
- Preserve wrapped operation context for all other database failures.

### File Ownership

- Scope caller-accessible file reads and deletes by `userID` or another explicit
  owner scope.
- Remove or make private generic unscoped operations when they are not required
  for trusted internal maintenance.
- Keep explicitly named internal/admin operations only where ownership bypass
  is intentional.
- Check affected rows on file deletion and return `repository.ErrFileNotFound`
  when the owned record does not exist.

### Multi-Provider Subscription Identity

- Support multiple payment provider implementations active in the same
  deployment.
- A single user subscription is associated with at most one provider at a
  time.
- External customer and subscription identifiers are namespaced by provider.
- Add partial composite unique indexes:
  - `(provider, provider_customer_id)` where `provider_customer_id` is not null.
  - `(provider, provider_subscription_id)` where
    `provider_subscription_id` is not null.
- Change repository and service lookup methods to require both the provider name
  and external identifier.
- Each provider passes its own stable provider name for webhook lookups.
- Represent free subscriptions with a neutral provider value such as `none`.
  Assign the selected provider after checkout succeeds and restore `none` when
  downgrading to free.
- Preserve the shared `payment.Provider` contract while allowing the composition
  root and webhook routing to register multiple concrete providers.
- Update existing documentation and agent rules that currently describe billing
  as Stripe-only.

### Account Deletion Ordering

- Keep account deletion synchronous for this remediation; do not launch
  fire-and-forget goroutines.
- Before deleting the user, preload:
  - The email address used for confirmation.
  - The display name.
  - File records or storage paths needed for physical cleanup.
- Delete the user from the database before external side effects. Foreign-key
  cascades remove related database records.
- After successful database deletion:
  - Delete the preloaded physical storage objects as best effort.
  - Send the existing account-deletion confirmation email as best effort.
- If database deletion fails, do not delete physical files and do not send a
  confirmation email.
- Storage or email failure after database deletion must be logged but must not
  report that the authoritative deletion failed.
- A durable outbox/worker may be added later for retries, but an untracked
  goroutine is not an acceptable asynchronous implementation.

### Tests

- Add SQLite-backed tests for:
  - Magic-link account creation only on `ErrUserNotFound`.
  - Atomic account-provisioning rollback at each insert failure.
  - OAuth and magic-link signup using the same provisioning transaction.
  - Goal creation rollback.
  - Concurrent goal completion and uncompletion.
  - Parent ownership enforcement for child resources.
  - Wrong-purpose tokens being rejected without consumption.
  - One-time token consumption under concurrency.
  - Password changes revoking every session except the current session.
  - Password recovery consuming its grant, replacing the password, revoking all
    old sessions, and creating one new session.
  - User update missing-row and duplicate-email sentinel errors.
  - Owned and unowned file read/delete behavior.
  - Provider-scoped external identifier uniqueness and lookup.
  - Account deletion performing no external cleanup when database deletion
    fails.
- Run `make test`, `make build`, `make docs`, and
  `golangci-lint cache clean && make lint`.

### Assumptions

- Existing password users retain magic-link login as an alternative login
  method.
- Reset grants authorize only password replacement and do not create a general
  authenticated session.
- Account deletion confirmation email remains part of the current behavior.
- Historical migrations may be edited because the project has not been
  deployed. If deployment history changes, add forward-only migrations instead.

## Plan 2: Authentication And HTTP Security

### Summary

Harden OAuth identity verification, unauthenticated error handling, session
failure behavior, client IP resolution, rate-limit responses, CSRF exemptions,
HTTP response wrapping, and avatar replacement. Preserve the existing shared
authentication rate limit and current logging behavior in this pass.

Run this plan after Plan 1 interfaces and authentication flows settle.

### Verified OAuth Emails

- Require Google user information to include `verified_email: true` before
  authenticating or provisioning a local account.
- For GitHub, request the authenticated user's email list and select only an
  address where both `primary` and `verified` are true.
- Do not trust the email returned by GitHub's general `/user` response without
  confirming it through `/user/emails`.
- Normalize and validate the selected provider email only after the provider
  verification requirement succeeds.
- Reject OAuth authentication without creating or linking a local account when
  no verified provider email is available.
- Keep OAuth-created local emails marked verified because that state will now
  be based on an explicit provider verification assertion.

### Generic Authentication Failures

- Return the same `401 invalid_credentials` Problem Details response for:
  - A nonexistent account.
  - An incorrect password.
  - A passwordless account.
  - An unverified account.
- Preserve distinct internal sentinel errors where services need them, but
  collapse account-state and credential failures at the unauthenticated HTTP
  boundary.
- Do not expose guidance that confirms whether an account exists, has a
  password, or is verified.
- Keep infrastructure and unexpected failures distinct and return an internal
  server error rather than misclassifying them as invalid credentials.
- Correct the current passwordless error mapping mismatch between
  `ErrPasswordlessAccount` and `ErrAlreadyPasswordless`.

### Session Failure Classification

- Classify missing, malformed, revoked, and expired sessions as known invalid
  sessions.
- Clear the session cookie only for a known invalid session.
- Preserve the cookie when session verification fails because of a database,
  repository, or unknown infrastructure error.
- Return an internal or service-unavailable response for infrastructure
  failures instead of silently continuing as unauthenticated.
- Apply the same distinction to required authentication context loading, such
  as profile lookup. A backend failure must not be treated as proof that the
  user's session is invalid.
- Preserve wrapped errors and sentinel compatibility so middleware can use
  `errors.Is` rather than inspect error strings.

### Trusted Proxy And Client IP Resolution

- Add a trusted-proxy CIDR configuration value with an empty default.
- Trusted proxy CIDRs identify only reverse proxies, load balancers, or ingress
  infrastructure directly in front of the application. They do not represent
  client VPN providers.
- Parse and validate configured CIDRs during application startup.
- Add one shared client IP resolver used by request logging, rate limiting, and
  session metadata.
- Always parse the immediate peer from `RemoteAddr`.
- Ignore `X-Forwarded-For` and `X-Real-IP` when the immediate peer is not in a
  configured trusted proxy CIDR.
- Consult forwarding headers only when the immediate peer is trusted, and
  validate forwarded values before using them.
- With no trusted proxies configured, always use the direct peer address.
- Document that clients sharing a real public IP, including users behind the
  same VPN or corporate network, may share the IP-based rate allowance. This is
  an inherent limitation of the current limiter, not a trusted-proxy problem.
- Remove the duplicated client IP extraction currently present in middleware
  and authentication service code.

### Authentication Rate Limiting

- Keep one shared authentication rate limiter for password login, magic-link
  requests, forgot-password requests, and OAuth flows.
- Treat the shared allowance as an intentional global authentication-abuse
  limit per resolved client IP.
- Do not split this pass into independent per-flow limiter instances.
- Change limiter results to expose the remaining retry duration when a request
  is rejected.
- For API requests, return RFC 9457 Problem Details with status `429`, a stable
  `rate_limited` code, and a `Retry-After` header.
- Keep browser-facing OAuth throttling responses appropriate for browser
  navigation while including `Retry-After`.
- Ensure Swagger annotations and generated API docs describe API `429`
  responses consistently.

### Exact CSRF Exemptions

- Remove the broad `/webhooks/` prefix exemption.
- Exempt only the exact registered payment webhook routes that require
  provider-signed requests.
- Support multiple simultaneously active payment providers without granting
  every future webhook-like route an automatic CSRF bypass.
- Keep signature verification mandatory in each exempted provider webhook
  handler.
- Leave all other state-changing routes under normal CSRF protection.

### HTTP Response Writer Compatibility

- Add `Unwrap() http.ResponseWriter` to the request-logging response writer.
- Return the wrapped writer without bypassing status capture or logging.
- Preserve compatibility with `http.ResponseController` and optional
  capabilities implemented by the underlying writer, including flushing,
  hijacking, full-duplex behavior, and response deadlines.

### Avatar Replacement

- Replace the delete-then-upload workflow with an upload-and-swap workflow.
- Upload the replacement storage object before changing the authoritative
  avatar record.
- Add a dedicated repository/service operation that atomically inserts or
  replaces the single avatar database record while preserving the previous
  record information needed for cleanup.
- If the database swap fails, delete the newly uploaded object and retain the
  previous avatar record and object.
- After a successful database swap, delete the previous storage object as best
  effort.
- Do not fail the successful replacement response solely because cleanup of the
  superseded object failed; log that cleanup failure.
- Preserve the existing single-avatar-per-owner constraint and response shape.

### Logging Scope

- Keep existing application logging behavior unchanged in this plan.
- Do not combine the upcoming broader logging review with these authentication
  and HTTP changes.

### Tests

- Add tests for:
  - Google rejecting user information where `verified_email` is false.
  - GitHub selecting only a primary, verified email.
  - OAuth failing without creating or linking an account when no verified email
    is available.
  - Nonexistent, wrong-password, passwordless, and unverified login attempts
    producing the same public response.
  - Infrastructure authentication failures remaining distinguishable from
    invalid credentials.
  - Known invalid sessions clearing cookies.
  - Repository and infrastructure session failures preserving cookies and
    returning server errors.
  - Direct clients being unable to spoof `X-Forwarded-For` or `X-Real-IP`.
  - Trusted proxies forwarding a validated client address.
  - Empty trusted-proxy configuration using `RemoteAddr`.
  - The shared authentication limiter continuing to apply across all
    authentication flows.
  - API rate-limit responses using Problem Details and `Retry-After`.
  - Only registered payment webhook routes bypassing CSRF.
  - The logging writer exposing its underlying writer through `Unwrap`.
  - Failed replacement uploads or database swaps preserving the previous
    avatar.
  - Successful avatar replacement cleaning up the previous object.
- Run `make test`, `make build`, `make docs`, and
  `golangci-lint cache clean && make lint`.

### Assumptions

- Provider-verified email is required because OAuth-created local accounts are
  marked email-verified without a separate application email challenge.
- The project intentionally keeps one shared IP-based authentication limiter.
- Trusted proxy configuration is deployment infrastructure configuration, not
  a registry of public VPN services.
- Existing logging will be reviewed separately.
- Payment webhook registration will align with the simultaneous multi-provider
  architecture established in Plan 1.

## Plan 3: Providers, Runtime And Deployment

### Summary

Harden provider integrations and runtime behavior around configuration,
webhooks, payment-event ordering, storage access, email cancellation, server
shutdown, container packaging, and development tooling. Preserve the existing
production logging fields in this pass and leave the local-storage validation
TODO unchanged.

Run this plan after Plans 1 and 2 because it depends on the finalized
multi-provider, subscription, webhook-routing, and error contracts.

### Application Environment Validation

- Read `APP_ENV` once and require it to be exactly `development` or
  `production`.
- Reject missing, empty, misspelled, or unsupported values during startup.
- Determine environment-dependent requirements only after validation.
- Do not allow an invalid value such as `prod` to fall through to development
  behavior and bypass production configuration requirements.
- Keep environment helper methods based on the validated value.

### Bounded Webhook Requests

- Apply a provider-appropriate maximum body size before reading a webhook body
  or attempting signature verification.
- Use `http.MaxBytesReader` or an equivalent bounded read at the HTTP boundary.
- Return `413 Request Entity Too Large` when the body exceeds the configured
  limit.
- Return a generic `400` for malformed requests and signature failures.
- Return a server error for internal provider, repository, or persistence
  failures so the payment provider retries delivery.
- Add the body limit and response cases to Swagger and provider documentation.

### Payment Lookup Error Classification

- Update Stripe webhook lookups to ignore only the repository/service
  subscription-not-found sentinel.
- A not-found result means there is no local mapping available for that
  provider object. Handle it according to the event reconciliation rules rather
  than treating it as a database failure.
- Propagate all other lookup errors with operation context.
- Do not return success when the lookup failed because of a database timeout,
  unavailable connection, decoding problem, or unexpected repository error.
- Map propagated infrastructure failures to a `5xx` webhook response so Stripe
  retries the event.
- Remove broad `nilerr` paths that currently swallow every lookup error.

### Stripe Event Ordering And Replay Protection

- Include local identity metadata on the Stripe subscription created through
  Checkout, not only on the Checkout Session. Include the local user and
  subscription identifiers needed to reconcile an early
  `customer.subscription.created` event.
- Parse and persist both the Stripe customer ID and Stripe subscription ID from
  `checkout.session.completed`.
- Allow subscription events that arrive before Checkout completion to locate
  the local subscription through trusted metadata carried by the Stripe
  subscription.
- Namespace all provider lookups and event records by provider, matching the
  multi-provider architecture established in Plan 1.
- Add durable processed-event records containing at least:
  - Provider name.
  - Provider event ID.
  - Provider event creation timestamp.
  - Processing timestamp.
- Enforce a unique provider/event-ID constraint so duplicate delivery is an
  idempotent success.
- Persist the latest applied provider event timestamp with subscription state
  that is vulnerable to stale updates.
- Apply event recording and the resulting subscription mutation in one
  transaction.
- Ignore state updates older than the latest successfully applied provider
  event.
- For distinct events with the same provider timestamp, process each event ID
  at most once and apply a deterministic event-type precedence where state
  transitions conflict.
- Do not mark an event processed when its authoritative database mutation
  fails. Return a server error so Stripe can retry it.
- Treat unknown event types as acknowledged no-ops after signature
  verification.

The expected successful flow is:

1. Checkout is created with local metadata on both the Checkout Session and
   resulting Stripe subscription.
2. Stripe may deliver Checkout and subscription events in any order.
3. The handler verifies the signature and passes the complete provider event
   identity and timestamp to the provider workflow.
4. The provider resolves the local subscription using provider-scoped IDs or
   trusted local metadata.
5. One transaction rejects duplicate or stale events, updates subscription
   state, and records successful processing.
6. The webhook returns success only after the transaction commits.

Failures can occur while verifying or decoding the payload, resolving the local
subscription, persisting identifiers, updating subscription state, or recording
the event. Client/provider payload failures return `400`; oversized bodies
return `413`; internal persistence failures return `5xx` for retry.

### Disabled Payment Provider Errors

- Replace the disabled provider's dependency on `internal/api` with a
  payment-domain sentinel such as `payment.ErrProviderNotConfigured`.
- Keep provider implementations independent of HTTP and Problem Details.
- Map the sentinel in `BillingHandler` to the existing `503
  billing_unavailable` Problem Details response.
- Apply the mapping consistently to checkout and customer-portal operations.

### Private File URL Failures

- Never convert a failed private-file presign operation into a public or direct
  object URL.
- Change file URL APIs as needed so private URL generation can return an error
  to the caller.
- Propagate private presign failures with operation context.
- Keep explicitly public files on their intended public URL behavior.
- Do not let a caller receive a URL that appears usable while silently
  weakening the requested access model.

### S3 Credentials And Workload Identity

- Continue using the AWS SDK default configuration and credential chain.
- Require `S3_REGION` and `S3_BUCKET` when S3 storage is selected for
  production.
- Stop requiring static `S3_ACCESS_KEY` and `S3_SECRET_KEY` individually in
  production.
- Validate static credentials as a pair:
  - Both values present is valid.
  - Both values absent is valid and delegates credentials to the AWS SDK
    default chain.
  - Exactly one value present is a startup configuration error.
- Preserve support for workload identity mechanisms such as IAM roles, web
  identity, ECS task roles, and other credential sources supported by the AWS
  SDK.
- Continue passing an explicit static credentials provider only when both
  configured values are present.

The AWS SDK already supports workload identity. The required change is to stop
the application configuration layer from exiting before the SDK can use that
credential chain.

### Resend Context Propagation

- Use Resend's context-aware method for newsletter contact creation, matching
  the context-aware email send calls.
- Pass the request/service context through so cancellation and deadlines reach
  the provider call.
- Make no other production logging changes in this plan.

### Graceful Server Shutdown

- Replace the direct blocking `ListenAndServe` flow with explicit signal-aware
  server lifecycle handling.
- Listen for `SIGINT` and `SIGTERM`.
- Run the HTTP server so the main lifecycle can react to shutdown signals and
  startup/runtime server errors.
- On a shutdown signal, call `Server.Shutdown` with a bounded timeout.
- Allow in-flight requests to finish within that timeout, then close
  application resources.
- Treat `http.ErrServerClosed` as normal shutdown rather than a fatal error.
- Report unexpected listen/serve errors and exit nonzero.
- Ensure application cleanup runs after HTTP shutdown and remains error-aware.

### Docker And Runtime Assets

- Copy the generated public and internal Swagger JSON specifications required
  by runtime docs routes into the production image.
- Keep content assets in the production image.
- Update local Docker execution to persist both `data/` and `uploads/` through
  host mounts or named volumes.
- Ensure the mounted paths match the configured SQLite and local-storage
  locations.
- Keep local development persistence changes separate from production storage
  architecture.

### Tool Resolution And Lint Cleanup

- Resolve `SWAG` from `$(go env GOPATH)/bin/swag`, matching the existing
  `golangci-lint` tool resolution pattern.
- Keep `make tools` responsible for installing the pinned Swag version.
- Resolve all 11 current clean-cache lint findings in the implementation.
- Use targeted fixes that preserve behavior and architecture.
- Leave the TODO in `internal/storage/local.go` unchanged.
- Before accepting lint results, run
  `golangci-lint cache clean && make lint`.

### Tests

- Add tests for:
  - Exact `APP_ENV` validation and fail-closed behavior.
  - Webhook body limits and `413` responses.
  - Signature/payload errors returning client errors.
  - Repository lookup failures returning server errors for provider retries.
  - Subscription-not-found handling remaining distinct from infrastructure
    failures.
  - Checkout and subscription events reconciling in either delivery order.
  - Duplicate provider event IDs being idempotent.
  - Stale provider events not overwriting newer subscription state.
  - Failed event transactions remaining retryable.
  - Disabled-provider sentinels being mapped by `BillingHandler`.
  - Private presign failures never yielding public/direct URLs.
  - Static S3 credentials requiring both values or neither value.
  - AWS SDK workload identity remaining available when static keys are absent.
  - Newsletter provider calls receiving context cancellation.
  - Graceful `SIGTERM` shutdown and bounded timeout behavior.
  - Production image/runtime asset expectations where feasible.
- Run `make test`, `make build`, `make docs`,
  `golangci-lint cache clean && make lint`, and a Docker build when Docker is
  available.

### Assumptions

- The shared payment abstraction supports multiple simultaneously active
  providers after Plan 1.
- Provider webhooks use exact registered routes after Plan 2.
- Existing production email recipient logging remains unchanged pending the
  separate logging review.
- The project has not been deployed, so required schema changes may update the
  current migration history. Once deployed, use forward-only migrations.
- Local storage behavior is not being redesigned in this plan.

## Plan 4: API Contracts, Swagger, Bruno And Docs

### Summary

Bring the generated OpenAPI specifications, Bruno collection, and written
documentation into alignment with the finalized behavior from Plans 1 through
3. Prefer fixing or upgrading the generator before introducing post-generation
normalization. Preserve the existing multi-segment docs-page route and document
its OpenAPI limitation explicitly. Keep development-only billing-unavailable
behavior out of Swagger and Bruno contracts.

Run this plan after Plans 1 through 3 so route methods, authentication flows,
provider behavior, and response contracts are stable.

### Bruno Environment Hygiene

- Remove checked-in runtime values from `bruno/environments/local.bru`,
  including CSRF tokens, authentication tokens, login-attempt identifiers,
  resource identifiers, and other values generated during local workflows.
- Replace personal or reusable-looking email and password values with neutral
  development examples.
- Add `email_change_token` to the local environment.
- Add variables required by the finalized Plan 1 password-reset flow.
- Keep all session, token, reset-grant, login-attempt, and similarly sensitive
  runtime variables in `vars:secret` for local, Docker, and production
  environments.
- Keep ordinary fixture selectors such as documentation slugs and goal steps as
  non-secret variables.
- Rotate any committed credential that was real or reused outside disposable
  local development. Removing it from the current file does not remove it from
  Git history.

### OpenAPI Authentication And CSRF

- Add an OpenAPI API-key security scheme for the opaque `session_id` cookie.
- Add an OpenAPI API-key security scheme for the `X-CSRF-Token` header.
- Annotate public operations with no authentication requirement.
- Annotate protected reads with the session-cookie requirement.
- Annotate protected mutations with both the session-cookie and CSRF
  requirements in the same OpenAPI security-requirement object so they mean
  logical AND rather than OR.
- Do not apply cookie or CSRF security schemes to provider webhook routes.
  Document provider signature verification as their protection mechanism.
- Apply the same security contract to public and internal generated specs for
  operations present in both.

### Swag Generation Investigation And Correction

- Treat the current merge-patch and multipart output as a confirmed limitation
  of the pinned Swag OpenAPI 3 generator, not as evidence that the handler
  annotations or runtime contracts should be weakened.
- The current generator incorrectly:
  - Adds `application/json` for typed body parameters even when the operation
    accepts only `application/merge-patch+json`.
  - Gives the merge-patch media type a generic string schema instead of the API
    request DTO.
  - Adds `application/x-www-form-urlencoded` for a file `formData` parameter.
  - Produces an empty multipart schema rather than a required `avatar` binary
    property.
- Before adding project-owned normalization, test the newest stable Swag v2
  release in isolation against the existing annotations.
- If the newest stable release generates the correct contracts:
  - Upgrade the pinned Swag dependency and `make tools` version.
  - Regenerate both specifications without adding a normalizer.
- If the newest stable release still generates incorrect contracts:
  - Keep the runtime API and annotations semantically correct.
  - Add a narrow, deterministic Go normalization command that runs immediately
    after both `swag init` commands.
  - Correct only the known generator gaps:
    - Merge-patch operations expose only
      `application/merge-patch+json`.
    - Each merge-patch media type references the correct API request DTO.
    - Avatar upload exposes only `multipart/form-data`.
    - The multipart schema contains a required `avatar` property with string
      type and binary format.
    - Security schemes and operation security requirements are present when
      Swag cannot generate them correctly.
  - Fail when an expected operation or schema is absent rather than silently
    skipping a correction.
  - Produce deterministic JSON and YAML output.
- Add contract assertions that describe the desired final output independently
  of whether it came directly from Swag or from normalization.
- Make the normalizer detect when an upstream Swag release already produces the
  correct shape so obsolete transformations cannot silently remain forever.
- Never manually patch generated OpenAPI files.

### Multi-Segment Documentation Page Route

- Keep the runtime route
  `GET /api/v1/content/docs/{path...}`.
- Preserve its ability to serve nested Markdown documentation paths such as
  `guides/best-practices`.
- Keep the default `GET /api/v1/content/docs` endpoint unchanged.
- Do not replace the wildcard route with a query-parameter endpoint in this
  plan.
- Update the operation description and documentation to explain that:
  - Go's `{path...}` route accepts a slash-separated, multi-segment
    documentation path.
  - Generated OpenAPI represents it as `{path}` because OpenAPI path parameters
    cannot formally contain unescaped forward slashes.
  - Human callers may use nested values such as
    `/api/v1/content/docs/guides/best-practices`.
  - Some generated OpenAPI clients may encode the slash or otherwise fail to
    model the catch-all behavior.
- Keep the Bruno request using the actual runtime wildcard route.
- Add an explicit route/spec coverage exception for this known representation
  difference so the audit does not report it as accidental drift.

### Development Billing Behavior

- Keep the Plan 3 runtime `503 billing_unavailable` response when no payment
  provider is configured.
- Treat that response as a development or disabled-provider implementation
  state rather than part of the published billing API contract.
- Do not add the development-only `503` to public or internal Swagger
  operations.
- Keep Bruno checkout and portal assertions focused on configured-provider
  happy paths.
- Remove Bruno wording that tells users to expect the stale
  `billing_provider_disabled` code.
- Do not add conditional Bruno assertions for development billing
  unavailability.
- Keep the documented `422 billing_portal_unavailable` response when a
  configured provider cannot create a portal because no paid customer exists.

### Documentation Corrections

- Correct session documentation so `public_config` describes only values
  actually returned by the session response, including application identity,
  support information, environment, application URL, and OAuth availability.
- Remove wording that says frontend redirect paths are returned in
  `public_config`.
- Document local development storage and the `/uploads/` serving behavior in
  addition to S3-compatible production storage.
- Align storage credential documentation with Plan 3:
  - Static access and secret keys must be supplied together.
  - Both may be omitted when the AWS SDK credential chain supplies workload
    identity.
- Distinguish the frontend same-site proxy deployment pattern from Plan 2
  trusted-proxy CIDRs:
  - The frontend proxy describes application routing.
  - Trusted proxy CIDRs determine which immediate network peers may provide
    client-IP forwarding headers.
- Update email-change wording:
  - The request uses ordinary `application/json`, not merge patch.
  - It stores a pending email and sends a verification message.
  - The authoritative user email changes only after the email-change token is
    successfully consumed.
- Update password-recovery documentation to match Plan 1's traditional reset
  flow, reset grant, password replacement form, session revocation, and new
  session creation.
- Update provider and webhook documentation to match multiple simultaneously
  active payment providers and exact webhook routes.
- Keep the one Swagger UI/docs surface behavior documented:
  - `/docs/` serves the UI.
  - `/docs/doc.json` serves the environment-selected specification.
  - Production serves the public specification.
  - Non-production environments serve the internal specification.

### Route, Swagger And Bruno Coverage

- Add a deterministic audit that compares registered HTTP routes with public
  and internal OpenAPI operations.
- Compare curated API routes with Bruno requests and detect stale Bruno routes.
- Require every unexplained method/path mismatch to fail verification.
- Maintain a small explicit exception list for intentional differences,
  including:
  - Browser redirects and provider callbacks that are intentionally absent from
    the curated Bruno collection.
  - Public versus internal Swagger filtering.
  - Swagger UI and specification-serving routes handled outside generated API
    annotations.
  - The multi-segment docs wildcard represented as a single `{path}` OpenAPI
    parameter.
- Validate final OpenAPI contracts for:
  - Session-cookie and CSRF security requirements.
  - Merge-patch media types and DTO schemas.
  - Multipart avatar field shape.
  - Status and response-body semantics.
- Integrate the audit into the Plan 5 release gate.

### Verification

- Regenerate the public and internal OpenAPI JSON and YAML specifications.
- Run the selected Swag version and normalization command, if still required,
  through `make docs`.
- Run the route/Swagger/Bruno coverage audit.
- Search Bruno environments for non-empty runtime token, session, grant, and
  identifier values.
- Validate both OpenAPI documents against the selected OpenAPI 3.1 schema or a
  maintained validator.
- Run `git diff --check`, `make test`, `make build`, `make docs`, and
  `golangci-lint cache clean && make lint`.

### Assumptions

- Swag remains the source generator unless testing proves that another existing
  project tool can replace it with less complexity.
- A custom normalizer is added only if the newest stable Swag v2 release cannot
  express the required contracts.
- The docs content wildcard is intentionally retained despite its OpenAPI
  representation limitation.
- Development payment-provider absence is intentionally omitted from Swagger
  and Bruno contracts.
- Bruno remains hand-curated for useful workflows rather than generated
  directly from OpenAPI.

## Plan 5: Integration Tests And Release Gate

### Summary

Add meaningful integration and contract coverage for the behavior established
in Plans 1 through 4, then provide one repeatable local verification gate.
Include the Go race detector because the remediation introduces
concurrency-sensitive transactions and state transitions. Do not add a CI/CD
pipeline, GitHub Actions, repository-wide secret scanner, or initial numeric
coverage threshold.

Run this plan after all implementation plans are complete.

### HTTP And API Contract Tests

- Add route-level contract tests using `httptest` and the real route wiring
  where practical.
- Verify registered methods and paths against the intended API surface.
- Verify public routes remain accessible without a session.
- Verify protected reads require a valid `session_id` cookie.
- Verify protected mutations require both a valid session and CSRF token.
- Verify only exact registered provider webhook routes bypass CSRF.
- Verify merge-patch endpoints:
  - Require `application/merge-patch+json`.
  - Preserve omitted fields.
  - Apply explicit `null` values where the contract permits them.
  - Reject unknown or model-only fields.
- Verify ordinary JSON endpoints retain `application/json` semantics and do not
  accidentally become merge-patch endpoints.
- Verify status and body contracts, including:
  - `204` responses have no response body.
  - Problem Details responses use the intended HTTP status, stable code, and
    media type.
  - Rate-limit responses include `Retry-After`.
- Verify public Swagger excludes internal-only browser and provider callback
  operations.
- Verify internal Swagger includes the intended internal operations.
- Verify OpenAPI security requirements match route authentication and CSRF
  behavior.
- Verify merge-patch and multipart request-body schemas match the final runtime
  contracts.
- Parse Bruno request files and compare their methods and paths with registered
  routes.
- Keep intentional route, Swagger, and Bruno differences in one small explicit
  exception list, including the multi-segment docs wildcard representation.

### Cross-Subsystem Regression Tests

- Keep the focused repository, service, middleware, handler, provider, and
  configuration tests required by Plans 1 through 3.
- Add cross-subsystem tests only where the complete workflow provides coverage
  that isolated unit tests cannot.
- Cover at least:
  - Magic-link and OAuth account provisioning creating user, profile, and free
    subscription atomically.
  - OAuth provisioning proceeding only with a provider-verified email.
  - Password reset accepting only its dedicated token purpose, replacing the
    password, consuming the reset grant, revoking old sessions, and creating one
    new session.
  - Authenticated password changes preserving the current session while
    revoking all others.
  - Invalid sessions clearing their cookie while repository or infrastructure
    failures preserve it.
  - Untrusted forwarding headers being unable to spoof the client IP used by
    the shared authentication limiter.
  - Concurrent aggregate state transitions being unable to double-advance or
    corrupt parent and child state.
  - Duplicate and stale payment events being unable to regress subscription
    state.
  - Payment lookup infrastructure failures remaining retryable.
  - Avatar replacement preserving the existing avatar when upload or database
    replacement fails.
  - Private-file presign failures never yielding a public or direct URL.
- Use SQLite-backed integration tests for transaction, rollback, ownership, and
  concurrency behavior where repository semantics are involved.
- Use deterministic fake providers and storage implementations for external
  failure injection. Do not depend on live Stripe, Resend, OAuth, or S3
  services.

### Local Verification Command

- Add a `make verify` target as the canonical developer-run release gate.
- Make it run, in a stable order:
  1. `git diff --check`.
  2. `go test ./...`.
  3. `go test -race ./...`.
  4. `make build`.
  5. `make docs`.
  6. The OpenAPI and route/Swagger/Bruno contract audit.
  7. `golangci-lint cache clean`.
  8. `make lint`.
- Keep the pinned tool installation in `make tools`.
- Make failures stop the target immediately and preserve actionable command
  output.
- Keep Docker verification separate because Docker may not be installed in
  every local environment.
- Keep or add `make docker-build` as the explicit container verification step.
- Document that final release verification includes `make docker-build` when
  Docker is available.

### Generated Documentation Review

- Regenerate public and internal OpenAPI JSON and YAML through `make docs`.
- Validate the generated specifications and run the contract audit as part of
  `make verify`.
- Require developers to review and commit the generated documentation diff when
  API contracts intentionally change.
- Before merging, run `make docs` from the intended final tree and confirm that
  a second generation produces no further changes.
- Do not add a CI-specific `git diff --exit-code` workflow because this project
  is not adding a CI/CD pipeline.
- Keep generated-file cleanliness as an explicit local release-review step,
  since a working tree may legitimately contain the generated changes during
  implementation.

### Test Coverage Reporting

- Generate a Go coverage profile as part of the test or verification workflow.
- Add a human-readable coverage summary command or Make target.
- Fail verification if the repository again has no Go tests or the coverage
  profile contains no tested statements.
- Require meaningful tests in the security, transaction, and contract-critical
  areas changed by Plans 1 through 4.
- Do not establish an initial global percentage threshold.
- Use the first complete remediation test suite as the baseline for selecting a
  defensible future threshold.
- Do not add low-value tests solely to increase a percentage.

### Explicitly Out Of Scope

- Do not add GitHub Actions or another CI/CD pipeline.
- Do not add Gitleaks or another repository-wide secret-scanning dependency.
- Do not add a project-owned regex-based secret scanner as a release gate.
- Do not add an initial minimum coverage percentage.
- Do not execute live provider calls or destructive external integration tests.

### Final Release Checklist

- Run:
  - `make tools`.
  - `make verify`.
  - `make docker-build` when Docker is available.
- Confirm:
  - All tests pass, including the race detector.
  - Coverage is nonempty and covers the critical remediation paths.
  - Build and clean-cache lint pass with zero findings.
  - Generated OpenAPI output is stable after a second `make docs`.
  - Route, Swagger, and Bruno coverage has no unexplained drift.
  - Bruno environments contain no checked-in runtime values as required by
    Plan 4.
  - The production image contains its required runtime content and Swagger
    specifications.
- Review the complete branch diff before merging.

### Assumptions

- Verification is intentionally developer-run rather than enforced by hosted
  automation.
- Maintainers will execute the complete release checklist before merging.
- Race-enabled tests are supported by the local Go toolchain.
- External providers are represented by deterministic fakes in automated tests.
- Coverage quality is evaluated by critical behavior and failure-path coverage,
  not only by a percentage.
