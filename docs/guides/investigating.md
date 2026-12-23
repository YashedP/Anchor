---
title: "Investigating"
description: "Find out what happened and why from recorded telemetry"
order: 36
---

# Investigating

Read this to answer what happened and why, without reading the code. It says
where each fact is, gives the steps for the usual questions, and lists every
name that is recorded. The rules for recording something are in
[Logging](../features/logging.md).

- **Traces say where the time went.**
- **Logs say what was decided and why.**
- **Metrics say how often.**
- **The database says what is true now.**

## Where Everything Is

| Store | Holds | Kept for (home lab) | Ask in |
| --- | --- | --- | --- |
| Loki | Every line the server printed | 30 days | LogQL |
| Tempo | One trace for each request and each job run that did something | 14 days | TraceQL |
| Prometheus | Counters and durations | 90 days | PromQL |
| The app's database | Current state, and a few times and counters | Until deleted | SQL |

The process is named the same everywhere: `boilerplate-api` for the server. In
an app it is `<product>-api`, `<product>-worker`, and so on (`OTEL_SERVICE_NAME`).
The nightly cleanup should have its own name, such as `boilerplate-cleanup`; if
its scheduled command does not set one, it uses the server's.

| Store | The process's name | The build |
| --- | --- | --- |
| Loki | the label `service_name`, and `service` in the line | `version` on `server starting` |
| Tempo | `resource.service.name` | `resource.service.version` |
| Prometheus | the label `service_name` | |

### From One To Another

| You have | Find | How |
| --- | --- | --- |
| A line | Its trace | `trace_id` on the line is the trace's id. `span_id` is the step it was written in |
| A trace | Its lines | Search Loki for the trace's id |
| A response a user reports | Its line and trace | The header `X-Request-ID` is `request_id` on lines and `request.id` on the span |
| A user's id | Their requests | `user_id` on lines, `user.id` on spans, `users.id` in the database |
| An e-mail address | The user's id | `SELECT id FROM users WHERE email = '...'` |
| A session | Its requests | `session_id`, `session.id`, `sessions.id` |
| An API key | Its requests | `api_key_id`, `api_key.id`, `api_keys.id`. The public part of the key itself, `ak...`, is `key_id` in a decision and `api_keys.key_id` |
| A Stripe event | What became of it | `event_id` on lines, `payment.event_id` on the span, `provider_events.event_id` |

Start most searches from these. Replace the service name and the value:

```logql
{service_name="boilerplate-api"} | json | trace_id="4bf92f3577b34da6a3ce929d0e0e4736"
```

```logql
{service_name="boilerplate-api"} |= "http request" | json | msg="http request" | user_id="<user id>"
```

```traceql
{ resource.service.name = "boilerplate-api" && span.user.id = "<user id>" }
```

`| json` turns nested fields into names with an underscore: the group
`decisions` with `blocked` in it becomes `decisions_blocked`.

## The Questions

### 1. Why Was This Request Refused Or Failed, And For Whom?

1. Find its line, by `request_id`, by user, or by route and status:

   ```logql
   {service_name="boilerplate-api"} |= "http request" | json | msg="http request" | status >= 400 | route="/v1/goals"
   ```

2. Read `problem_code` ([table](#problem-codes)). It names the rule. `limiter` names the rate limiter of a `429`. `user_id`, `session_id`, and `api_key_id` say who; none of them means nobody was signed in.
3. If the code is one that is vague on purpose (`unauthorized`, `invalid_token`, `invalid_refresh_token`, `invalid_email_code`, `checkout_pending`), the exact cause is a decision. It is in the `routine` group of the same line, or a `decision` line of the same trace:

   ```logql
   {service_name="boilerplate-api"} | json | trace_id="<trace id>" | msg="decision"
   ```

   Look the reason up in the [table of decisions](#decisions).
4. For `internal_error`, the same trace has one `unhandled api error` line at `ERROR` with `error_kind` and the cleaned text. A `request panicked` line stands in for the request line when the handler panicked.
5. `route` `unmatched` or `/{path...}` with a 404 is a path nobody serves. A 405 or 404 of that kind has no `problem_code`.
6. No line at all: CORS refused the origin before the request line. Only the span exists:

   ```traceql
   { resource.service.name = "boilerplate-api" && span.problem.code = "cors_origin_not_allowed" }
   ```

How often, and where:

```promql
sum by (http_route, http_response_status_code) (increase(http_server_request_duration_seconds_count{service_name="boilerplate-api", http_response_status_code=~"4..|5.."}[1h]))
```

```promql
sum by (limiter) (increase(rate_limit_refused_total{service_name="boilerplate-api"}[1h]))
```

If one limiter refuses many different people at once, check
`client.address_source` on their spans. Always `peer`, with the proxy's own
address in `remote_addr`, means that the proxy is not in the trusted list and
all users share one limit.

### 2. Why Could This Person Not Sign In, Or Why Were They Signed Out?

**Could not sign in.** Their failed requests have no `user_id`. Search by what is known:

- By address. The lines about codes and passwords have `email`:

  ```logql
  {service_name="boilerplate-api"} |= "<address>" | json | line_format "{{.msg}} {{.email_challenge_id}} {{.trace_id}}"
  ```

- By challenge. `sign-in code sent` and `password reset code sent` have `email_challenge_id`. The refused tries have the same id as `challenge_id`:

  ```logql
  {service_name="boilerplate-api"} |= "credential_rejected" | json | kind="credential_rejected" | challenge_id="<challenge id>"
  ```

| What you find | It means |
| --- | --- |
| `sign-in code sent`, no try after it | The mail was not read, or the browser never came back |
| `email_code_wrong` | A typing error; the fifth is `email_code_last_attempt`, and later tries are `email_challenge_not_live` |
| `routine` with `challenge_cookie_missing` on the request line | The code was entered in another browser than the one that asked |
| `api password login failed` | Wrong password, no such account, or an account without a password. The line does not say which of the first two, on purpose |
| `oauth authentication failed` with the error `oauth identity not linked` | The provider's address belongs to an account that never connected the provider |
| `issuer_unreachable` | Google did not answer. It stops everyone |

**Was signed out.** Find the session's end by user:

```logql
{service_name="boilerplate-api"} | json | user_id="<user id>" | msg=~"decision|refresh token reuse detected; session ended|session reached its refresh-token limit; session ended|password reset; sessions replaced|password changed; sessions replaced|session revoked"
```

- `session_row_gone` is where the browser learned of it, not why. The cause is earlier: one of the other lines, or none when the session was logged out from that browser or expired and was cleaned up.
- `refresh_token_reused` with `superseded_for_s`: somebody presented an old token. It is a theft, or a browser restored from a copy.
- `refresh_token_unknown` on a refresh: the session had ended before. The line has no user, because the token matches nobody.

What is left of their sessions:

```sql
SELECT id, created_at, last_seen_at, expires_at, ip_address, user_agent
FROM sessions WHERE user_id = '<user id>' ORDER BY last_seen_at DESC;
```

An ended session has no row. Open code challenges, with the tries so far:

```sql
SELECT id, purpose, failed_attempts, created_at, expires_at
FROM email_auth_challenges WHERE email = '<address>' ORDER BY created_at DESC;
```

Is it one person or everyone?

```promql
sum by (method, outcome) (increase(auth_attempts_total{service_name="boilerplate-api"}[1h]))
```

### 3. Did This E-Mail Go Out, And If Not, Why?

1. Look for the line of the send:

   ```logql
   {service_name="boilerplate-api"} |= "email sent" | json | msg="email sent" | to="<address>"
   ```

   It has the `type` and Resend's own `message_id`. The provider accepted it; what happened then is in Resend, under that id.
2. No line: the request's trace says why. A failed `send email` span has `error.type`, and the call below it has the status.

   ```traceql
   { resource.service.name = "boilerplate-api" && name = "send email" && status = error }
   ```

3. Not sent on purpose, or given up, is a `followup_skipped` decision:

   ```logql
   {service_name="boilerplate-api"} | json | msg="decision" | kind="followup_skipped"
   ```

   `reset_code_not_needed` answers most reports of a reset mail that never came: the address has no account, or an account without a password. The app told the person nothing, and the line does not have the address. Find it by time and by `remote_addr` on the request line with the same `trace_id`.
4. A failed notice (`notice_not_sent`) has its own warning with the error's text, and is counted on the request line as `decisions_followup_skipped`.

```promql
sum by (type, outcome) (increase(emails_sent_total{service_name="boilerplate-api"}[24h]))
```

### 4. Why Does This Subscription Not Match Stripe?

1. What the app believes, and the last event it applied:

   ```sql
   SELECT id, plan_id, status, provider, provider_customer_id, provider_subscription_id, current_period_end,
          cancel_at_period_end, latest_provider_event_at, latest_provider_event_id
   FROM subscriptions WHERE user_id = '<user id>';
   ```

   ```sql
   SELECT id, status, plan_id, interval, provider_session_id, expires_at, updated_at
   FROM checkout_reservations WHERE subscription_id = '<subscription id>';
   ```

2. Take the event's id from Stripe and look for it:

   ```logql
   {service_name="boilerplate-api"} |= "<evt_ id>" | json | line_format "{{.msg}} {{.outcome}} {{.kind}} {{.reason}}"
   ```

   ```traceql
   { resource.service.name = "boilerplate-api" && span.payment.event_id = "<evt_ id>" }
   ```

| What you find | It means |
| --- | --- |
| Nothing | It never arrived, or was refused before it could be read. Go to step 3 |
| `payment.outcome` `applied` | It changed the subscription. A later event may have changed it again |
| `duplicate_or_stale` with `event_duplicate` | The id was handled before. Search for its first arrival |
| `duplicate_or_stale` with `event_stale` | A newer event had been applied. It is `subscriptions.latest_provider_event_id`. With `reservation_settled`, the checkout was closed all the same |
| `subscription_unknown` | Neither the Stripe subscription, the customer, nor the metadata matches a row |
| `failed` | `stripe webhook processing failed` has the error. Stripe sends it again |

3. Refused webhooks. A steady stream of them while Stripe is delivering points to the configuration. Single ones can be strangers: anyone can post an unsigned, malformed, or old-dated request here:

   ```logql
   {service_name="boilerplate-api"} | json | msg="decision" | kind="event_ignored" | reason=~"signature_.*|payload_not_an_event"
   ```

   Compare with Stripe's own list of deliveries, which says whether a refused one was real:

   - `signature_mismatch` on every real delivery is a wrong webhook secret.
   - `signature_too_old` on every real delivery is a clock that is wrong. A single one is an old request sent again, or a stranger's.
   - `signature_missing`, `signature_malformed`, and a few `signature_mismatch` with no failed delivery at Stripe did not come from Stripe.

```promql
sum by (type, outcome) (increase(webhooks_received_total{service_name="boilerplate-api"}[24h]))
```

A checkout that is refused with `checkout_pending` has the decision
`another_plan_pending`, which ends when that checkout does, or
`paid_waiting_for_webhook`, which lasts until the webhook arrives.

### 5. Did Last Night's Cleanup Run, What Did It Do, And What Is Left?

1. When did it last succeed? In hours:

   ```promql
   (time() - max(last_over_time(job_last_success_seconds{job_name="database cleanup"}[3d]))) / 3600
   ```

2. What did it do? A run that found nothing has no trace.

   ```traceql
   { name = "database cleanup" } | select(span.job.outcome, span.cleanup.sessions_deleted, span.cleanup.objects_deleted, span.cleanup.objects_failed)
   ```

   A failed run has `job.outcome` `error` and `error.type`. **Its line, with the error's text, is not in Loki** when the command runs with `docker exec`: it is in the output of whatever started it.
3. What did it leave? `job.decisions.followup_skipped` on the root counts it. The events say what: `cleanup_limit_reached` with the `resource`, and `object_deletion_put_off` with the `count`. The next run goes on from there.
4. What waits now:

   ```sql
   SELECT count(*) AS waiting, max(attempt_count) AS most_tries, min(created_at) AS oldest, min(next_attempt_at) AS next_try
   FROM object_cleanup_jobs;
   ```

An object the app lost track of (`object_left_behind`) is not in that table, and
nothing tries again.

### 6. Why Was This Request Slow?

1. Find slow ones, and the trace of one:

   ```promql
   histogram_quantile(0.95, sum by (http_route, le) (rate(http_server_request_duration_seconds_bucket{service_name="boilerplate-api"}[15m])))
   ```

   ```traceql
   { resource.service.name = "boilerplate-api" && kind = server && duration > 1s }
   ```

2. Read the spans below the root:

| Longest part | It is |
| --- | --- |
| `SELECT ...`, `UPDATE ...` | A statement, or its wait for a lock on the same user |
| `sql.conn.begin_tx` and gaps before statements | Waiting for a connection. Compare `db_sql_connection_open` with the limit of 25 |
| `POST api.stripe.com` and the like | The other party. Several in a row are the client's own tries |
| `storage.get`, `storage.put` | The object store; `storage.attempts` over 1 means it was asked again |
| `wait constant_time_answer` | Deliberate: a password-reset answer always takes about a second |
| Nothing, just time on the root | Work without a span: password hashing (tens of milliseconds a time, more on a small machine), image work, or the client reading slowly |

`db.spans_refused` on the root means that the trace shows only the first 200
statements.

## What Is Recorded

A test compares each table below with the places in the code that record its
names (`internal/guidetest/investigating_test.go`). An entry with `<...>` in it
stands for many.

### Trace Roots

<!-- table: trace-roots -->

| Root span | When |
| --- | --- |
| `<METHOD> <route>` | Every request but `GET /health`, such as `GET /v1/goals/{id}`. The method alone when no route matched |
| `database cleanup` | Each run of `cmd/dbcleanup` that found something, failed, or was stopped |

Start-up and migrations have no trace.

### Spans Inside A Trace

<!-- table: spans -->

| Span | What |
| --- | --- |
| `<OPERATION> <table>` | A statement: `SELECT sessions`. The operation alone when no table can be named |
| `sql.<method>` | `sql.conn.begin_tx`, `sql.tx.commit`, `sql.tx.rollback`, and a statement of an unknown kind |
| `<METHOD> <host>` | An outside call: `POST api.stripe.com`, `POST api.resend.com`, `GET api.github.com`, `GET accounts.google.com` |
| `send email` | One e-mail; the call to Resend is below it |
| `add newsletter contact` | A newsletter sign-up at Resend |
| `storage.put`, `storage.get`, `storage.delete` | One object-storage operation, the client's own retries included |
| `wait <reason>` | A deliberate pause of 50 ms or more ([reasons](#wait-reasons)) |
| `delete expired sign-in data` | First step of the cleanup |
| `delete queued objects` | Second step of the cleanup |

### Span Attributes

<!-- table: span-attributes -->

| Attribute | On | Value | From |
| --- | --- | --- | --- |
| `service.name`, `service.version`, `deployment.environment.name` | The resource | The process, its build, `production` or `development` | app |
| `http.route` | Requests | The pattern, without the method | app |
| `http.request.method` | Requests, outside calls | The method; an unknown one is `_OTHER` | app |
| `http.response.status_code` | Requests, outside calls | The status | library |
| `http.response.aborted` | Requests | The handler cut the connection on purpose | app |
| `url.path` | Requests, outside calls | The path, under the [secret-path rule](../features/logging.md#secret-path-parameters) | app |
| `url.query` | Requests | Always `REDACTED` when there was one | app |
| `url.full` | Outside calls | The address without its query string | app |
| `server.address` | Requests, outside calls | The host | library |
| `client.address` | Requests | The client's checked address, as `remote_addr` on the line | library |
| `client.address_source` | Requests | `provider_header`, `forwarded_header`, `peer` (the connection itself), or `none` | app |
| `user_agent.original` | Requests | The browser's own words | library |
| `network.peer.address` | Requests | The other end of the connection: the proxy, when there is one | library |
| `http.request.body.size`, `http.response.body.size` | Requests | Bytes | library |
| `user.id`, `session.id`, `api_key.id` | Requests | Who made it | app |
| `request.id` | Requests | `X-Request-ID` | app |
| `problem.code` | Requests | Why it was refused or failed | app |
| `rate_limit.limiter` | Requests | The limiter behind a `429` | app |
| `payment.event_id`, `payment.event_type` | Webhooks | Stripe's id and type, once the signature was checked | app |
| `payment.outcome` | Webhooks | `applied`, `duplicate_or_stale`, `recorded`, `duplicate`, `ignored`, or `failed` | app |
| `request.decisions.<kind>`, `request.routine.<reason>` | Requests | How many decisions. `request.decisions_dropped` counts those not written | app |
| `job.outcome` | Jobs | `ok`, `error`, or `interrupted`. An `idle` run has no trace | app |
| `job.interrupted` | Jobs | A shutdown cut the run off | app |
| `job.decisions.<kind>`, `job.routine.<reason>` | Jobs | How many decisions, and `job.decisions_dropped` | app |
| `cleanup.batch_size`, `cleanup.max_batches` | `database cleanup` | The run's limits | app |
| `cleanup.auth_grants_deleted`, `cleanup.email_auth_challenges_deleted`, `cleanup.sessions_deleted` | `database cleanup` | Rows deleted | app |
| `cleanup.objects_attempted`, `cleanup.objects_deleted`, `cleanup.objects_failed` | `database cleanup` | Stored objects | app |
| `cleanup.auth_grants_limit_reached`, `cleanup.email_auth_challenges_limit_reached`, `cleanup.sessions_limit_reached`, `cleanup.objects_limit_reached` | `database cleanup` | More is left for the next run | app |
| `db.system.name` | Statements | `sqlite` or `postgresql` | app |
| `db.query.text` | Statements | The SQL with its placeholders, never a value | library |
| `db.operation.name`, `db.collection.name` | Statements | `SELECT`, and the main table | library |
| `db.spans_refused`, `client.spans_refused` | The root | Statements, or calls and waits, that ran and have no span | app |
| `db.bookkeeping_calls` | Jobs | Statements kept out of the trace on purpose | app |
| `email.type`, `email.message_id` | `send email` | What it is for, and Resend's id | app |
| `storage.bucket`, `storage.key`, `storage.bytes`, `storage.attempts` | `storage.*` | The object, its size, the tries | app |
| `client.operation` | Calls recorded by hand | The call's fixed name | app |
| `wait.reason`, `wait.interrupted` | Waits | Why, and whether it was cut short | app |
| `error.type` | Any failed span | The kind of error ([table](#error-kinds)) or the status | app |
| `kind`, `reason` | The event `decision` | The [decision](#decisions). Its facts are attributes beside them | app |

### The Request Line

One `http request` line at `INFO` for each request.

<!-- table: request-line -->

| Field | Value |
| --- | --- |
| `time`, `level`, `msg`, `service`, `env`, `trace_id`, `span_id` | On every line |
| `request_id` | The response's `X-Request-ID` |
| `method`, `status`, `duration_ms` | The request and its answer |
| `route` | The pattern without its method, or `unmatched` |
| `path_prefix` | The start of the path, only when no route of the app's own matched |
| `remote_addr` | The client's checked address |
| `problem_code` | Why it was refused or failed |
| `limiter` | The rate limiter of a `429` |
| `user_id`, `session_id`, `api_key_id` | Who made it, when known |
| `decisions` | A group: how many notable decisions of each kind |
| `decisions_dropped` | How many of those were not written |
| `routine` | A group: how many routine decisions of each reason |

### Decisions

A decision is a choice that is not an error and still changes the outcome. Every
one is an event named `decision` on the span it happened in, and is counted on
the root span, on the request line, and in the metric `decisions`.

- A **notable** one also has a `decision` line with `kind`, `reason`, and its facts. Those marked † have none, because a line of their own says it already, with more.
- A **routine** one fires on healthy work and has no line. Search the request lines for it, or the traces for its event:

  ```logql
  {service_name="boilerplate-api"} |= "refresh_token_unknown" | json | msg="http request" | routine_refresh_token_unknown > 0
  ```

  ```traceql
  { resource.service.name = "boilerplate-api" && event:name = "decision" && event.reason = "refresh_token_unknown" }
  ```

<!-- table: decisions -->

| Kind | Meaning | Notable reasons | Routine reasons |
| --- | --- | --- | --- |
| `credential_rejected` | A token, cookie, code or key was not accepted | Access token, and the request went on as anonymous: `access_token_unknown_key` (names a key the server does not have. For many people at once, a key was replaced without keeping the old one. The name is read before the signature is checked, so a forged cookie, or one from another environment, gives the same reason), `access_token_invalid` (any other check failed). API key, with the public `key_id` and the caller's `address`; the answer is "invalid_token" for all: `api_key_not_recognised` (no such key or a wrong secret, not told apart), `api_key_revoked`, `api_key_expired`, `api_key_suspended`, `api_key_not_yet_valid`, `api_key_address_not_allowed`. E-mail code, with `challenge_id` and `purpose`; the answer is "invalid_email_code" for all: `email_code_wrong`, `email_code_last_attempt` (wrong, and it was the last try), `email_challenge_not_live` (used, expired, out of tries, or never there), `pending_email_changed` (right code, but the account waits for another address) | `access_token_expired` (every five minutes for every browser), `bearer_malformed`, `api_key_malformed` (not in the shape of a key; with `key_id` and `address` when only the end is wrong), `refresh_cookie_missing`, `refresh_token_malformed`, `refresh_token_unknown` (its session has ended), `challenge_cookie_missing` (the code came from another browser), `reset_grant_missing`, `reset_grant_not_live` (used or expired), `oauth_code_missing` (the provider sent the browser back without a code; `provider_error` is "access_denied" when the person cancelled) |
| `session_ended` | The app ended a session, or found it already ended | Ended now: `refresh_token_reused` † (an old refresh token came back after `superseded_for_s` seconds), `refresh_limit_reached` †, `password_reset` †, `password_changed` †. Found ended, behind an access token that was still valid: `session_row_gone`, `user_gone` | None |
| `blocked` | A limit or a rule refused the work | `rate_limited` † (with `limiter` and `retry_after_s`), `another_plan_pending` (a checkout for another plan is open), `paid_waiting_for_webhook` (a checkout was paid and its webhook has not arrived) | `origin_not_allowed` (CORS, with the `origin_host`; there is no request line) |
| `event_ignored` | A provider's event was received and not applied | Not accepted: `signature_missing`, `signature_malformed`, `signature_mismatch`, `signature_too_old` (its time is checked before the signature, so anyone can cause it), `payload_not_an_event`. Accepted and not applied, with `event_id` and `event_type`: `event_stale` (a newer one was applied; `reservation_settled` when the checkout was closed all the same), `reservation_already_settled` (an expiry for a checkout that is no longer open; with its `status`), `event_type_unknown` †, `subscription_unknown` †, `not_about_a_subscription` † | `event_duplicate` (Stripe sent it again) |
| `followup_skipped` | A follow-up was not needed, not done or put off | `reset_code_not_needed` (no account, or one without a password: not told apart), `reset_code_not_delivered` †, `notice_not_sent` † (which `notice`), `newsletter_signup_failed` †, `object_deletion_put_off` † (the cleanup tries again; `count`), `object_left_behind` † (nothing tries again), `cleanup_limit_reached` † (which `resource`) | None |
| `followup_done` | A follow-up was done, where the answer must not show whether it was | None | `reset_code_emailed` (`password reset code sent` has it with the address) |
| `fallback_used` | The first method or value could not be used and another was | `refresh_token_recovered` † (the answer with the new token was lost on the way) | `refresh_token_in_grace` (another tab had just refreshed), `provider_email_unverified` (signed in by the provider's account alone), `subscription_matched_by_customer`, `subscription_matched_by_metadata` (not found by Stripe's subscription id) |
| `request_repeated` | The same work was asked for or done again | `expired_checkout_still_open` (past our time and open at Stripe: handed out again), `expired_checkout_replaced` (with `new_reservation_id`) | `checkout_reused` (with `age_s`), `refresh_state_changed` (another request changed the session first; which `attempt`), `address_changed_owner` (somebody signed up with the address in the same moment) |
| `treated_as_empty` | Nothing was there, and that counted as success | None | `logout_matched_no_session`, `provider_not_connected`, `avatar_not_there` |
| `record_set_aside` | Something that could not be read was left out | None | Content files, with `count` and the first `file`: `post_unreadable` (left out), `front_matter_unreadable` (shown without its title and the rest), `date_unreadable` (shown without a date). `content not loaded` and `content metadata not read` name all files once, when the list changes |
| `answer_reclassified` | One outcome was answered as another | `failed_after_session_ended` † (a failure answered `401` because the session is gone; the replaced `error_kind`), `issuer_unreachable` † (a failed check of an ID token counted as Google being down) | None |

### Problem Codes

`problem_code` on the line, `problem.code` on the span.

<!-- table: problem-codes -->

| Code | Status | Meaning |
| --- | --- | --- |
| `unauthorized` | 401 | Not signed in, or the session has ended. For the reset of a password: no live grant |
| `invalid_credentials` | 401 | Wrong password, or no such account |
| `invalid_email_code` | 401 | The code or its challenge was not accepted |
| `invalid_refresh_token` | 401 | The refresh token was missing or not accepted |
| `invalid_token` | 401 | The API key was not accepted |
| `recent_auth_required` | 403 | The last confirmation is too old |
| `invalid_csrf_token` | 403 | The CSRF header is missing or wrong |
| `cors_origin_not_allowed` | 403 | The origin is not in the list. No request line |
| `api_key_not_allowed` | 403 | An API key on a route that takes none |
| `insufficient_scope` | 403 | The API key does not have the route's action |
| `password_auth_unavailable` | 422 | The account has no password |
| `oauth_identity_not_linked`, `oauth_identity_already_linked`, `oauth_provider_already_connected`, `unsupported_oauth_provider` | 422 | The provider cannot be used or connected |
| `rate_limited` | 429 | A limiter refused it; see `limiter` |
| `bad_request` | 400 | The body or the query cannot be read |
| `validation_error` | 422 | A field is not valid. The answer names it; the line does not |
| `goal_not_found`, `entry_not_found`, `session_not_found`, `api_key_not_found`, `avatar_not_found`, `blog_post_not_found`, `docs_page_not_found`, `legal_page_not_found` | 404 | Not there, or not this user's |
| `goal_limit_reached` | 422 | The plan's limit of active goals |
| `goal_creation_conflict` | 409 | The plan changed in the same moment |
| `goal_already_completed`, `invalid_step`, `entry_incomplete` | 422 | The step does not fit the goal's state |
| `api_key_revoked` | 409 | A revoked key cannot be changed |
| `active_subscription` | 409 | There is a paid subscription already |
| `checkout_pending` | 409 | A checkout is open, or paid and waiting for its webhook |
| `billing_unavailable` | 503, or 404 for a webhook | Billing is off |
| `billing_portal_unavailable` | 422 | There is no Stripe customer yet |
| `unknown_payment_provider` | 404 | Webhook for a provider the app does not have |
| `payload_too_large` | 413 | Webhook body over the limit |
| `webhook_unreadable` | 400 | The webhook's body could not be read |
| `invalid_webhook_signature` | 400 | The webhook's signature was not accepted |
| `invalid_webhook` | 400 | Signed, and not usable |
| `webhook_failed` | 500 | The event could not be applied; Stripe sends it again |
| `client_closed_request` | 499 | The client went away |
| `internal_error` | 500 | A fault of ours. `unhandled api error` has it |

### Wait Reasons

<!-- table: wait-reasons -->

| Reason | Why |
| --- | --- |
| `constant_time_answer` | A password-reset answer is held to 1 to 1.25 s, so its time does not tell whether the account exists |

### Metrics

Prometheus also puts `service_name`, `job`, and `host` on each.

<!-- table: metrics -->

| Metric | In Prometheus | Labels | Values | From |
| --- | --- | --- | --- | --- |
| `http.server.request.duration` | `http_server_request_duration_seconds_bucket`, `_count`, `_sum` | `http.request.method`, `http.route`, `http.response.status_code`, `error.type` | A route no pattern matched is `unmatched` | library |
| `db.client.operation.duration` | `db_client_operation_duration_seconds_bucket`, `_count`, `_sum` | `db.operation.name`, `db.system.name` | Here the operation is the database package's method, such as `sql.conn.query`, and not `SELECT` | library |
| `db.sql.connection.*` | `db_sql_connection_open`, `db_sql_connection_wait_total`, ... | `db.system.name`, and `status` (idle, inuse) on some | The connection pool | library |
| `decisions` | `decisions_total` | `kind` | The kinds above, routine ones included. Never a reason | app |
| `auth.attempts` | `auth_attempts_total` | `method`, `outcome` | password, email_code, google, github, api_key, refresh; ok, refused, failed | app |
| `emails.sent` | `emails_sent_total` | `type`, `outcome` | The `type` of `email sent`, and newsletter_contact; sent, failed | app |
| `webhooks.received` | `webhooks_received_total` | `provider`, `type`, `outcome` | stripe; the seven types the app handles, other, unverified; as `payment.outcome`, and rejected | app |
| `rate_limit.refused` | `rate_limit_refused_total` | `limiter` | As `limiter` on the line | app |
| `wait` | `wait_seconds_total` | `reason` | The reasons above | app |
| `job.runs` | `job_runs_total` | `job.name`, `outcome` | ok, error, idle, interrupted | app |
| `job.duration` | `job_duration_seconds_bucket`, `_count`, `_sum` | `job.name`, `outcome` | | app |
| `job.last_success` | `job_last_success_seconds` | `job.name` | Unix time of the last run that ended well | app |

- `auth.attempts` counts a password-reset or recent-auth check nowhere, an OAuth callback only when its state was accepted and it was a sign-in, and a refresh only when it brought a token.
- A label's dots become underscores: `job_name`, `http_route`.
- `increase()` does not see the first count of a series after a start, because the series begins with it. For something rare, look at the counter itself, or count lines in Loki.
- `job_runs_total` of a command that is a new process each time starts at 1 on every run, so `increase()` shows nothing. Use `job_last_success_seconds`.

### Error Kinds

`error_kind` on lines, `error.type` on spans.

<!-- table: error-kinds -->

| Kind | Meaning |
| --- | --- |
| `timeout` | No answer in time |
| `canceled` | The caller went away, or the process stopped |
| `dns` | The host's name could not be resolved |
| `connection_refused`, `connection_reset`, `unexpected_eof` | The other side would not talk, or stopped |
| `tls`, `tls_certificate` | The secure connection failed, or its certificate is not trusted |
| `panic` | The code panicked |
| `sqlstate_<code>` | PostgreSQL's own code: `sqlstate_23505` is a unique constraint, `sqlstate_40001` a conflict of transactions |
| `sqlite_busy`, `sqlite_locked` | Another writer held the database |
| `sqlite_constraint`, `sqlite_constraint_check`, `sqlite_constraint_foreign_key`, `sqlite_constraint_not_null`, `sqlite_constraint_primary_key`, `sqlite_constraint_rowid`, `sqlite_constraint_trigger`, `sqlite_constraint_unique` | A rule of the schema |
| `sqlite_readonly`, `sqlite_full`, `sqlite_io_error`, `sqlite_cannot_open` | The file or the disk |
| `sqlite_corrupt`, `sqlite_not_a_database` | The file is damaged |
| `sqlite_error`, `sqlite_interrupt` | A wrong statement, or one that was stopped |
| `<status>` | An outside call was answered with that HTTP status |
| `<Go type>` | Any other error, by its type, such as `*errors.errorString` |

## What Is Not Recorded, And The Limits

Left out on purpose:

- **Credentials.** No token, code, key, cookie, reset grant, or header, and no address of a checkout or portal page. An API key appears as its public id.
- **Whether an account exists**, where a caller could learn it or a line would tie it to an address. `reset_code_not_needed` covers both of its causes and has no address. `api_key_not_recognised` does not say whether the key id exists.
- **Request and response bodies, headers, and query strings.**
- **Raw paths of secret routes.** `url.path` shows the pattern for a route with a secret parameter. This rests on the list of patterns and covers only that place in the path ([the rule and its limits](../features/logging.md#secret-path-parameters)).
- **An error's text on a span.** It is on the line of the same trace.
- **Why a webhook that was refused was sent.** Its content is not to be believed, so not even its event id is kept.
- **How many sessions a password change or reset ended.**

Limits to know when reading:

| Limit | What you see |
| --- | --- |
| A request records at most 200 statements, and 50 outside calls and waits, the last 10 only for failed or slow ones. The cleanup: 200 and 100 | `db.spans_refused`, `client.spans_refused` on the root |
| A request or a run writes at most 50 decisions, and the same kind and reason 3 times | `decisions_dropped`. The totals and the metric count all |
| A routine decision has no line | The `routine` group on the request line; its event, at most 3 for each reason |
| A run that found nothing has no trace | Only `job_runs_total{outcome="idle"}`. A decision line of such a run would name a trace that does not exist |
| A wait under 50 ms has no span | It is in `wait_seconds_total` |
| A request that a middleware ended before the request line | Only the span |
| `GET /health` | Nothing at all |
| Anyone can send a `traceparent` header | One trace can hold requests of strangers |
| A process that was killed | Its last seconds of traces and metrics are lost, and an unfinished job's trace |
| The collector was down | The time has lines, read later from Docker's files, and no traces or metrics |
| The cleanup's lines | Not in Loki when it is run with `docker exec` |

## Extending This Guide In An App

This file comes from the boilerplate. Add to it, so that a merge stays small:

1. **Names.** Change `boilerplate-api` to the app's processes in "Where everything is", and say which process does what.
2. **Questions.** Add the app's own under "The questions", each with the steps and a query for each step. Run every query once.
3. **Tables.** Put the app's rows in a table of its own below the template's, with the same mark on the line before it. All tables with one mark are read as one:

   ```markdown
   <!-- table: decisions -->
   ```

   A kind the template has too gets a second row, with only the app's reasons.
4. **The test.** `internal/guidetest/investigating_test.go` compares the tables with the code. Call `decision.Configure` with the app's vocabulary at its start. Name the app's own helpers in `ProblemCalls`, `SpanCalls`, and `AttributeCalls` when they are given a problem code, a span's name, or an attribute's key. If the app keeps its tables in another file, add it to `Files` and `Guides`.
5. **Removed parts.** Take out the rows of what the app removed, and list the reasons nothing gives any more in `decision.Config.Without`.
6. **What is left out.** Add what the app does not record, and why, such as an address that holds a personal id.
