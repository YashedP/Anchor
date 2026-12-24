---
title: "Investigating"
description: "Find out what happened and why from recorded telemetry"
order: 36
---

# Investigating

Read this to answer what Anchor did and why, without reading the code: why a
notification was late, why it never came, why a phone rang twice. It says where
each fact is, gives the steps for the usual questions, and lists every name that
is recorded. It needs no other document.

- **Traces say where the time went.**
- **Logs say what was decided and why.**
- **Metrics say how often, and what waits now.**
- **The database says what is true now, and keeps each notification's history.**

## Where Everything Is

| Store | Holds | Kept for | Ask in |
| --- | --- | --- | --- |
| Loki | Every line the server printed | 30 days | LogQL |
| Tempo | One trace for each request, and for each piece of background work that did something | 14 days | TraceQL |
| Prometheus | Counters, durations, and how much waits | 90 days | PromQL |
| The app's database | Notifications with their events, deliveries and attempts; rules; settings | Until deleted | SQL |

One process, `anchor-api`, does everything: the API, and four loops that never
stop.

| Loop | Every | It |
| --- | --- | --- |
| Scheduler | 30 s | Turns due Automations and Reminders into notifications |
| Sweeper | 10 s | Turns due prompts of notifications into deliveries, or decides against it |
| Dispatcher | 1 s | Sends **one** delivery to Pushover, one at a time |
| Reconciler | 30 s, and on each Pushover callback | Asks Pushover about Emergency receipts, and cancels those no longer wanted |

The cleanup, `/app/dbcleanup`, is a process of its own. It is meant to run every
hour, and nothing in the app starts it: [question 11](#11-did-the-last-cleanup-run-what-did-it-do-and-what-is-left)
says what is known. It uses the server's name unless its command sets
`OTEL_SERVICE_NAME`, so select it with `service_name=~"anchor.*"`. Other apps on the
same collector have a job of the same name.

A line is in Loki within seconds, a trace within about ten. Metrics leave once a
minute, so the last minute is not in Prometheus yet.

| Store | The process's name | The build |
| --- | --- | --- |
| Loki | the label `service_name`, and `service` in the line | `version` on `server starting` |
| Tempo | `resource.service.name` | `resource.service.version` |
| Prometheus | the label `service_name` | |

Every time in the database, in a fact and on a span is UTC.

### The Words

- A **rule** is an Automation or a Reminder. A Reminder is `one_time`, `birthday` or `expiration`. Both are rows of `notification_rules` with the same `rule_id`.
- A **notification** comes from a rule or from another service's API call (`origin` is `automation`, `reminder` or `api`).
- A **prompt** is one time it asks for attention. A **delivery** is one prompt on its way to Pushover, numbered by `cycle`. An **attempt** is one call to Pushover for it.
- An `emergency` rings until it is acknowledged; Pushover does that by itself for up to 30 minutes and gives a **receipt**. `important` and `routine` prompts are repeated by Anchor.

### From One To Another

A notification's life is **several traces**, one for each step, joined by its id.
A search for the id finds all of them.

| You have | Find | How |
| --- | --- | --- |
| A notification's id | Every step of it | `notification_id` on lines, `anchor.notification_id` on spans, `notifications.id` |
| "The reminder about X, this morning" | Its id | [The first SQL below](#find-the-notification). Its title and text are only in the database |
| A delivery's id | Its attempts | `delivery_id`, `anchor.delivery_id`, `notification_deliveries.id` |
| A rule's id | Its runs | `rule_id`, `anchor.rule_id`, `notification_rules.id` |
| A line | Its trace | `trace_id` on the line. `span_id` is the step it was written in |
| A trace | Its lines | Search Loki for the trace's id, [with its leading zeros](#searching) |
| A receipt callback | The work it caused | `anchor.request_trace_id` on `anchor.reconciler` and its receipts is the callback's trace |
| A response a caller reports | Its line and trace | The header `X-Request-ID` is `request_id` on lines and `request.id` on the span |
| Another service's trace | What Anchor did with its call | The same trace: Suzu, Tesla Charger and SpotiNotifs send `traceparent` |
| A user's id | Their requests and their work | `user_id`, `user.id`, `users.id` |
| An API key | Its requests | `api_key_id`, `api_key.id`, `api_keys.id`. The public part of the key, `ak...`, is `key_id` on the line of a refused request, in a decision and in `api_keys.key_id` |
| An API key | The service that uses it, without the database | [The query below](#from-a-key-to-its-service): the trace's root is the caller's, so the result's `rootServiceName` is its name, such as `suzu-worker`, and `rootTraceName` the job of its that sent it |
| A tick of the scheduler, sweeper or reconciler | What it worked on | `anchor.tick_trace_id` on `anchor.scheduler.rule`, `anchor.sweeper.notification` and `anchor.reconciler.receipt` is the trace id of the tick. Each has a trace of its own |

Start most searches from these:

```logql
{service_name="anchor-api"} |= "<notification id>" | json | line_format "{{.time}} {{.msg}} {{.kind}} {{.reason}} {{.state}} {{.action}}{{if .due_at}} due {{.due_at}}{{end}}{{if .until}} until {{.until}}{{end}}{{if .attempt}} attempt {{.attempt}}{{end}}{{if .queued_seconds}} queued {{.queued_seconds}}s{{end}}{{if .queued_ms}} ({{.queued_ms}}ms){{end}}{{if .next_prompt_at}} next prompt {{.next_prompt_at}}{{end}} {{.trace_id}}"
```

```traceql
{ resource.service.name = "anchor-api" && span.anchor.notification_id = "<notification id>" } | select(span.outcome, span.anchor.reason, span.anchor.lag_seconds)
```

```logql
{service_name="anchor-api"} | json | trace_id="<trace id>"
```

#### From A Key To Its Service

Read `rootServiceName` and `rootTraceName` of each result, and open one for the
caller's own spans:

```traceql
{ resource.service.name = "anchor-api" && kind = server && span.api_key.id = "<api key id>" } | select(span.http.route, span.http.response.status_code, span.anchor.notification_id)
```

A caller that sends no `traceparent` is not in the trace, and the root is then
`anchor-api` itself. The name the owner gave the key is only in `api_keys.name`.

#### From A Tick To Its Items, And Back

```traceql
{ resource.service.name = "anchor-api" && span.anchor.tick_trace_id = "<trace id of the tick>" } | select(span.outcome, span.anchor.rule_id, span.anchor.notification_id)
```

The other way, `anchor.tick_trace_id` of the item is the tick's trace: open it. A
delivery has none, because each run of the dispatcher takes one delivery and is one
trace. Items of [older builds](#lines-from-older-builds) have no such attribute and
have to be matched by time: an item begins after its tick and ends before it. Look
for the `anchor.scheduler` trace that began at most 30 s before the item, or the
`anchor.sweeper` one at most 10 s before.

### Searching

- `| json` turns nested fields into names with an underscore: the group `decisions` with `prompt_deferred` in it becomes `decisions_prompt_deferred`.
- **Tempo's search results drop leading zeros of a trace's id.** Put zeros in front until it has 32 characters before you search Loki for it. A span's id has 16.
- Tempo leaves `durationMs` out of a result for a trace of under 1 ms.
- `network.peer.port` with `network.peer.address` is one connection: requests with the same pair, close in time, came over it. Behind a proxy it is the proxy's connection, which several clients can share.

### Find The Notification

```sql
SELECT id, origin, rule_id, title, state, created_at, due_at
FROM notifications
WHERE user_id = '<user id>' AND created_at >= '<from time>' AND created_at < '<to time>'
ORDER BY created_at;
```

Then read it, and everything that was sent for it. This pair of queries answers
most of the first three questions:

```sql
SELECT id, origin, rule_id, state, state_changed_at, due_at, created_at, deadline_at, snoozed_until, next_prompt_at,
       prompt_count, current_urgency
FROM notifications
WHERE id = '<notification id>';
```

```sql
SELECT d.cycle, d.id AS delivery_id, d.state, d.created_at AS queued_at, a.attempt_number, a.started_at, a.finished_at,
       a.outcome, a.http_status, a.safe_error_code, d.next_attempt_at, d.accepted_at, d.expires_at, d.acknowledged_at,
       d.canceled_at, d.provider_receipt IS NOT NULL AS receipt_open
FROM notification_deliveries d
LEFT JOIN notification_delivery_attempts a ON a.delivery_id = d.id
WHERE d.notification_id = '<notification id>'
ORDER BY d.cycle, a.attempt_number;
```

```sql
SELECT occurred_at, event_type, actor_type, details
FROM notification_events
WHERE notification_id = '<notification id>'
ORDER BY occurred_at, id;
```

- `next_prompt_at` keeps its last value after a notification has ended. Read it only while `state` is `queued`, `active` or `snoozed`.
- Deleting an Automation deletes its notifications, deliveries and events with it. Deleting a Reminder keeps them, without their `rule_id`.
- An event never says **why**. Four rules write `missed`. The reason is a [decision](#decisions).

### Without The Database

The lines hold most of it. For one notification, its whole life in order:

```logql
{service_name="anchor-api"} |= "<notification id>" | json | msg=~"Anchor notification .*|Anchor delivery .*|decision" | line_format "{{.time}} {{.msg}} {{.kind}} {{.reason}} {{.state}} due {{.due_at}} until {{.until}} attempt {{.attempt}} {{.queued_ms}}ms {{.trace_id}}"
```

To find the notification first, list all of a period: [question 15](#15-what-happened-in-this-period).

| In the database | On a line |
| --- | --- |
| `due_at`, `origin`, `rule_id` | `Anchor notification created` |
| `created_at` | The time of `Anchor notification created` |
| `queued_at` of a `cycle` | The time of `Anchor delivery queued` with that `cycle` |
| `started_at` of an attempt | No line. The start of the `anchor.delivery` trace |
| `outcome`, `finished_at` of an attempt | `Anchor delivery accepted`, `Anchor delivery retry scheduled`, `Anchor delivery failed`, with `attempt` |
| `state`, `state_changed_at` at the end | `Anchor notification ended`, with `state` and `reason`. A run that was completed early, or a notification that was created suppressed, has its `state` on `Anchor notification created` already |
| `next_prompt_at` after a deferral | `until` on the decision `prompt_deferred` |
| An owner's quiet hours | `quiet_hours` on the decision `prompt_deferred`, as they were then |
| A rule's `next_due_at` | `anchor.next_due_at` on its last `anchor.scheduler.rule` trace, or `next_due_at` on `Anchor automation run completed early`, whichever is later. A change of the rule since then is not in it |

Only the database has:

- a notification's title and text, a rule's name, and the name of an API key;
- each rule's schedule, whether it is paused, and its `next_due_at` now;
- an owner's settings now, their timezone among them. Before the build that [added `quiet_hours`](#lines-from-older-builds) to the deferral, their quiet hours too;
- the final state of a notification that ended before `Anchor notification ended` was written;
- how many expired rows wait for the cleanup;
- everything older than the 30 days of the lines.

### When A Metric Shows Nothing

| Answer | It means |
| --- | --- |
| Nothing | No such series in that time: it was not counted once since the server started, or its first count is less than two samples old |
| 0 from `increase()` | The series exists and did not grow, **or its only count was its first**: `increase()` and `rate()` compare samples, and a series begins with its first count already in it |
| `NaN` from `histogram_quantile()` or a division | The series exists and nothing was observed in that time |

So **something that happened once since the server started shows 0, or nothing**, and
every number from `increase()` can be one too low for each new series. For Anchor
that is most refusals, every ending that is rare, and the few automations of a day.
Each query below that this affects has the counter itself beside it: how often since
the server last started. It goes back to 0 at every deploy.

**A percentile of a few observations misleads.** `histogram_quantile()` guesses a
place inside a bucket: one single run that was 24 s late is shown as 29.25 s. Look
at the histogram's `_count` first. Under about twenty, use the mean, `_sum` divided
by `_count`, or read the exact values from the traces.

For one stretch of time, count lines in Loki:

```logql
sum by (route, status) (count_over_time({service_name="anchor-api"} |= "http request" | json | msg="http request" | status >= 400 [1h]))
```

### Lines From Older Builds

The line `server starting` has the build in `version`.

- Before commit `63473b2f` of 23 December 2026 the request line had the raw `path` and no `route`, and of the four loops only the dispatcher had traces.
- Before the build that writes `Anchor notification ended`, which came after `84a9b81a`, a delivery's trace said `active` in `anchor.notification.state` although an `inform` notification had ended as `sent`, a sweeper's said the state before its work, and the lines and traces had no `queued_ms`, `prompts_again`, `quiet_hours` on a deferral, `anchor.tick_trace_id`, or `Anchor automation run completed early`. A search for `Anchor notification ended` that finds nothing for a time with deliveries tells such a build.
- Before `53d85161` of the same day there were no decisions, no backlog gauges, and no counters of what was created, ended, sent or refused.
- The change after that is told by the line of a refused request: with no `credential` it is from before it. The line gained `route_match`, `credential`, `key_id` and `content_type`; the router's own 404 and 405 a `problem_code`; and a refused origin its line. Before it, `path_prefix` was the first segment of any unknown path; a request refused before the router had no `http.route` on its span and `unmatched` in the metric; and the lines `csrf validation failed` and `rate limit exceeded` called the address `ip`.

- Builds up to `30be0d95` of 24 December 2026 sent a burst in a random order, and saved Pushover's acceptance of an `inform` notification and its end `sent` one after the other: cut off between the two, it was sent again after its repeat time, as a second `cycle`. Rows such a build left open are finished without a send by the next sweeper tick, with the decision `already_accepted`.

## The Order Of The Checks

A request passes these in order, and the first that refuses it ends it. So the
code says what was wrong first, not all that was wrong: a service that posts a
notification to a misspelled address gets `invalid_csrf_token`, because its key is
only read on a route that exists. `route_match` says what the router would have
found: here `unknown_path`.

<!-- table: checks -->

| Check | Who has to pass | Refused with | What the caller gets |
| --- | --- | --- | --- |
| 1. The origin (CORS) | Requests with an `Origin` header, except `/.well-known/` | `cors_origin_not_allowed` | Plain text, without `X-Request-ID`. A preflight of an allowed origin is answered here with 204, and has a span and no line |
| 2. The API key | Requests with `Authorization: Bearer` to a route that exists, except `/.well-known/`. Automations, Reminders, notifications, the birthday policy, the settings, the dashboard and `/v1/me` take keys. A route that takes none refuses at once and never checks the key | `api_key_not_allowed`; on a route that takes keys `invalid_token`, or `rate_limited` with a `limiter` in `api_key_...` | A problem document |
| 3. The CSRF token | Every method but `GET`, `HEAD`, and `OPTIONS`; not `/webhooks/`, not the response links under `/v1/notification-responses/`, and not a request with a good API key. Unknown paths have to pass too | `invalid_csrf_token` | A problem document under `/v1/`, else plain text |
| 4. The session's cookie | Nobody: a bad one makes the request anonymous | Nothing. A `credential_rejected` decision says why | |
| 5. The router | Everybody | `unknown_path`, `method_not_allowed` | Plain text: `404 page not found`, `Method Not Allowed` |
| 6. Who is asking | Routes that need a caller, a recent sign-in, or an action of the key. Not response links and receipt callbacks | `insufficient_scope`, `unauthorized`, `recent_auth_required` | A problem document |
| 7. The route's own limit | Sign-in routes; changes to Reminders (`reminder_management`), completing a next run early (`owner_action`), response links (`response_link`), receipt callbacks (`receipt_callback`) | `rate_limited` with a `limiter` | A problem document; plain text for `/auth/...` |
| 8. The handler | Everybody left | Every other code, such as `bad_request`, `validation_error`, `idempotency_conflict`. A response link's token and a callback's id are checked here: `response_link_invalid`, `response_link_expired`, `callback_not_found` | A problem document, for a callback too |

- Each refusal is on one `http request` line at `INFO` and on the request's span, as `problem_code` and `problem.code`. Its route is on the line, the span, and the metric, whichever check refused it.
- `api_key_not_allowed` says nothing about the key. `credential` says what was sent: `api_key` is something in the shape of this app's keys, real or not, and `key_id` is its public part.
- Two limits act in or after the handler: refused refresh tokens, and logouts that match no session.
- A response link's token travels in a header of its own and is no `credential`: such a request has `none`, or the cookie its browser sent along.
- A 404 with a `route` that begins with `/docs/` is a page of the API reference that does not exist. It is plain text and has no `problem_code`.

**What the caller sees.** `content_type` on the line tells the two kinds of answer
apart. `application/problem+json` is a problem document, with the same `code` as
`problem_code`. `text/plain` is a sentence without the code. No `content_type` is
an answer without a body, or a client that had gone. A caller is never told what
a decision says.

## The Questions

### 1. Why Was This Notification Late?

**What is normal.** A tick is waited for at every step, so nothing is instant:

| Made by | From | To Pushover's yes | It waits for |
| --- | --- | --- | --- |
| A service's API call | Its creation | About 3 to 15 s | The sweeper's tick, up to 10 s; the dispatcher's, up to 1 s; the call itself. In a burst one more second or so for each one before it |
| An Automation or Reminder | Its `due_at` | Up to about 45 s | The scheduler's tick, up to 30 s, and then the same |

In the night to 24 December 2026 the median over 21 deliveries was 7.0 s.

1. Run the pair of queries above and compare the times, or read them from the lines ([without the database](#without-the-database)). The largest gap is the cause's place:

   | Gap | From the lines | It is | Go to |
   | --- | --- | --- | --- |
   | `due_at` to `created_at` | `due_at` on `Anchor notification created` to that line's time | The scheduler's tick, up to 30 s. More: it was late, or the server was down | Step 2 |
   | `created_at` to the first `queued_at` | `Anchor notification created` to the first `Anchor delivery queued` | Up to 10 s is the sweeper's tick. More is a prompt that was put off | Step 3 |
   | `queued_at` to the first `started_at` | `Anchor delivery queued` to the start of the `anchor.delivery` trace | A queue: one delivery leaves each second, [in this order](#the-order-of-the-queue). Or the delivery was held | Step 4 |
   | Between attempts | `Anchor delivery retry scheduled` to the next line with a higher `attempt` | Retries | Step 5 |
   | `started_at` to `finished_at` | The length of `pushover.send` and of `wait provider_slot` in the trace | Pushover was slow, or both of Anchor's two calls at once were busy | Step 6 |
   | A `cycle` much later than the one before | `Anchor delivery queued` with a higher `cycle` | The repeat interval, a snooze, or the completion grace | Step 3 |

2. **The scheduler.** The rule's run has when it was due and how late it began:

   ```traceql
   { resource.service.name = "anchor-api" && name = "anchor.scheduler.rule" && span.anchor.notification_id = "<notification id>" } | select(span.anchor.due_at, span.anchor.lag_seconds, span.outcome)
   ```

   Under 30 s is one tick. If it is more, look for a restart, and for a rule that ended the ticks ([fault 1](#fault-1-one-bad-rule-stops-the-scheduler)):

   ```logql
   {service_name="anchor-api"} | json | msg=~"server starting|server stopped"
   ```

   ```promql
   histogram_quantile(0.95, sum by (rule_kind, le) (increase(anchor_scheduler_lag_seconds_bucket{service_name="anchor-api"}[1d])))
   ```

   `NaN` means that no rule was worked on in that time, or only the first of its kind; nothing, that none was since the server's start ([why](#when-a-metric-shows-nothing)). How many the percentile stands for, and their mean, since the start:

   ```promql
   sum by (rule_kind) (anchor_scheduler_lag_seconds_count{service_name="anchor-api"})
   ```

   ```promql
   sum by (rule_kind) (anchor_scheduler_lag_seconds_sum{service_name="anchor-api"}) / sum by (rule_kind) (anchor_scheduler_lag_seconds_count{service_name="anchor-api"})
   ```

3. **A prompt that was put off** has a `prompt_deferred` decision that says by what, and `until` when:

   ```logql
   {service_name="anchor-api"} |= "<notification id>" | json | msg="decision" | kind="prompt_deferred"
   ```

   | `reason` | It means |
   | --- | --- |
   | `quiet_hours`, `delivery_window`, `quiet_hours_and_delivery_window` | The owner's settings, or the notification's own window, allowed nothing earlier. `quiet_hours`, such as `22:00-06:00`, and `delivery_window` beside it are the settings that decided, in local time. An Emergency is never put off |
   | `completion_grace` | It was acknowledged but has to be completed, so it comes back at `until`. It has no `decision` line: `Anchor emergency receipt acknowledged` or `Anchor notification answered` has `next_prompt_at` |

   **Did it go out afterwards?** The same id goes on after `until`: search for it again from that time on. Expect `Anchor delivery queued` within 10 s after `until`, then `Anchor delivery accepted` with `cycle` 1. Several that were put off to the same `until` leave one after another, about a second apart:

   ```text
   03:12:41  Anchor notification created   queued
   03:12:47  decision                      prompt_deferred quiet_hours, until 10:00:00, quiet_hours 22:00-06:00
   10:00:06  Anchor delivery queued        cycle 1
   10:00:08  Anchor delivery accepted      cycle 1, attempt 1
   ```

   No `queued` line after `until` means that the sweeper did not reach it, that it ended in the meantime (`Anchor notification ended`), or that it was put off again (a second `prompt_deferred`).

   A snooze is an answer of the owner's: the event `snoozed`, and `snoozed_until`. On a line it is `Anchor notification answered` with `action` `snooze`. A Reminder's calendar steps are in `notifications.schedule_state`.
4. **The queue.** `queued_ms` on `Anchor delivery accepted` is the time from the queue to Pushover's yes, and `anchor.delivery.queued_ms` on the trace is the same number. Both are missing when the delivery was queued before the server's last start, or while the server already remembered 1,000 others queued within the hour before: it remembers no more. The two older numbers come from whole seconds and can be one off: `queued_seconds` on the line is up to Pushover's yes, `anchor.delivery.queued_seconds` on the trace up to the moment the dispatcher took it. Was the delivery held?

   ```logql
   {service_name="anchor-api"} |= "<notification id>" | json | msg=~"Anchor queued delivery.*|Anchor held delivery resumed"
   ```

   If not, others were before it. **The gauges do not show a short queue:** they are measured once a minute, and one that fills and empties in between reads 0 all night. For a wait of seconds, look at `queued_ms` of the deliveries around it, in the order they left:

   ```logql
   {service_name="anchor-api"} |= "Anchor delivery accepted" | json | msg="Anchor delivery accepted" | line_format "{{.time}} {{.delivery_id}} {{.urgency}} waited {{.queued_ms}}ms {{.notification_id}}"
   ```

   For a wait of minutes, how much waited in the 15 minutes up to then. The number after `@` is that time in Unix seconds:

   ```promql
   max by (queue) (max_over_time(anchor_backlog_items{service_name="anchor-api", queue=~"deliveries_.*"}[15m] @ 1798099200))
   ```

   Counted back from now, the same for 6 hours ago is `[15m] offset 6h`. Without either, the query is about the last 15 minutes.

5. **Retries.** Each failed attempt has one line with what set the delay:

   ```logql
   {service_name="anchor-api"} |= "<notification id>" | json | msg="Anchor delivery retry scheduled" | line_format "attempt {{.attempt}} {{.safe_error}} ({{.error_kind}}) next {{.next_attempt_at}} by {{.retry_rule}}"
   ```

   `backoff` is Anchor's own: 5 s, 30 s, 2 min, 5 min, about 15 min, about 30 min, then about hourly. `retry_after` is what Pushover asked for. `quota` is a used-up monthly quota, tried again about hourly.
6. **Pushover.** Open the delivery's trace. `pushover.send` is the call; `wait provider_slot` before it is the wait for one of Anchor's two calls at once. Was it slow for everyone?

   ```promql
   histogram_quantile(0.95, sum by (operation, le) (increase(anchor_provider_duration_seconds_bucket{service_name="anchor-api"}[1h])))
   ```

   `NaN` means that there was no call in that time, and nothing that there was none since the server's start ([why](#when-a-metric-shows-nothing)). How many calls there were, and their mean, since the start:

   ```promql
   sum by (operation, outcome) (anchor_provider_duration_seconds_count{service_name="anchor-api"})
   ```

   ```promql
   sum by (operation) (anchor_provider_duration_seconds_sum{service_name="anchor-api"}) / sum by (operation) (anchor_provider_duration_seconds_count{service_name="anchor-api"})
   ```

#### The Order Of The Queue

The dispatcher takes, among the deliveries that are due:

1. the most urgent first: `emergency`, then `important`, then `routine`, by the notification's urgency now;
2. of the same urgency, the one whose attempt was due first (`next_attempt_at`; for a first attempt, the start of the sweeper's tick that queued it);
3. of those, the one whose notification was created first (`created_at`);
4. of those, the one with the smallest notification id.

All these times are whole seconds, and the notification id settles what they leave
open: it begins with the time in milliseconds, and each one the server makes is
greater than the one before. So **a burst of one urgency reaches the phone in the
order Anchor created it in**, also within one second. The sweeper takes its batches
in the same order: urgency, due time, `created_at`, id. It is not the order in these
cases:

- Requests made at the same time have no order of their own; the ids say which one Anchor took first.
- One that failed waits for its next attempt, and the others pass it.
- Of two that builds up to `30be0d95` created in the same second, either can be first: their ids are random.

After ten urgent ones in a row the oldest delivery of any urgency has a turn
(`anchor.delivery.claim_order` `oldest_first`): the same order without step 1.

### 2. Why Was It Never Delivered, Or Why Did It End Missed, Suppressed Or Failed?

Without the database, its end is on a line, and the `reason` there is the first
part of the answer:

```logql
{service_name="anchor-api"} |= "<notification id>" | json | msg="Anchor notification ended" | line_format "{{.time}} {{.state}} {{.reason}} {{.trace_id}}"
```

Without such a line it is one of these:

| It is | How to tell |
| --- | --- |
| Still open | None of the others. Its last line is one of a prompt, a delivery or an answer that did not end it |
| A run that the owner completed early | `Anchor notification created` has `state` `completed`, and `Anchor automation run completed early` has the same `notification_id` |
| Deleted with its Automation, or with the account | A later decision `gave_up` with `automation_deleted` and the `rule_id` of its `created` line, or with `account_deleted` and its `user_id`. The row is gone too |
| One of more than 100 that a single change of the owner's ended | A later decision with a `count` over 100: `pause_started` or `credentials_cleared` for its `user_id`, `reminder_changed` or `reminder_deleted` for its `rule_id`. Only the first 100 have a line, and which those are is not said: without the database, any that was open then and has no line of its own is one of them. An Emergency is not ended by a pause |
| From an older build | Its time is [before the line was written](#lines-from-older-builds) |

1. Is there a row, or a line `Anchor notification created` with its id? If not, go to [question 4](#4-a-service-says-it-sent-a-notification-what-did-anchor-do-with-it) (a service sent it) or [question 5](#5-why-did-this-automation-or-reminder-not-fire-or-fire-at-that-time) (a rule should have).
2. Read `state`, in the row or on `Anchor notification ended`, and take the reason from the decision:

   ```logql
   {service_name="anchor-api"} |= "<notification id>" | json | msg="decision" | kind=~"notification_missed|notification_suppressed|gave_up|prompt_skipped|delivery_held"
   ```

   | `state` | Look for | It means |
   | --- | --- | --- |
   | `missed` | `notification_missed` | `deadline_passed` before it was answered; `deadline_passed_in_queue` before it was sent; `no_allowed_time` between now and the deadline; `past_catch_up_grace`: created too late, as after a stop; `superseded_by_next_run`: the Automation ran again |
   | `suppressed` | `Anchor notification created` with `state` `suppressed` | The global pause was on. `paused_until` says until when. **The service that sent it was told 201** |
   | `suppressed` | `notification_suppressed` with `pause_started` | It was open when the owner turned the pause on. That line names only the first notification and a `count`; match it by time: `state_changed_at` |
   | `delivery_failed` | `Anchor delivery failed`, or `Anchor delivery recovery window exhausted` | Pushover refused the content or five times gave no receipt; or 24 hours of failures, the last one in `last_error` |
   | `canceled` | `gave_up` near `state_changed_at` | `credentials_cleared`, `reminder_changed` or `reminder_deleted`. None of these: the owner canceled it, `Anchor notification answered` with `action` `cancel` |
   | `queued` or `active`, nothing sent | `delivery_held` | Step 3 |
   | `active`, and it went quiet | `Anchor automatic reminders ended`, or `gave_up` with `last_receipt_expired` | All prompts were used. It stays open until it is answered |
   | `completed`, nothing sent | `Anchor automation run completed early` | The owner completed that run before it was due. It was never meant to be sent |
   | `sent` | `Anchor notification ended` with `delivered` | An `inform` notification. It was accepted by Pushover; what happens on the phone is not known to Anchor |

3. **Held** means due, not sent, and still waiting. A line says so the first time and then once an hour, with `repeats`:

   ```logql
   {service_name="anchor-api"} |= "<user id>" | json | msg=~"Anchor .*(held|deferred) because.*|Anchor delivery suspended for invalid credentials|Pushover connection test.*"
   ```

   | Line | What to do |
   | --- | --- |
   | `... because the Pushover connection is unhealthy` | Pushover refused the owner's credentials at `unhealthy_since`. **Every** delivery of theirs waits until a test in Settings passes, or new credentials are saved. The word that decided is `matched` on the decision `read_as_bad_credentials` |
   | `... because its Pushover credentials cannot be read` | Anchor's own fault, often a changed `ANCHOR_DATA_ENCRYPTION_KEY` |
   | `... because no integration is configured` | The owner has no Pushover credentials |

   What the owner's connection is now. Without the database, the last of the lines above says it:

   ```sql
   SELECT user_id, connection_health, connection_last_tested_at, disabled_at, updated_at
   FROM delivery_integrations WHERE user_id = '<user id>' AND is_default = TRUE;
   ```

4. For how many did this happen?

   ```promql
   sum by (state, reason) (increase(anchor_notifications_ended_total{service_name="anchor-api", state=~"missed|suppressed|delivery_failed"}[1d]))
   ```

   0 or nothing can still be one ([why](#when-a-metric-shows-nothing)). Since the server's start:

   ```promql
   sum by (state, reason) (anchor_notifications_ended_total{service_name="anchor-api", state=~"missed|suppressed|delivery_failed"})
   ```

### 3. Why Did The Phone Ring Twice, Or Go On Ringing After The Answer?

1. Run the pair of queries. Count the rows with `outcome` `accepted`, and the attempts that failed. Without the database, count these lines; each `Anchor delivery accepted` is one message that Pushover took:

   ```logql
   {service_name="anchor-api"} |= "<notification id>" | json | msg=~"Anchor delivery accepted|Anchor delivery retry scheduled|Anchor delivery lease recovered" | line_format "{{.time}} {{.msg}} cycle {{.cycle}} attempt {{.attempt}} {{.urgency}} {{.safe_error}}"
   ```

   | What you see | It is |
   | --- | --- |
   | Several `cycle`s, each accepted | Prompts that repeat on purpose until the notification is answered |
   | One `cycle` with more than one attempt | A send that failed and was made again. If the first ran into its time limit (`error_kind` `timeout`), Pushover may have had it already |
   | One attempt, and the phone rang again within 30 minutes | An Emergency: Pushover repeats it every minute until it is acknowledged |
   | A second `cycle` a grace time after an acknowledgment | `completion_grace`: it has to be completed, not only acknowledged |

2. **A send that was repeated** by accident has one of these:

   ```logql
   {service_name="anchor-api"} |= "<notification id>" | json | msg=~"Anchor delivery lease recovered|Anchor delivery sent but not recorded|Anchor delivery retry scheduled"
   ```

   - `Anchor delivery lease recovered`: an earlier try was cut off, as by a restart, and may have arrived. With the decision `already_accepted` on the same trace it had, and it was not sent again.
   - `Anchor delivery sent but not recorded`: Pushover has it, and saving that failed. With `error_kind` `notification_conflict` it is not sent again; see step 3. Otherwise it is, except an `inform` whose attempt was saved: the decision `already_accepted` follows in place of a send.
   - `safe_error` `provider_missing_receipt`: Pushover took an Emergency and gave no receipt. The phone has it, and Anchor sends it again, five times at most.
3. **It went on ringing after the answer.** Anchor cancels the receipt at Pushover, at once or at the reconciler's next pass (30 s). Why it did not:

   ```logql
   {service_name="anchor-api"} |= "<notification id>" | json | msg=~"Pushover receipt cancellation.*|Anchor emergency receipt.*|Anchor delivery sent but not recorded"
   ```

   | Line | It means |
   | --- | --- |
   | `Anchor emergency receipt canceled`, or `... cancellation accepted` | Pushover confirmed it. The time says when it stopped |
   | `Anchor emergency receipt left for the next pass`, `step` `cancel` | Tried again every 30 s; `reason` says why it failed |
   | `Anchor delivery sent but not recorded` with `receipt_lost` | The answer came while the message was being sent. The receipt is lost, and the phone rings until it expires, 30 minutes at most ([fault 3](#fault-3-an-answer-during-the-send-loses-the-receipt)) |
   | `Anchor emergency receipt retained` | An `inform` Emergency: it is done for Anchor and rings until acknowledged, on purpose |
   | None of them | The pass did not reach it: [fault 2](#fault-2-one-bad-receipt-stops-the-reconciler) |

4. **An acknowledgment on the phone that Anchor did not see.** The reconciler asks every 30 s. `Anchor emergency receipt expired` with `decided_by` `anchor_clock` means that Anchor's clock closed the receipt without asking, so an acknowledgment in its last seconds is lost. The checks themselves leave no trace while nothing changes. Pushover also calls back. Its calls, and those that reached no route because the address or the method was wrong:

   ```logql
   {service_name="anchor-api"} |= "/webhooks/" | json | msg="http request" | line_format "{{.method}} {{.route}} {{.route_match}} {{.path_prefix}} {{.status}} {{.problem_code}} {{.trace_id}}"
   ```

   A good one has `route` `/webhooks/pushover/receipts/{delivery_public_id}` and 204. Who sent a wrong one is on its span; anyone can write that name:

   ```traceql
   { resource.service.name = "anchor-api" && span.route.match != "" && span.url.path =~ "/webhooks/.*" } | select(span.user_agent.original, span.client.address, span.url.path, span.route.match)
   ```

### 4. A Service Says It Sent A Notification. What Did Anchor Do With It?

1. With the service's trace id, open that trace in Tempo: Anchor's request is in it. Without it, find the requests of its key. Which key is whose is in the database, or in [the callers' own traces](#from-a-key-to-its-service):

   ```sql
   SELECT id, key_id, name, status, expires_at, last_used_at FROM api_keys WHERE user_id = '<user id>' ORDER BY created_at;
   ```

   ```logql
   {service_name="anchor-api"} |= "http request" | json | msg="http request" | route="/v1/notifications" | method="POST" | api_key_id="<api key id>" | line_format "{{.status}} {{.problem_code}} {{.trace_id}}"
   ```

2. Read the status:

   | Status | What Anchor did |
   | --- | --- |
   | 201 | Created a notification. Take its id from the next query and go to step 3 |
   | 200 | **Nothing new.** The idempotency key was seen before, and the first notification was returned: the decision `idempotency_key_seen` names it, with its `state` and `created_at` |
   | 409 `idempotency_conflict` | Refused: the key was used for other content. `idempotency_key_reused` names the notification that has it |
   | 409 `delivery_integration_required` | Refused: the owner has no Pushover credentials |
   | 401 `invalid_token` | The key was not accepted, and the caller is not told why. See below |
   | 401 `unauthorized` | It came without a key: `credential` is `none` |
   | 403 `insufficient_scope` | The key does not have the action `notifications:create` |
   | 403 `invalid_csrf_token` with `route_match` `unknown_path` or `method_not_allowed` | **The address or the method is wrong,** and the key was not looked at. The right one is `POST /v1/notifications` |
   | 403 `api_key_not_allowed` | The address is one that takes no keys |
   | 422 | The content or the policy is not valid. The answer names the field; the line does not |
   | 429 | `limiter` names the limit |
   | No line at all | The call did not arrive. Ask the service, or the proxy |

   ```logql
   {service_name="anchor-api"} | json | trace_id="<trace id>" | msg=~"decision|Anchor notification created|api key refused"
   ```

   A refused key has no `api_key_id`, because nobody was recognised. The query above does not find its requests; its public part does, also when the address was wrong:

   ```logql
   {service_name="anchor-api"} |= "http request" | json | msg="http request" | key_id="<ak...>" | line_format "{{.status}} {{.problem_code}} {{.route_match}} {{.path_prefix}} {{.trace_id}}"
   ```

   Why it was refused:

   ```logql
   {service_name="anchor-api"} |= "api key refused" | json | msg="api key refused" | line_format "{{.reason}} {{.key_id}} {{.route}}"
   ```

   `invalid` covers both a key nobody has and a wrong secret, on purpose. A caller over the limit for failed tries has no such line, only `limiter` on its request line.
3. `Anchor notification created` has the `notification_id` and `state`. `suppressed` means that nothing will be sent, although the service was told 201. For `queued`, follow the id: [question 1](#1-why-was-this-notification-late) or [2](#2-why-was-it-never-delivered-or-why-did-it-end-missed-suppressed-or-failed).

What each origin made, and how much of it was suppressed at once:

```promql
sum by (origin, state) (increase(anchor_notifications_created_total{service_name="anchor-api"}[1d]))
```

0 or nothing can still be one ([why](#when-a-metric-shows-nothing)): the first automation of the day after a deploy is not in it. Since the server's start:

```promql
sum by (origin, state) (anchor_notifications_created_total{service_name="anchor-api"})
```

### 5. Why Did This Automation Or Reminder Not Fire, Or Fire At That Time?

1. What is it waiting for? Without the database, begin with step 2: the last `anchor.next_due_at` there is what it waited for then.

   ```sql
   SELECT r.id, r.feature_kind, r.state, r.next_due_at, r.updated_at, s.home_timezone, s.global_pause_until,
          i.connection_health
   FROM notification_rules r
   LEFT JOIN anchor_settings s ON s.user_id = r.user_id
   LEFT JOIN delivery_integrations i ON i.user_id = r.user_id AND i.is_default = TRUE AND i.disabled_at IS NULL
   WHERE r.id = '<rule id>';
   ```

   Its name is in `automations`, `one_off_reminders`, `birthdays` or `expirations`, by `id` or `rule_id`.

   | What you see | It means |
   | --- | --- |
   | No row | It was deleted: `gave_up` with `automation_deleted` or `reminder_deleted` |
   | `state` `paused` | The owner paused it |
   | `next_due_at` empty | It will not fire again: the schedule has ended (`schedule_ended`), or a one-time Reminder has fired |
   | `next_due_at` in the future | It fired, was passed over, or was completed early by its owner, and this is the next time. Go to step 2 |
   | `next_due_at` in the past, `connection_health` empty | The owner has no Pushover credentials. The scheduler does not even see the rule, so **no line says so**: `anchor_backlog_items{queue="rules_without_integration"}` counts it |
   | `next_due_at` in the past, for more than a minute | The scheduler cannot do it, or does not reach it: [fault 1](#fault-1-one-bad-rule-stops-the-scheduler) |

2. What happened at its last times:

   ```traceql
   { resource.service.name = "anchor-api" && name = "anchor.scheduler.rule" && span.anchor.rule_id = "<rule id>" } | select(span.outcome, span.anchor.reason, span.anchor.due_at, span.anchor.lag_seconds, span.anchor.next_due_at, span.anchor.notification_id)
   ```

   The `outcome` is explained in [Outcomes](#outcomes). With an `anchor.notification_id` it did fire: go on with that id. **No trace for that time** does not mean that the scheduler missed it: a run that the owner completed early is never due, so the scheduler does not see it. Step 3 shows it.
3. Why it was passed over, moved or ended, or who completed it:

   ```logql
   {service_name="anchor-api"} |= "<rule id>" | json | msg=~"decision|Anchor worker item failed|Anchor scheduled.*|Anchor notification created|Anchor automation run completed early" | line_format "{{.time}} {{.msg}} {{.kind}} {{.reason}} {{.state}} due {{.due_at}} next {{.next_due_at}} {{.error_kind}} {{.trace_id}}"
   ```

   | Line or `reason` | It means |
   | --- | --- |
   | `Anchor automation run completed early`; before it was written, `Anchor notification created` with `state` `completed` | **The owner completed that run early**, by tapping it before it was due. Nothing is sent. `due_at` is the run, `next_due_at` the next one. Confirm it with the request of the same `trace_id`: `POST /v1/automations/{automation_id}/complete-next` with 201, by a `user_id` |
   | `occurrence_cutoff_passed` | A birthday or expiration was picked up after its last useful moment, `cutoff_at`. The database has no row for it |
   | `schedule_ended` | That was its last run |
   | `nothing_to_send` | The rule has no text or no time, and stays due |
   | `past_catch_up_grace` | It fired so late, `late_s`, that the notification was at once marked Missed. `grace_s` is the owner's setting |

4. **It fired at another time than expected.** The times follow the owner's home timezone. A change of it moves every rule, and has a line without a rule's id. With `finished` false the rules after a broken one kept the old zone's times:

   ```logql
   {service_name="anchor-api"} |= "<user id>" | json | msg="decision" | reason=~"timezone_changed|birthday_policy_changed"
   ```

### 6. Are The Loops Running, Keeping Up, And Failing For Anyone?

1. **Running.** A quiet tick leaves no trace and no line. It counts as `idle`, and that is the proof of life:

   ```promql
   sum by (job_name, outcome) (increase(job_runs_total{service_name="anchor-api", job_name=~"anchor.(scheduler|sweeper|delivery|reconciler)"}[10m]))
   ```

   In ten minutes expect about 20 runs of `anchor.scheduler`, 60 of `anchor.sweeper`, up to 600 of `anchor.delivery` (fewer while Pushover is slow), and 20 of `anchor.reconciler` and one more for each callback. None of a loop is a loop that hangs or a process that is down. In the first minutes after a start the number is too low.

   When did each loop last end a run, in seconds? It is the loop's interval and up to a minute more, because metrics leave once a minute:

   ```promql
   time() - max by (job_name) (job_last_run_seconds{service_name="anchor-api", job_name=~"anchor.(scheduler|sweeper|delivery|reconciler)"})
   ```

   The same for its last run without an error. Much more than the first means that every run since then has failed:

   ```promql
   time() - max by (job_name) (job_last_success_seconds{service_name="anchor-api", job_name=~"anchor.(scheduler|sweeper|delivery|reconciler)"})
   ```

2. **Keeping up.** What waits, and for how long the oldest has, measured once a minute ([queues](#backlog-queues)):

   ```promql
   max by (queue) (anchor_backlog_items{service_name="anchor-api"})
   ```

   ```promql
   max by (queue) (anchor_backlog_oldest_seconds{service_name="anchor-api"})
   ```

   `rules_due` over 60 s, `prompts_due` over 30 s and `deliveries_due` over a minute mean that a loop is behind or stopped. `deliveries_held` and `rules_without_integration` wait for their owner.
3. **Failing.** One line for each rule, notification, delivery or receipt that failed, the first time and then once an hour with `repeats`:

   ```logql
   {service_name="anchor-api"} | json | msg=~"Anchor worker (item|iteration) failed|Anchor sweeper failed for many notifications" | line_format "{{.worker}} {{.error_kind}} {{.user_id}} {{.rule_id}} {{.notification_id}} {{.error}}"
   ```

   ```promql
   sum by (job_name) (increase(job_runs_total{service_name="anchor-api", outcome="error"}[1h]))
   ```

   0 or nothing can still be one ([why](#when-a-metric-shows-nothing)). Since the server's start:

   ```promql
   sum by (job_name) (job_runs_total{service_name="anchor-api", outcome="error"})
   ```

   The error of every run is on its trace, also of those without a line:

   ```traceql
   { resource.service.name = "anchor-api" && name =~ "anchor.*" && span.job.outcome = "error" } | select(span.error.type, span.user.id, span.anchor.rule_id, span.anchor.notification_id)
   ```

4. What was decided lately, over all owners:

   ```promql
   sum by (kind) (increase(decisions_total{service_name="anchor-api"}[1d]))
   ```

   0 or nothing can still be one ([why](#when-a-metric-shows-nothing)). Since the server's start:

   ```promql
   sum by (kind) (decisions_total{service_name="anchor-api"})
   ```

### 7. Is One Of The Six Known Faults At Work?

These are known and **not fixed**. Each has a mark in the telemetry, so its first
real case can be recognised, and all that is needed for that is here.

#### Fault 1: One Bad Rule Stops The Scheduler

A rule that always fails ends every tick. Rules due after it, and all Reminders
when it is an Automation, wait.

```logql
{service_name="anchor-api"} |= "tick_ended_by_error" | json | kind="delivery_held" | line_format "{{.rule_id}} {{.error_kind}} rules left {{.rules_left}}, reminders not read: {{.reminders_not_read}}"
```

The line comes the first time and then once an hour. Every tick is counted and has
it on its trace:

```traceql
{ resource.service.name = "anchor-api" && event:name = "decision" && event.reason = "tick_ended_by_error" }
```

`Anchor worker item failed` with the same `rule_id` has the error.

#### Fault 2: One Bad Receipt Stops The Reconciler

A receipt that Pushover refuses, as with a revoked token, ends the pass. Answers of
every other owner are then not seen, and their Emergencies prompt again.

```logql
{service_name="anchor-api"} |= "pass_ended_by_error" | json | kind="followup_skipped" | line_format "{{.delivery_id}} {{.step}} {{.error_kind}} left {{.receipts_left_in_step}}, active not read: {{.active_receipts_not_read}}"
```

It is recorded only when something was behind the bad one. `anchor_backlog_items`
for `receipts_to_cancel` that does not go back to zero is the same fault from the
other side.

#### Fault 3: An Answer During The Send Loses The Receipt

```logql
{service_name="anchor-api"} |= "Anchor delivery sent but not recorded" | json | receipt_lost="true" | line_format "{{.notification_id}} {{.error_kind}}"
```

`error_kind` `notification_conflict` is this fault: the decision beside it, on the
trace, is `answered_during_send`. The phone rings until the receipt expires.

#### Fault 4: Held Deliveries Take The Dispatcher's Turns

The dispatcher takes one delivery a second, held ones included, and each comes back
after a minute. About 60 held deliveries use every turn.

```promql
max(anchor_backlog_items{service_name="anchor-api", queue="deliveries_held"})
```

```promql
sum(rate(decisions_total{service_name="anchor-api", kind="delivery_held"}[5m])) * 60
```

The second is turns a minute, held rules included. It needs two samples, so it says
nothing about the first minutes after a start ([why](#when-a-metric-shows-nothing)). Near 60 there is no turn left
for others, and `deliveries_due` grows.

#### Fault 5: A Resend Every Second

After 24 hours of answers that cannot be read, the next attempt is set to a time
already past.

```logql
{service_name="anchor-api"} |= "Anchor delivery retry scheduled" | json | clipped="true" | line_format "{{.delivery_id}} attempt {{.attempt}} next {{.next_attempt_at}} {{.error_kind}}"
```

The same `delivery_id` with `clipped` again and again, and `attempt` in the
hundreds, is this fault. `error_kind` `*json.SyntaxError` is an answer that is not
JSON. The answers themselves:

```traceql
{ resource.service.name = "anchor-api" && event:name = "decision" && event.reason = "unreadable_answer" }
```

#### Fault 6: A Word Decides Who Is Suspended

Any refusal of Pushover's whose text has "user" or "token" in it marks the owner's
connection unhealthy, and all their deliveries wait.

```logql
{service_name="anchor-api"} |= "read_as_bad_credentials" | json | reason="read_as_bad_credentials" | line_format "{{.user_id}} {{.delivery_id}} matched {{.matched}} status {{.http_status}}"
```

If the owner's credentials then pass a test unchanged, the word was about something
else. Pushover's text is not recorded.

### 8. Why Was This Request Refused Or Failed, And For Whom?

1. Find its line, by `request_id`, by user, or by route and status:

   ```logql
   {service_name="anchor-api"} |= "http request" | json | msg="http request" | status >= 400 | route="/v1/automations"
   ```

2. Read `problem_code` ([table](#problem-codes)). It names the rule. `limiter` names the rate limiter of a `429`. `user_id`, `session_id`, and `api_key_id` say who; none of them means nobody had been recognised when it was refused. `credential` says what the caller sent.
3. If the code is one that is vague on purpose (`unauthorized`, `invalid_token`, `invalid_refresh_token`, `invalid_email_code`, `invalid_csrf_token`, `response_link_invalid`, `response_link_expired`, `callback_not_found`), the exact cause is a decision. Look at the request line first: the group `routine` names the reason itself, and `decisions` says how many notable ones it made, most of which have a `decision` line in the same trace. For a refused API key it is `reason` on the line `api key refused`:

   ```logql
   {service_name="anchor-api"} | json | trace_id="<trace id>" | msg="decision"
   ```

   **Nothing there is normal** when the line has only `routine`, or when the decision has a line of its own under another message (marked † in the table). Then read the reason from the request line, or from the events named `decision` on the trace's spans, which have all of them. A CSRF refusal is of that kind; its own line has the `reason`:

   ```logql
   {service_name="anchor-api"} |= "csrf validation failed" | json | line_format "{{.reason}} {{.method}} {{.route}} {{.remote_addr}} {{.trace_id}}"
   ```

   Look the reason up in the [table of decisions](#decisions).
4. For `internal_error`, the same trace has one `unhandled api error` line at `ERROR` with `error_kind` and the cleaned text. A `request panicked` line stands in for the request line when the handler panicked.
5. `route` `/{path...}` is a request no route of the app's own matched, and `route_match` says why: `unknown_path`, or `method_not_allowed` for a path that has a route under another method. `path_prefix` is as much of the path as is the app's own text; it ends in `/` when more followed. The rest is not recorded, because its sender chose it. `unmatched` means that no pattern matched at all. An `OPTIONS` request always says `method_not_allowed` where there is a route: no route has that method, so for a preflight it is no fault.
6. No line at all: the proxy answered it, it was `GET /health`, or it was the preflight of an allowed origin. A handler that panicked has a `request panicked` line in its place.

How often, and where:

```promql
sum by (http_route, http_response_status_code) (increase(http_server_request_duration_seconds_count{service_name="anchor-api", http_response_status_code=~"4..|5.."}[1h]))
```

```promql
sum by (limiter) (increase(rate_limit_refused_total{service_name="anchor-api"}[1h]))
```

0 or nothing in either can still be one ([why](#when-a-metric-shows-nothing)). Since the
server's start:

```promql
sum by (http_route, http_response_status_code) (http_server_request_duration_seconds_count{service_name="anchor-api", http_response_status_code=~"4..|5.."})
```

```promql
sum by (limiter) (rate_limit_refused_total{service_name="anchor-api"})
```

If one limiter refuses many different people at once, check
`client.address_source` on their spans. Always `peer`, with the proxy's own
address in `remote_addr`, means that the proxy is not in the trusted list and
all users share one limit.

### 9. Why Could This Person Not Sign In, Or Why Were They Signed Out?

**Could not sign in.** Their failed requests have no `user_id`. Search by what is known:

- By address. The lines about codes and passwords have `email`:

  ```logql
  {service_name="anchor-api"} |= "<address>" | json | line_format "{{.msg}} {{.email_challenge_id}} {{.trace_id}}"
  ```

- By challenge. `sign-in code sent` and `password reset code sent` have `email_challenge_id`. The refused tries have the same id as `challenge_id`:

  ```logql
  {service_name="anchor-api"} |= "credential_rejected" | json | kind="credential_rejected" | challenge_id="<challenge id>"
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
{service_name="anchor-api"} | json | user_id="<user id>" | msg=~"decision|refresh token reuse detected; session ended|session reached its refresh-token limit; session ended|password reset; sessions replaced|password changed; sessions replaced|session revoked"
```

- `session_row_gone` is where the browser learned of it, not why. The cause is earlier: one of the other lines, or none when the session was logged out from that browser or expired and was cleaned up.
- `refresh_token_reused` with `superseded_for_s`: somebody presented an old token. It is a theft, or a browser restored from a copy.
- `refresh_token_unknown` on a refresh: the session had ended before. The line has no user, because the token matches nobody.

**A refresh that succeeds names nobody.** `POST /v1/auth/refresh` with 200 has no
`user_id` and no `session_id` on its line or span. Whose it was: the next request of
the same `remote_addr` that has a `session_id`. The event `refresh_token_in_grace` on
its span, when there is one, has both ids.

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
sum by (method, outcome) (increase(auth_attempts_total{service_name="anchor-api"}[1h]))
```

0 or nothing can still be one ([why](#when-a-metric-shows-nothing)). Since the
server's start:

```promql
sum by (method, outcome) (auth_attempts_total{service_name="anchor-api"})
```

### 10. Did This E-Mail Go Out, And If Not, Why?

1. Look for the line of the send:

   ```logql
   {service_name="anchor-api"} |= "email sent" | json | msg="email sent" | to="<address>"
   ```

   It has the `type` and Resend's own `message_id`. The provider accepted it; what happened then is in Resend, under that id.
2. No line: the request's trace says why. A failed `send email` span has `error.type`, and the call below it has the status.

   ```traceql
   { resource.service.name = "anchor-api" && name = "send email" && status = error }
   ```

3. Not sent on purpose, or given up, is a `followup_skipped` decision:

   ```logql
   {service_name="anchor-api"} | json | msg="decision" | kind="followup_skipped" | reason=~"reset_code_.*|notice_not_sent"
   ```

   `reset_code_not_needed` answers most reports of a reset mail that never came: the address has no account, or an account without a password. The app told the person nothing, and the line does not have the address. Find it by time and by `remote_addr` on the request line with the same `trace_id`.
4. A failed notice (`notice_not_sent`) has its own warning with the error's text, and is counted on the request line as `decisions_followup_skipped`.

```promql
sum by (type, outcome) (increase(emails_sent_total{service_name="anchor-api"}[24h]))
```

0 or nothing can still be one ([why](#when-a-metric-shows-nothing)). Since the
server's start:

```promql
sum by (type, outcome) (emails_sent_total{service_name="anchor-api"})
```

### 11. Did The Last Cleanup Run, What Did It Do, And What Is Left?

**As of 24 December 2026 there is no sign that Anchor's cleanup runs at all.** It
can report since the build `63473b2f` of 23 December, and since then no run did:
no metric, no trace, no line. Before that build a run left no trace and no metric,
and its lines were only in the log of whatever started it, so the time before says
nothing either way. Nothing in Anchor's repository starts it: the image has the
command and the documents ask for an hourly schedule, but the Compose file has no
such service and the server does not run it. The schedule has to be made by hand in
the deployment platform (Dokploy, "Schedules" of the app). Look there first; then at
step 5, which says whether rows are being deleted. Until it runs, expired sign-in
data stays in the tables. It opens nothing, because what has expired is refused.

**Always filter by service.** Other apps on this collector have the same job, and
without the filter their runs answer.

1. When did it last run, and last succeed? Every run reports both, also one that found nothing. In hours. It is meant to run hourly, so **more than 2 is too old**: a run was missed. Nothing means that none reported in 3 days:

   ```promql
   (time() - max(last_over_time(job_last_run_seconds{service_name=~"anchor.*", job_name="database cleanup"}[3d]))) / 3600
   ```

   ```promql
   (time() - max(last_over_time(job_last_success_seconds{service_name=~"anchor.*", job_name="database cleanup"}[3d]))) / 3600
   ```

   Runs of the last days by how they ended. The counter starts at 1 in every run, so do not use `increase()` here:

   ```promql
   sum by (service_name, outcome) (count_over_time(job_runs_total{service_name=~"anchor.*", job_name="database cleanup"}[3d])) > 0
   ```

   The number is of exports, usually one for each run. No series at all means that no run reported in that time: it did not run, or it could not reach the collector. Its own output says which (step 3), and so do rows that expired long ago (step 5).
2. What did it do? A run that found nothing has no trace.

   ```traceql
   { resource.service.name =~ "anchor.*" && name = "database cleanup" } | select(span.job.outcome, span.cleanup.sessions_deleted, span.cleanup.auth_grants_deleted, span.cleanup.email_auth_challenges_deleted)
   ```

   A failed run has `job.outcome` `error` and `error.type`.
3. What did it print? One line at its end, `database cleanup run finished`, `failed`, `interrupted`, or `did not run`, with the `outcome` in the words of `job_runs_total` (`ok`, `idle`, `error`, `interrupted`), the counts, and the error's text. A `telemetry dropped` or `telemetry shutdown incomplete` line beside it says that the metrics and the trace did not arrive. **Where the lines are depends on how it was started:**

   - With `docker exec`, as a schedule in Dokploy does, they go to whatever ran the command, and never to Loki. In Dokploy they are in the log of that run of the schedule.
   - In a container of its own (`docker run`, or a service that only runs the cleanup) they are that container's log, and in Loki under its `service_name`.
   - With `docker exec <container> sh -c '/app/dbcleanup > /proc/1/fd/1 2>&1'` they go to the running container's own log, and so to Loki. The exit code stays the same.

   Those that reached Loki:

   ```logql
   {service_name=~"anchor.*"} |= "database cleanup" | json | line_format "{{.time}} {{.msg}} {{.outcome}} {{.error}}"
   ```
4. What did it leave? `job.decisions.followup_skipped` on the root counts it. The events say what: `cleanup_limit_reached` with the `resource`. The next run goes on from there.
5. What waits now. An hourly cleanup would have reached a row that expired yesterday many times, so any `expired` above 0 means that it does not run, or does not keep up, and `oldest` says since when:

   ```sql
   SELECT 'sessions' AS resource, count(*) AS expired, min(expires_at) AS oldest FROM sessions WHERE expires_at < '<yesterday, as 2026-12-22T00:00:00Z>'
   UNION ALL
   SELECT 'auth_grants', count(*), min(expires_at) FROM auth_grants WHERE expires_at < '<yesterday>'
   UNION ALL
   SELECT 'email_auth_challenges', count(*), min(expires_at) FROM email_auth_challenges WHERE expires_at < '<yesterday>';
   ```

It deletes expired sign-in data only. Notifications, deliveries, attempts and
events are never cleaned up.

### 12. Why Was This Request Slow?

1. See what slow means here. The slowest request of each route today, in milliseconds. Run it as an **instant** query ("Type: Instant" in Grafana, `/loki/api/v1/query` in the API): it is then one ranked list. As a range query it gives a series for each route with a point for every step:

   ```logql
   sort_desc(topk(10, max_over_time({service_name="anchor-api"} |= "http request" | json | msg="http request" | unwrap duration_ms [24h]) by (route)))
   ```

   Then find the traces, with a limit somewhat under what you saw. Most requests take under 50 ms, so a limit of a second finds nothing on a healthy day:

   ```traceql
   { resource.service.name = "anchor-api" && kind = server && duration > 30ms }
   ```

   ```traceql
   { resource.service.name = "anchor-api" && kind = server && span.http.route = "/v1/notifications" && duration > 10ms }
   ```

   On a route with steady traffic, the 95th percentile. It is `NaN` for a route that had no request in the last 15 minutes, and means little for one with a few; use the queries above for those:

   ```promql
   histogram_quantile(0.95, sum by (http_route, le) (rate(http_server_request_duration_seconds_bucket{service_name="anchor-api"}[15m])))
   ```

2. Read the spans below the root:

| Longest part | It is |
| --- | --- |
| `SELECT ...`, `UPDATE ...` | A statement, or its wait for a lock on the same user |
| `sql.conn.begin_tx` and gaps before statements | Waiting for a connection. Compare `db_sql_connection_open` with the limit of 25 |
| `pushover.cancel` and `pushover.send` | Pushover. A change of credentials, or deleting something with open Emergencies, cancels each receipt and waits for it |
| `reconcile receipts` | A callback waits for a pass over **every** owner's receipts. The pass has traces of its own, by `anchor.request_trace_id` |
| `load legal pages` | Reading the legal pages' files and turning them into HTML, again for each request. The docs are read once, at start-up, so their routes have no such step |
| `wait constant_time_answer` | Deliberate: a password-reset answer always takes about a second |
| Nothing, just time on the root | Work without a span: password hashing (tens of milliseconds a time, more on a small machine), or the client reading slowly |

`db.spans_refused` on the root means that the trace shows only the first 200
statements.

### 13. What Did This One Address Do?

To put together a visit, a scan, or a burst of requests:

1. Its requests, in order:

   ```logql
   {service_name="anchor-api"} |= "http request" | json | msg="http request" | remote_addr="<address>" | line_format "{{.method}} {{.route}} {{.path_prefix}} {{.status}} {{.problem_code}} {{.credential}} {{.duration_ms}}ms {{.trace_id}}"
   ```

2. Their traces, for what the line does not have, such as the browser's or program's name and the connection:

   ```traceql
   { resource.service.name = "anchor-api" && kind = server && span.client.address = "<address>" } | select(span.http.route, span.url.path, span.http.response.status_code, span.problem.code, span.user_agent.original, span.network.peer.port)
   ```

3. Everything else that was said during one of them: search for its `trace_id`.
4. Check the count. The metric has no address, so compare the counter before and after the burst; it counts everybody's requests:

   ```promql
   sum by (http_request_method, http_route, http_response_status_code) (http_server_request_duration_seconds_count{service_name="anchor-api"})
   ```

5. Check it against [the proxy's own counter](#outside-the-app), which counts what the app never saw too.

**Several requests to one list at the same moment**, such as those of the website to
`/v1/reminders`, have the same route, and their query strings are not recorded. The
statement of each shows part of it: its text has a condition for each filter that
was set (`kind=`, `state=`, `LOWER(name) LIKE`), a comparison with `id` when it is a
later page of the list, and the sort. The values, such as which `kind`, are not
in it:

```traceql
{ resource.service.name = "anchor-api" && span.http.route = "/v1/reminders" } >> { span.db.query.text =~ "(?s).*ORDER BY.*" } | select(span.db.query.text)
```

An address is not a person: many share one, and one person has several. The
services that send notifications can share the address of their host; tell them
apart by `api_key_id`. If the address is the proxy's, see the end of
[question 8](#8-why-was-this-request-refused-or-failed-and-for-whom).

### 14. Is Anchor Healthy Right Now?

1. Is it alive and reporting? Seconds since its last metrics. Up to about 60 is normal, with or without traffic. No result means none for five minutes:

   ```promql
   time() - max(timestamp(db_sql_connection_open{service_name="anchor-api"}))
   ```

2. Does it fail? No result is the good answer:

   ```logql
   {service_name="anchor-api"} | json | level="ERROR"
   ```

   ```logql
   sum by (route, problem_code) (count_over_time({service_name="anchor-api"} |= "http request" | json | msg="http request" | status >= 500 [1h]))
   ```

3. Did it restart, and which build runs? A crash has a `server starting` without a `server stopped` before it:

   ```logql
   {service_name="anchor-api"} |~ "server (starting|stopped)" | json | line_format "{{.msg}} {{.version}} {{.error}}"
   ```

4. Does it wait for the database? The first should be well under 25, the second should not grow:

   ```promql
   max(db_sql_connection_open{service_name="anchor-api"})
   ```

   ```promql
   sum(db_sql_connection_wait_total{service_name="anchor-api"})
   ```

5. Does it answer from outside, and has an alert fired? See [Outside the app](#outside-the-app).
6. Do the four loops run and keep up? They can stand still while every request is answered: see [question 6](#6-are-the-loops-running-keeping-up-and-failing-for-anyone).
7. Did the cleanup run? See [question 11](#11-did-the-last-cleanup-run-what-did-it-do-and-what-is-left).

### 15. What Happened In This Period?

Set the period in the tool, and for the counts, which end with it, write its length
in the brackets and run them as **instant** queries at its end. Loki returns at most
some thousand lines, so begin with the counts.

1. How many notifications were created, by where they came from. `state` `completed` is a run its owner completed early, and `suppressed` one the global pause held back:

   ```logql
   sum by (origin, state) (count_over_time({service_name="anchor-api"} |= "Anchor notification created" | json | msg="Anchor notification created" [16h]))
   ```

2. Every one of them:

   ```logql
   {service_name="anchor-api"} |= "Anchor notification created" | json | msg="Anchor notification created" | line_format "{{.time}} {{.notification_id}} {{.origin}} {{.state}} {{.urgency}} due {{.due_at}} rule {{.rule_id}} {{.trace_id}}"
   ```

3. Which callers sent those of `origin` `api`. 201 is a new one, 200 a repeat that made nothing. Then [from the key to its service](#from-a-key-to-its-service):

   ```logql
   sum by (api_key_id, status, problem_code) (count_over_time({service_name="anchor-api"} |= "http request" | json | msg="http request" | route="/v1/notifications" | method="POST" [16h]))
   ```

4. Which were not accepted by Pushover. No result is the good answer. One created in the last seconds of the period, or put off by quiet hours, is in it too. With more than about 500 notifications in the period Loki refuses the query, because by default it returns at most 500 series: narrow the period and ask for each part:

   ```logql
   sum by (notification_id) (count_over_time({service_name="anchor-api"} |= "Anchor notification created" | json | msg="Anchor notification created" | state="queued" [16h])) unless sum by (notification_id) (count_over_time({service_name="anchor-api"} |= "Anchor delivery accepted" | json | msg="Anchor delivery accepted" [16h]))
   ```

   For each id it returns: [question 2](#2-why-was-it-never-delivered-or-why-did-it-end-missed-suppressed-or-failed).
5. How those that ended did:

   ```logql
   sum by (state, reason) (count_over_time({service_name="anchor-api"} |= "Anchor notification ended" | json | msg="Anchor notification ended" [16h]))
   ```

6. What was decided. Routine decisions have no line ([decisions](#decisions)):

   ```logql
   {service_name="anchor-api"} |= "decision" | json | msg="decision" | line_format "{{.time}} {{.kind}} {{.reason}} {{.notification_id}} {{.rule_id}} {{.until}} {{.trace_id}}"
   ```

7. Runs that were completed early:

   ```logql
   {service_name="anchor-api"} |= "Anchor automation run completed early" | json | line_format "{{.time}} rule {{.rule_id}} run {{.due_at}} next {{.next_due_at}} {{.notification_id}} {{.trace_id}}"
   ```

   For a time [before that line was written](#lines-from-older-builds), take those with `state` `completed` in step 2.
8. What went wrong:

   ```logql
   {service_name="anchor-api"} | json | level=~"WARN|ERROR" | line_format "{{.time}} {{.level}} {{.msg}} {{.error_kind}} {{.notification_id}} {{.trace_id}}"
   ```

## Worked Examples

Real output against a local stand-in for Pushover. Fields that say nothing here are
left out, and in the first the clock after the deferral is made up: nobody waited
two hours.

### "My 9:58 Reminder Only Buzzed Two Hours Later"

The notification is `a68c62db-4cc6-4f73-bdd7-e43ac2e8a070`. Its lines:

```json
{"time":"2026-12-23T14:58:39Z","msg":"Anchor notification created","notification_id":"a68c62db-...","origin":"api","state":"queued","urgency":"routine","due_at":"2026-12-23T14:58:39Z"}
{"time":"2026-12-23T14:58:44Z","msg":"decision","kind":"prompt_deferred","reason":"quiet_hours","notification_id":"a68c62db-...","until":"2026-12-23T16:58:00Z","urgency":"routine"}
{"time":"2026-12-23T16:58:04Z","msg":"Anchor delivery queued","delivery_id":"bf49b9f8-...","cycle":1}
{"time":"2026-12-23T16:58:06Z","msg":"Anchor delivery accepted","delivery_id":"bf49b9f8-...","cycle":1,"attempt":1,"queued_seconds":2}
```

`created_at` equals `due_at`, so nothing was late in making it. Five seconds later
the sweeper found it inside the owner's quiet hours and moved the prompt to
16:58 UTC. It then took two seconds to be sent. (Since then the decision also has the quiet
hours' own start and end, and the accepted line `queued_ms`.) **Answer: quiet hours, until 11:58
in New York.** An Emergency would have gone out at once.

### "I Tapped Acknowledge And It Kept Ringing For Half An Hour"

```json
{"time":"2026-12-23T15:02:54Z","msg":"Anchor delivery queued","notification_id":"d2204bb7-...","delivery_id":"383c55a7-...","cycle":1,"urgency":"emergency"}
{"time":"2026-12-23T15:02:55Z","msg":"Anchor notification answered","notification_id":"d2204bb7-...","action":"acknowledge","state":"acknowledged","already_ended":false}
{"time":"2026-12-23T15:02:58Z","level":"ERROR","msg":"Anchor delivery sent but not recorded","notification_id":"d2204bb7-...","delivery_id":"383c55a7-...","receipt_lost":true,"error_kind":"notification_conflict"}
```

The owner answered while the send was under way: three seconds pass between the
queue and Pushover's answer. The answer canceled the delivery, so the receipt that
came back could not be stored, and no cancel was ever sent. The delivery's trace
has the event `decision` with `followup_skipped` and `answered_during_send`, and
`pushover.send` shows the three seconds. The database shows only a canceled
delivery with no open receipt. **Answer: fault 3.** Pushover repeated it until the
receipt expired.

### "My Automation Did Not Run This Morning, And Its Settings Are Fine"

The rule is due, active, and has no trace. The scheduler's lines:

```json
{"time":"2026-12-23T15:03:24Z","level":"ERROR","msg":"Anchor worker item failed","worker":"scheduler","rule_id":"29963540-...","repeats":0,"error_kind":"invalid_schedule","error":"compute next scheduled instant: invalid schedule: time must be HH:MM"}
{"time":"2026-12-23T15:03:24Z","msg":"decision","kind":"delivery_held","reason":"tick_ended_by_error","rule_id":"29963540-...","error_kind":"invalid_schedule","rules_left":1,"reminders_not_read":true}
```

Another rule, `29963540`, fails at every tick, and each tick ends there. This
Automation is the one in `rules_left`. `anchor_backlog_oldest_seconds` for
`rules_due` grows meanwhile. **Answer: fault 1.** Pausing or repairing `29963540`
lets the others run; an Automation later than its grace is then marked Missed.

## Outside The App

**This part depends on the deployment.** These come from the programs around the
app. Their names are those of the home lab; another deployment may have others,
or none.

Every request the proxy passed on, by method and code. It is independent of the
app, and has `GET /health` too. A first count is no increase here either, so
compare the counter itself before and after:

```promql
sum by (service, method, code) (traefik_service_requests_total{service=~".*anchor.*"})
```

Whether the public addresses answer, 1 or 0, Anchor's website among them. The
website is served elsewhere and its requests are not in the proxy's counter:

```promql
probe_success{instance=~".*anchor.*"}
```

The alerts that fire now:

```promql
ALERTS{alertstate="firing"}
```

Traces or metrics the app could not send:

```logql
{service_name="anchor-api"} |= "telemetry dropped" | json | line_format "{{.error}} (and {{.suppressed}} more)"
```

- `telemetry dropped` now and then, when the collector restarts, costs up to a minute of metrics, which the next export makes good because counters are totals, and a few traces, which are gone. At most one line a minute is written; `suppressed` counts the others. A lost connection is tried once more on a new one before the line is written, so a steady trickle of them means that the collector cannot be reached or refuses.
- Labels to select by in Loki, inside the `{}`: `service_name`, `service_namespace`, `deployment_environment_name`, `host`. Select by these first: they are what makes a query fast. After the `|` come `trace_id`, `span_id`, `container_id`, and `log_iostream`, and after `| json` every field of the line.
- In Prometheus, `service_name`, `service_namespace`, `deployment_environment_name`, and `host` are on each of the app's series.

## What Is Recorded

A test keeps the tables below in step with the code. An entry with `<...>` in it
stands for many. Where a kind of name has two tables, the first has what every app
of Anchor's template records, the second what Anchor adds.

### Trace Roots

<!-- table: trace-roots -->

| Root span | One for each | No trace when |
| --- | --- | --- |
| `<METHOD> <route>` | Request, such as `POST /v1/notifications`; also one that was refused before the router. `/{path...}` when no route of the app's own matched. A method HTTP does not know is `HTTP` | It is `GET /health` |
| `anchor.scheduler` | Tick of the scheduler, 30 s | Nothing was due, or every due rule is held as before |
| `anchor.scheduler.rule` | Due Automation or Reminder | It is held as at the last tick |
| `anchor.sweeper` | Tick of the sweeper, 10 s | Nothing was due |
| `anchor.sweeper.notification` | Notification whose prompt or deadline is due | It is held as at the last tick |
| `anchor.delivery` | Delivery the dispatcher took, its claim included | No delivery was due, or it is held as a minute ago |
| `anchor.reconciler` | Pass over the receipts: 30 s, and each callback | A timer's pass changed nothing |
| `anchor.reconciler.receipt` | Receipt that was canceled, expired, acknowledged, or failed | Pushover said nothing new |
| `database cleanup` | Run of `/app/dbcleanup` | Nothing had expired |

- A run without a trace is **idle**: only `job_runs_total{outcome="idle"}` has it.
- A **held** item leaves a trace the first time and then once an hour. An item that **fails** has an error trace every time.
- Start-up, migrations and the backlog's measurement have no trace.

### Spans Inside A Trace

<!-- table: spans -->

| Span | What |
| --- | --- |
| `<OPERATION> <table>` | A statement: `SELECT notifications`. The operation alone when no table can be named |
| `sql.<method>` | `sql.conn.begin_tx`, `sql.tx.commit`, `sql.tx.rollback`, and a statement of an unknown kind |
| `<METHOD> <host>` | An outside call but Pushover's: `POST api.resend.com`, `GET api.github.com`, `GET accounts.google.com` |
| `prepare`, `store result` | In `anchor.delivery`: the steps before and after the send. What was decided is on the step it was decided in |
| `pushover.send`, `pushover.receipt`, `pushover.cancel` | One call to Pushover, wherever it is made from |
| `reconcile receipts` | In a receipt callback's request: the wait for its pass, whose work has traces of its own |
| `send email` | One e-mail; the call to Resend is below it |
| `wait <reason>` | A deliberate pause of 50 ms or more ([reasons](#wait-reasons)) |
| `load legal pages` | Reading and rendering the legal pages, in the request that asked for one |
| `delete expired sign-in data` | The step of the cleanup |

### Span Attributes

<!-- table: span-attributes -->

| Attribute | On | Value | From |
| --- | --- | --- | --- |
| `service.name`, `service.version`, `deployment.environment.name` | The resource | The process, its build, `production` or `development` | app |
| `http.route` | Requests | The pattern, without the method. The one that would have matched, for a request that was refused before the router. None when no pattern matches | app |
| `route.match` | Requests no route of the app's own matched | `unknown_path` or `method_not_allowed`, as `route_match` on the line | app |
| `http.request.method` | Requests, outside calls | The method; an unknown one is `_OTHER` | app |
| `http.response.status_code` | Requests, outside calls | The status | library |
| `http.response.aborted` | Requests | The handler cut the connection on purpose | app |
| `url.path` | Requests, outside calls | The path, as far as [it may be shown](#what-is-shown-of-a-path) | app |
| `url.query` | Requests | Always `REDACTED` when there was one | app |
| `url.full` | Outside calls | The address without its query string | app |
| `server.address` | Requests, outside calls | The host | library |
| `client.address` | Requests | The client's checked address, as `remote_addr` on the line | library |
| `client.address_source` | Requests | `provider_header`, `forwarded_header`, `peer` (the connection itself), or `none` | app |
| `user_agent.original` | Requests | The browser's own words | library |
| `network.peer.address`, `network.peer.port` | Requests | The other end of the connection: the proxy, when there is one. The port tells its connections apart | library |
| `http.request.body.size`, `http.response.body.size` | Requests | Bytes | library |
| `user.id`, `session.id`, `api_key.id` | Requests | Who made it | app |
| `request.id` | Requests | `X-Request-ID` | app |
| `problem.code` | Requests | Why it was refused or failed | app |
| `credential.kind` | Refused and failed requests | What it came with: `api_key` (in the shape of this app's keys), `bearer_other`, `session_cookie`, `none`. Not whether it was a good one | app |
| `api_key.key_id` | Refused requests with an `api_key` | The public part of the key, `api_keys.key_id`. Whoever sent it may have made it up | app |
| `rate_limit.limiter` | Requests | The limiter behind a `429` | app |
| `request.decisions.<kind>`, `request.routine.<reason>` | Requests | How many decisions. `request.decisions_dropped` counts those not written | app |
| `job.outcome` | Jobs | `ok`, `error`, or `interrupted`. An `idle` run has no trace | app |
| `job.interrupted` | Jobs | A shutdown cut the run off | app |
| `job.decisions.<kind>`, `job.routine.<reason>` | Jobs | How many decisions, and `job.decisions_dropped` | app |
| `cleanup.batch_size`, `cleanup.max_batches` | `database cleanup` | The run's limits | app |
| `cleanup.auth_grants_deleted`, `cleanup.email_auth_challenges_deleted`, `cleanup.sessions_deleted` | `database cleanup` | Rows deleted | app |
| `cleanup.auth_grants_limit_reached`, `cleanup.email_auth_challenges_limit_reached`, `cleanup.sessions_limit_reached` | `database cleanup` | More is left for the next run | app |
| `db.system.name` | Statements | `sqlite` or `postgresql` | app |
| `db.query.text` | Statements | The SQL with its placeholders, never a value | library |
| `db.operation.name`, `db.collection.name` | Statements | `SELECT`, and the main table | library |
| `db.spans_refused`, `client.spans_refused` | The root | Statements, or calls and waits, that ran and have no span | app |
| `db.bookkeeping_calls` | Jobs | Statements kept out of the trace on purpose | app |
| `email.type`, `email.message_id` | `send email` | What it is for, and Resend's id | app |
| `client.operation` | Calls recorded by hand | The call's fixed name | app |
| `wait.reason`, `wait.interrupted` | Waits | Why, and whether it was cut short | app |
| `error.type` | Any failed span | The kind of error ([table](#error-kinds)) or the status | app |
| `kind`, `reason` | The event `decision` | The [decision](#decisions). Its facts are attributes beside them | app |

Anchor's own:

<!-- table: span-attributes -->

| Attribute | On | Value | From |
| --- | --- | --- | --- |
| `anchor.notification_id` | Every trace about a notification, and requests that create, replay, read or answer one | The one id to search for | app |
| `anchor.delivery_id`, `anchor.delivery.cycle` | Deliveries, receipts, callbacks, queued prompts | Which delivery, and its number in the notification | app |
| `anchor.rule_id`, `anchor.rule_kind` | Jobs, and requests about a notification | The Automation or Reminder; the kind is `automation`, `one_time`, `birthday` or `expiration` | app |
| `anchor.origin`, `anchor.notification.state`, `urgency` | Wherever a notification is known | Where it came from, its state after the work, and its urgency. When a delivery could not be recorded, the state is the one before the send | app |
| `outcome`, `anchor.reason` | Jobs | What became of the item, and why ([outcomes](#outcomes)). `job.outcome` says only whether the run ended with an error | app |
| `anchor.due_at`, `anchor.lag_seconds` | Scheduler, sweeper; `anchor.due_at` also on requests to complete a run early | When the work was due, and how late it began; which run was to be completed | app |
| `anchor.next_due_at`, `anchor.next_prompt_at` | Rules, and runs completed early; prompts | What comes next, or `none`. On a queued prompt it is the time in the row, whether or not one follows: see `anchor.prompt.again` | app |
| `anchor.prompt.again` | `anchor.sweeper.notification` that queued a prompt | As `prompts_again` on `Anchor delivery queued` | app |
| `anchor.tick_trace_id` | `anchor.scheduler.rule`, `anchor.sweeper.notification`, `anchor.reconciler.receipt` | The trace id of the tick or pass it was worked on in, with its leading zeros | app |
| `anchor.prompt.number`, `anchor.prompt.kind` | `anchor.sweeper.notification` | Which prompt; `escalation`, `calendar_step`, `snooze_replay` or `completion_grace_replay` | app |
| `anchor.delivery.queued_seconds`, `anchor.delivery.attempt_lag_seconds` | `anchor.delivery` | From the delivery being made, and from this attempt being due, to the dispatcher taking it. From whole seconds, so up to one off | app |
| `anchor.delivery.queued_ms` | `anchor.delivery` with an answer of Pushover's, or none in time | From the delivery being queued to that answer, retries included. Missing when it was queued before the server's last start, or while 1,000 others less than an hour old were remembered already | app |
| `anchor.delivery.attempt` | `anchor.delivery` | Which attempt | app |
| `anchor.delivery.claim_order` | `anchor.delivery` | `most_urgent_first`, or `oldest_first` after ten urgent ones | app |
| `anchor.delivery.lease_recovered` | `anchor.delivery` | An earlier try was cut off, and may have arrived | app |
| `anchor.delivery.provider` | `anchor.delivery` | `pushover` | app |
| `anchor.delivery.next_attempt_at`, `anchor.delivery.retry_rule`, `anchor.delivery.retry_clipped` | Deliveries that will be tried again | When; by `backoff`, `retry_after` or `quota`; cut to the end of the recovery window | app |
| `anchor.trigger`, `anchor.request_trace_id` | Reconciler | `timer` or `callback`, and the callback's own trace | app |
| `anchor.receipt.step` | `anchor.reconciler.receipt` | `cancel`, `expire` or `check` | app |
| `anchor.notification.replay` | Requests | The idempotency key was seen before: nothing new is sent | app |
| `anchor.action` | Requests | `acknowledge`, `complete`, `snooze`, `skip` or `cancel`; `complete_next` for a rule's next run | app |
| `api_key.refused_reason` | Requests whose API key was refused | As `reason` on `api key refused` | app |
| `anchor.response_link.refused_reason` | Refused response links | `missing`, `unknown_notification`, `unknown_token`, `link_expired`, `link_revoked`, `notification_ended`, `database_error` | app |
| `anchor.callback.refused_reason` | Refused callbacks | `unknown`, `no_credential`, `credential_mismatch`, `database_error` | app |
| `anchor.result_count` | `GET /v1/notifications` | How many | app |
| `anchor.due_automations`, `anchor.due_reminders`, `anchor.due_notifications`, `anchor.oldest_batch` | Ticks | How many were due, at most 100 of each | app |
| `anchor.failed` | `anchor.sweeper` | How many notifications failed | app |
| `anchor.receipts_canceled`, `anchor.receipts_expired`, `anchor.receipts_active`, `anchor.receipts_recorded` | `anchor.reconciler` | How many were looked at in each step, and how many left a trace | app |
| `anchor.steps_expired` | `anchor.sweeper.notification` | Calendar steps that passed unsent | app |
| `pushover.accepted`, `pushover.request_id` | `pushover.send` | Pushover's yes, and its own id for support | app |
| `pushover.acknowledged`, `pushover.expired` | `pushover.receipt` | What the receipt says | app |
| `pushover.confirmed` | `pushover.cancel` | The cancel was confirmed | app |
| `pushover.unreadable_answer` | `pushover.*` | The answer was not JSON | app |

### Outcomes

`outcome` and `anchor.reason` on the root span of an item.

<!-- table: outcomes -->

| Trace | `outcome` | `anchor.reason` |
| --- | --- | --- |
| `anchor.scheduler.rule` | `created`, `replayed` (the occurrence existed), `suppressed`, `missed_late`, `occurrence_passed`, `conflict` (another write was first), `held`, `nothing_to_send` | `global_pause`, `past_catch_up_grace`, `cutoff_passed`, `no_integration` |
| `anchor.sweeper.notification` | `queued`, `deferred`, `missed`, `prompts_ended`, `step_expired`, `not_due`, `already_accepted` (Pushover had taken it: ended, not sent again), `conflict`, `held` | "quiet_hours", "delivery_window", "quiet_hours_and_delivery_window", `deadline_passed`, `no_allowed_time`, `maximum_prompts_used`, `cutoff_passed`, `no_integration` |
| `anchor.delivery` | `accepted`, `retry_scheduled`, `suspended`, `failed`, `not_sent` | `notification_ended`, `already_accepted`, `deadline_passed`, `recovery_window_over`, `connection_unhealthy`, `no_integration`, `credentials_unreadable`, `refused_by_pushover` |
| `anchor.reconciler.receipt` | `canceled`, `receipt_expired`, `receipt_not_found`, `acknowledged`, `held`, `unchanged` (idle) | `provider_temporary`, `no_integration`, `credentials_unreadable` |

### The Request Line

One `http request` line at `INFO` for each request.

<!-- table: request-line -->

| Field | Value |
| --- | --- |
| `time`, `level`, `msg`, `service`, `env`, `trace_id`, `span_id` | On every line |
| `request_id` | The response's `X-Request-ID` |
| `method`, `status`, `duration_ms` | The request and its answer |
| `route` | The pattern without its method, or `unmatched` |
| `route_match` | Only when no route of the app's own matched: `unknown_path` or `method_not_allowed` |
| `path_prefix` | Only then: the start of the path, as far as it is [the app's own text](#what-is-shown-of-a-path) |
| `remote_addr` | The client's checked address |
| `content_type` | The kind of the answer: `application/problem+json`, `text/plain`, and so on. Missing for an answer without a body |
| `problem_code` | Why it was refused or failed |
| `limiter` | The rate limiter of a `429` |
| `credential` | With a status of 400 or more: `api_key`, `bearer_other`, `session_cookie`, or `none`. What was sent, not whether it was good |
| `key_id` | The public part of what was sent as an API key |
| `user_id`, `session_id`, `api_key_id` | Who made it, when known |
| `decisions` | A group: how many notable decisions of each kind |
| `decisions_dropped` | How many of those were not written |
| `routine` | A group: how many routine decisions of each reason |

Two refusals have a line of their own as well, at `WARN`, with `method`, `route`,
`route_match`, `path_prefix`, and `remote_addr`: `csrf validation failed`, with the
`reason`, and `rate limit exceeded`, with `limiter` and `retry_after_s` and without
the method. The second line comes from the limits of the sign-in routes alone; a
request that an API key's limit or one of Anchor's own limits refused has only its
request line.

A refused origin has a line like any other request. Its `request_id` was not
given to the caller, whose answer has no `X-Request-ID`.

### What Is Shown Of A Path

A path can hold a credential, so the raw one is never on a line, and the span's
`url.path` has only what is known to be harmless:

| The request | `url.path` | `path_prefix` |
| --- | --- | --- |
| Matched a route | The path. If a parameter of the route is marked as secret, the pattern: `/webhooks/pushover/receipts/{delivery_public_id}` | |
| Matched a route that takes any rest, such as `/v1/content/docs/{path...}` | The route's literal start and `REDACTED` | |
| Matched no route of the app's own | The leading segments that are the literal start of some route, then `REDACTED`: `/webhooks/REDACTED`, or `/webhooks/pushover/receipts/REDACTED` for a callback sent with a wrong method | The same start: `/webhooks/` |
| The same, and the whole path is such a start | The path: `/v1/content/docs` | The path |
| The same, and not even the first segment is | `REDACTED` | |
| Has percent-encoding, an empty segment, or a dot segment, and matched a route | The pattern | |

The rule behind it: a value in the place where any route has a secret parameter
is not recorded, whatever the method, whatever matched, and also when the request
was refused before the router. Here that is `{delivery_public_id}`, the last part
of a receipt callback, which is all a caller needs to use it. Its limit: a secret
put where an ordinary route takes an ordinary parameter, such as a notification's
id, is shown like one. The public id of a response link is shown too; without the
token, which is in a header, it opens nothing. Query strings are never recorded.

### Anchor's Lines

Beside the request line. **One failure has one line,** where its ids are known. A
line about a notification has `notification_id`, `user_id`, `origin` and, when it
came from a rule, `rule_id` and `automation_id`; one about a delivery also
`delivery_id` and `cycle`.

<!-- table: log-lines -->

| Line | Level | Fields | Meaning |
| --- | --- | --- | --- |
| `Anchor notification created` | INFO | `state`, `urgency`, `due_at`; `reason`, `paused_until` | `state` "queued": it will be sent. "suppressed": nothing will be. "completed": the owner completed this run before it was due, so nothing will be either, and `Anchor automation run completed early` follows |
| `Anchor notification ended` | INFO | `state`, `reason` | It is over, and nothing more is sent. The words are those of `anchor_notifications_ended_total`: "sent" with "delivered" is an `inform` notification that Pushover took. Not for a run completed early, or for those deleted with their Automation or account. One change of the owner's that ends many has a line for each of the first 100, without `origin` |
| `Anchor automation run completed early` | INFO | `due_at`, `next_due_at` | The owner completed the run of `due_at` before it was due. The rule's next run is `next_due_at`, "none" if there is none |
| `Anchor notification answered` | INFO | `action`, `state`, `already_ended`, `next_prompt_at` | `already_ended`: the answer changed nothing |
| `Anchor scheduler due-automation summary` | INFO | `due_automations`, `scheduler_lag_seconds` | Once a tick with due Automations |
| `Anchor delivery queued` | INFO | `next_prompt_at`, `prompts_again`, `urgency`, `escalation_position` or `calendar_step`, `snooze_replay`, `completion_grace_replay` | A prompt became a delivery. `prompts_again` says whether Anchor will prompt once more if nobody answers. When it is false, `next_prompt_at` is only what the row says: nothing is sent then, because an `inform` notification has ended by that time, all prompts are used, or the deadline comes first |
| `Anchor delivery accepted` | INFO | `attempt`, `queued_ms`, `queued_seconds`, `next_prompt_at`, `urgency` | Pushover took it. `queued_ms` is exact, and missing when the delivery was queued before the server's last start or while 1,000 others less than an hour old were remembered already; `queued_seconds` is from whole seconds. For a birthday or an expiration, read `next_prompt_at` from the queued line: here it is a minute later, or the end of an Emergency's receipt, and no step is due then |
| `Anchor delivery retry scheduled` | WARN | `attempt`, `next_attempt_at`, `retry_rule`, `clipped`, `safe_error`, `error_kind` | Pushover failed, and it will be tried again |
| `Anchor delivery suspended for invalid credentials` | WARN | `attempt`, `safe_error` | Every delivery of this owner now waits |
| `Anchor delivery failed` | ERROR | `attempt`, `safe_error` | Refused for good; the message is lost |
| `Anchor delivery recovery window exhausted` | ERROR | `last_error`, `queued_seconds` | 24 hours of failures; the message is lost |
| `Anchor delivery sent but not recorded` | ERROR | `receipt_lost`, `error_kind`, `error` | Pushover has the message and saving that failed |
| `Anchor delivery lease recovered` | WARN | `previous_worker_present` | An earlier try was cut off, so the message may arrive twice |
| `Anchor queued delivery held because the Pushover connection is unhealthy` | WARN | `reason`, `repeats`, `unhealthy_since` | Once an hour for each delivery |
| `Anchor queued delivery held because its Pushover credentials cannot be read` | ERROR | `reason`, `repeats`, `error_kind` | Once an hour for each |
| `Anchor queued delivery deferred because no integration is configured` | WARN | `reason`, `repeats` | Once an hour for each |
| `Anchor notification delivery deferred because no integration is configured` | WARN | `reason`, `repeats` | A prompt; once an hour for each |
| `Anchor scheduled delivery deferred because no integration is configured`, `Anchor scheduled Reminder deferred because no integration is configured` | WARN | `reason`, `repeats` | A rule whose owner's credentials went away in the same moment |
| `Anchor held delivery resumed` | INFO | `held_seconds` | It is sent now |
| `Anchor automatic reminders ended` | INFO | `escalation_position`, `urgency` | All prompts were used; it stays open |
| `Anchor emergency receipt acknowledged` | INFO | `state`, `next_prompt_at` | Seen at Pushover |
| `Anchor emergency receipt expired` | INFO | `decided_by` | "pushover" said so, or "anchor_clock" closed it without asking |
| `Anchor emergency receipt no longer available` | WARN | `safe_error` | Pushover answered 404 |
| `Anchor emergency receipt retained` | INFO | | An `inform` Emergency goes on ringing until acknowledged |
| `Anchor emergency receipt left for the next pass` | WARN, ERROR | `step`, `reason`, `repeats`, `error_kind` | `step` "cancel": the phone may go on ringing. "check": an answer is not seen yet. Once an hour |
| `Anchor emergency receipt canceled`, `Anchor emergency receipt cancellation accepted` | INFO | `receipt_count` on the second | Pushover confirmed the cancel: by the reconciler, or at once |
| `Pushover receipt cancellation failed`, `Pushover receipt cancellation skipped` | WARN, ERROR | `receipt_count`, `reason`, `error_kind` | The reconciler tries again |
| `Pushover connection test passed`, `Pushover connection test failed` | INFO, WARN | `safe_error`, `error_kind` | The test in Settings |
| `Pushover connection health not saved` | WARN | `connection_health`, `error_kind` | The work went on |
| `Anchor response links not revoked` | WARN | `error_kind` | They can change nothing, because the notification has ended |
| `Anchor callback verified` | INFO | | Pushover called back |
| `Anchor callback verification failed` | WARN | | The credential does not fit |
| `Anchor callback not checked`, `Anchor response link not checked` | ERROR | `error_kind` | The database failed, and the caller was told that the link is invalid |
| `api key refused` | WARN | `reason`, `key_id`, `route` | `malformed_header`, `malformed`, `invalid`, `revoked`, `expired`, `suspended`, `not_yet_valid`, `ip_not_allowed`. None when a limiter refused the request |
| `Anchor worker item failed` | ERROR, WARN | `worker`, `repeats`, `error_kind`, `error` | One rule, notification, delivery or receipt. WARN when Pushover refused. The first time, then once an hour for each `error_kind` |
| `Anchor worker item interrupted` | INFO | `worker`, `error_kind` | A stop cut the work off |
| `Anchor sweeper failed for many notifications` | ERROR | `failed_count`, `unlogged_count` | More than 10 new failures in one tick |
| `Anchor worker iteration failed` | ERROR | `worker`, `repeats`, `error_kind` | A loop could not read its work. At most once a minute |
| `Anchor backlog not measured` | WARN | `repeats`, `error_kind` | The backlog gauges keep their last values. At most once an hour |
| `Anchor automation bulk action completed` | INFO | `action`, `requested_count`, `succeeded_count`, `failed_count` | Counts |
| `Anchor automation bulk action failed for one` | ERROR, WARN | `automation_id`, `action`, `error_kind` | At most 10 for each request |

`worker` is "scheduler", "notification_sweeper", "dispatcher" or
"receipt_reconciler". `safe_error` is what Pushover's answer meant:
"invalid_credentials", "invalid_content", "provider_temporary",
"provider_missing_receipt", "provider_rate_limited" or "provider_quota_exhausted".

### Decisions

A decision is a choice that is not an error and still changes the outcome. Every
one is an event named `decision` on the span it happened in, and is counted on
the root span, on the request line, and in the metric `decisions`. The root
span of a job has `job.decisions.<kind>` and `job.routine.<reason>`; that of a
request has `request.` in place of `job.`.

- A **notable** one also has a `decision` line with `kind`, `reason`, and its facts. Those marked † have none, because a line of their own says it already, with more.
- A **routine** one fires on healthy work and has no line. Search the request lines for it, or the traces for its event:

  ```logql
  {service_name="anchor-api"} |= "already_ended" | json | msg="http request" | routine_already_ended > 0
  ```

  ```traceql
  { resource.service.name = "anchor-api" && event:name = "decision" && event.reason = "already_ended" }
  ```

<!-- table: decisions -->

| Kind | Meaning | Notable reasons | Routine reasons |
| --- | --- | --- | --- |
| `credential_rejected` | A token, cookie, code or key was not accepted | Access token, and the request went on as anonymous: `access_token_unknown_key` (names a key the server does not have. For many people at once, a key was replaced without keeping the old one. The name is read before the signature is checked, so a forged cookie, or one from another environment, gives the same reason), `access_token_invalid` (any other check failed). API key, with the public `key_id` and the caller's `address`; the answer is "invalid_token" for all: `api_key_not_recognised` † (no such key or a wrong secret, not told apart; "invalid" on the line), `api_key_revoked` †, `api_key_expired` †, `api_key_suspended` †, `api_key_not_yet_valid` †, `api_key_address_not_allowed` † ("ip_not_allowed" on the line). E-mail code, with `challenge_id` and `purpose`; the answer is "invalid_email_code" for all: `email_code_wrong`, `email_code_last_attempt` (wrong, and it was the last try), `email_challenge_not_live` (used, expired, out of tries, or never there), `pending_email_changed` (right code, but the account waits for another address) | `access_token_expired` (every five minutes for every browser), `bearer_malformed`, `api_key_malformed` (not in the shape of a key; with `key_id` and `address` when only the end is wrong). Both have the line "api key refused" all the same. `refresh_cookie_missing`, `refresh_token_malformed`, `refresh_token_unknown` (its session has ended), `challenge_cookie_missing` (the code came from another browser), `reset_grant_missing`, `reset_grant_not_live` (used or expired), `oauth_code_missing` (the provider sent the browser back without a code; `provider_error` is "access_denied" when the person cancelled) |
| `session_ended` | The app ended a session, or found it already ended | Ended now: `refresh_token_reused` † (an old refresh token came back after `superseded_for_s` seconds), `refresh_limit_reached` †, `password_reset` †, `password_changed` †. Found ended, behind an access token that was still valid: `session_row_gone`, `user_gone` | None |
| `blocked` | A limit or a rule refused the work | `rate_limited` † (with `limiter` and `retry_after_s`), `csrf_token_missing` † (no `X-CSRF-Token` header), `csrf_cookie_missing` † (a header, and no cookie to compare it with: the browser does not send it), `csrf_token_mismatch` † (both, and they differ) | `origin_not_allowed` (CORS, with the `origin_host`) |
| `followup_skipped` | A follow-up was not needed, not done or put off | `reset_code_not_needed` (no account, or one without a password: not told apart), `reset_code_not_delivered` †, `notice_not_sent` † (which `notice`), `cleanup_limit_reached` † (which `resource`) | None |
| `followup_done` | A follow-up was done, where the answer must not show whether it was | None | `reset_code_emailed` (`password reset code sent` has it with the address) |
| `fallback_used` | The first method or value could not be used and another was | `refresh_token_recovered` † (the answer with the new token was lost on the way) | `refresh_token_in_grace` (another tab had just refreshed), `provider_email_unverified` (signed in by the provider's account alone) |
| `request_repeated` | The same work was asked for or done again | See below | `refresh_state_changed` (another request changed the session first; which `attempt`), `address_changed_owner` (somebody signed up with the address in the same moment) |
| `treated_as_empty` | Nothing was there, and that counted as success | None | `logout_matched_no_session`, `provider_not_connected` |
| `record_set_aside` | Something that could not be read was left out | None | Content files, with `count` and the first `file`: `front_matter_unreadable` (shown without its title and the rest). `content metadata not read` names all files once, when the list changes |
| `answer_reclassified` | One outcome was answered as another | `failed_after_session_ended` † (a failure answered `401` because the session is gone; the replaced `error_kind`), `issuer_unreachable` † (a failed check of an ID token counted as Google being down) | None |

Anchor's own. All about a rule, a notification or a delivery have the ids of it
beside the facts named here.

<!-- table: decisions -->

| Kind | Meaning | Notable reasons | Routine reasons |
| --- | --- | --- | --- |
| `notification_suppressed` | The global pause: nothing will be sent | `global_pause` † (created suppressed; `paused_until`), `pause_started` (turning the pause on ended `count` open ones; `first_notification_id`) | None |
| `notification_missed` | Marked Missed | `deadline_passed` (`deadline_at`, `prompts_sent`, `state_before`), `deadline_passed_in_queue` (before it was sent; `queued_s`), `no_allowed_time` (`quiet_hours` and `delivery_window` left none before `deadline_at`), `past_catch_up_grace` (created `late_s` after its time; the owner's limit is `grace_s`), `superseded_by_next_run` (the Automation ran again; `next_notification_id`) | None |
| `prompt_deferred` | A prompt, or a rule's next run, was moved to another time | One prompt, to `until`: `quiet_hours`, `delivery_window`, `quiet_hours_and_delivery_window` (with the settings that decided as `quiet_hours` and `delivery_window`, such as "22:00-06:00", in the owner's local time), `completion_grace` † (acknowledged, not completed). Many rules, for one user: `timezone_changed` (`count` moved: `automations`, `birthdays`, `expirations`; not `finished` when a rule that cannot be computed stopped it, with the new zone saved), `birthday_policy_changed` (`count`) | None |
| `prompt_skipped` | A prompt, a step or a whole occurrence passed without a send | `occurrence_cutoff_passed` (a birthday or expiration picked up after `cutoff_at`; `next_due_at`), `steps_cutoff_passed` (`steps_expired`), `step_has_no_allowed_time` (one `step`; `next_prompt_at`), `later_steps_folded` (`count` steps already due went into this prompt), `notification_ended` (it had ended, in `state`, before its delivery was sent), `nothing_to_send` (a rule without text or time; once an hour), `step_not_due` (the sweeper looked at a birthday or an expiration while no step was due. Normal from a minute after each of its prompts until the next step or the cutoff; once an hour) | None |
| `delivery_held` | Something is due, is not sent, and stays waiting. Counted at every try; its line comes once an hour | `connection_unhealthy` † (`unhealthy_since`), `no_integration` †, `credentials_unreadable` †, `credentials_refused` † (Pushover refused them now), `tick_ended_by_error` (the scheduler stopped at `rule_id`; `rules_left`, `reminders_not_read`) | None |
| `gave_up` | Anchor stopped for good, or an owner's change stopped it | `maximum_prompts_used` † (`prompts_sent`), `last_receipt_expired` (the last Emergency was not acknowledged), `recovery_window_over` † (`last_error`), `content_refused` † (`attempt`), `receipt_never_given` †, `schedule_ended` (no next run). By the owner: `credentials_cleared` (canceled `count` notifications), `credentials_changed` (`receipts_canceled`), `reminder_changed` and `reminder_deleted` (`count` open notifications), `automation_deleted` (its notifications are deleted too), `account_deleted` | None |
| `duplicate_ignored` | A repeat or a lost race: nothing new was done | `already_accepted` (a notification that asks for no answer was still open although Pushover had taken it, in `accepted_delivery_id`: it is ended, and nothing is sent again; `accepted_at`, or "none" when only the attempt was saved; `state_before`), `idempotency_key_seen` (the first notification was returned, in `state`; without a line when the scheduler met its own again after a run that failed), `reminder_key_seen` (the first Reminder was returned) | `already_ended` (an answer or change came after the end, or while snoozed; `state`, `wanted`), `changed_meanwhile` (the sweeper lost to another write), `rule_claimed_elsewhere`, `claim_lost` (counted only) |
| `request_refused` | A caller was refused: which rule, where the answer does not say it | `idempotency_key_reused` (names the notification that has the key; without a line when it is the scheduler, whose rule has its own), `bulk_item_refused` (`count` items of a bulk `action` with one `error_code`). Response links, answered 404 or 410: `link_missing`, `link_unknown_notification`, `link_unknown_token`, `link_expired`, `link_revoked`, `link_notification_ended`, `link_not_checked` †. Receipt callbacks, answered 404: `callback_unknown`, `callback_without_credential`, `callback_mismatch` †, `callback_not_checked` † | None |
| `request_repeated` | The same message will be sent again | What set the delay: `backoff` †, `retry_after` †, `quota` † (`attempt`, `delay_s`, `clipped`, `safe_error`). It may arrive twice: `lease_recovered` †, `sent_not_recorded` † (`receipt_lost`) | None |
| `answer_reclassified` | Pushover's answer was read as something its status does not say | `read_as_bad_credentials` (its text has the word `matched`; suspends the owner), `read_as_bad_content` † (it has neither word), `unreadable_answer` † (not JSON), `receipt_missing` † (accepted, and counted as failed), `quota_exhausted` † and `short_limit` † (both a 429), `receipt_not_found` † (404: counted as expired), `cancel_not_found` (404: counted as canceled), `refused_without_reason` † (a receipt check or cancel), `shown_as_unavailable` † (the owner's test said only "unavailable"; `safe_error`) | None |
| `followup_skipped` | Something at Pushover was put off or dropped | Until the next pass, with `step`: `pushover_unavailable` †, `receipt_credentials_missing` †, `receipt_credentials_unreadable` †. `cancel_failed` †, `cancel_without_credentials` † (`count` receipts), `closed_by_own_clock` †, `receipt_left_active` †, `answered_during_send` † (`receipt_lost`), `pass_ended_by_error` (`receipts_left_in_step`, `active_receipts_not_read`; once an hour) | `pass_ended_after_answer` (`count` receipts wait 30 s more) |
| `fallback_used` | The normal order of work was not enough | None | `oldest_batch_too` (more than 100 prompts were due), `oldest_delivery_claimed` (after ten urgent ones in a row) |

These lines say it already, for the reasons marked †:

| Reason | Line |
| --- | --- |
| "global_pause" | `Anchor notification created`, then `Anchor notification ended` |
| "completion_grace" | `Anchor emergency receipt acknowledged`, or `Anchor notification answered` |
| "connection_unhealthy", "no_integration", "credentials_unreadable" | `Anchor ... held because ...`, `Anchor ... deferred because ...` |
| "credentials_refused" | `Anchor delivery suspended for invalid credentials` |
| "maximum_prompts_used" | `Anchor automatic reminders ended` |
| "recovery_window_over" | `Anchor delivery recovery window exhausted` |
| "content_refused", "receipt_never_given" | `Anchor delivery failed` |
| "backoff", "retry_after", "quota" | `Anchor delivery retry scheduled` |
| "lease_recovered" | `Anchor delivery lease recovered` |
| "sent_not_recorded", "answered_during_send" | `Anchor delivery sent but not recorded` |
| Those of `answer_reclassified` | The failure's own line: `Anchor delivery retry scheduled`, `Anchor delivery failed`, `Pushover connection test failed`, `Anchor worker item failed`, `Anchor emergency receipt no longer available` |
| Those with `step` | `Anchor emergency receipt left for the next pass` |
| "cancel_failed", "cancel_without_credentials" | `Pushover receipt cancellation failed`, `... skipped` |
| "closed_by_own_clock" | `Anchor emergency receipt expired` |
| "receipt_left_active" | `Anchor emergency receipt retained` |
| "link_not_checked", "callback_not_checked", "callback_mismatch" | `Anchor response link not checked`, `Anchor callback not checked`, `Anchor callback verification failed` |

### Problem Codes

`problem_code` on the line, `problem.code` on the span. The caller gets the same
code in a problem document, a receipt callback too, but for these:
`cors_origin_not_allowed`, `unknown_path`, `method_not_allowed`,
`invalid_csrf_token` outside `/v1/`, and `rate_limited` on `/auth/...` are answered
in plain text without the code, and `client_closed_request` with nothing.

<!-- table: problem-codes -->

| Code | Status | Meaning |
| --- | --- | --- |
| `unauthorized` | 401 | Not signed in, or the session has ended. For the reset of a password: no live grant |
| `invalid_credentials` | 401 | Wrong password, or no such account |
| `invalid_email_code` | 401 | The code or its challenge was not accepted |
| `invalid_refresh_token` | 401 | The refresh token was missing or not accepted |
| `invalid_token` | 401 | The API key was not accepted |
| `recent_auth_required` | 403 | The last confirmation is too old |
| `unknown_path` | 404 | No route has this path |
| `method_not_allowed` | 405 | A route has this path, under another method. The answer's `Allow` header names them |
| `invalid_csrf_token` | 403 | The CSRF header is missing or wrong; the `reason` on `csrf validation failed` says which |
| `cors_origin_not_allowed` | 403 | The origin is not in the list |
| `api_key_not_allowed` | 403 | A bearer value on a route that takes no API keys. It was not checked |
| `insufficient_scope` | 403 | The API key does not have the route's action |
| `password_auth_unavailable` | 422 | The account has no password |
| `oauth_identity_not_linked`, `oauth_identity_already_linked`, `oauth_provider_already_connected`, `unsupported_oauth_provider` | 422 | The provider cannot be used or connected |
| `rate_limited` | 429 | A limiter refused it; see `limiter` |
| `bad_request` | 400 | The body or the query cannot be read |
| `validation_error` | 422 | A field is not valid. The answer names it; the line does not |
| `session_not_found`, `api_key_not_found`, `docs_page_not_found`, `legal_page_not_found` | 404 | Not there, or not this user's |
| `api_key_revoked` | 409 | A revoked key cannot be changed |
| `client_closed_request` | 499 | The client went away |
| `internal_error` | 500 | A fault of ours. `unhandled api error` has it |

Anchor's own:

<!-- table: problem-codes -->

| Code | Status | Meaning |
| --- | --- | --- |
| `delivery_integration_required` | 409 | The owner has no Pushover credentials |
| `active_automations_require_delivery` | 409 | Credentials cannot be cleared while a rule has a future run |
| `anchor_settings_required` | 404 | The owner has no settings yet |
| `idempotency_conflict` | 409 | The key was used for other content |
| `not_found` | 404 | No such rule or notification, or not this user's |
| `invalid_anchor_configuration` | 422 | A field of a rule, a notification or the settings is not valid, or a stored schedule is not |
| `invalid_cursor` | 400, or 422 for Reminders | A page's cursor does not fit the list |
| `notification_action_conflict` | 409 | The answer does not fit the notification's state or kind |
| `invalid_snooze_time`, `snooze_after_deadline` | 422 | The snooze is in the past, or too late |
| `automation_inactive`, `automation_ended`, `automation_not_completion_required` | 409 | The Automation is paused, has no next run, or has nothing to complete |
| `open_notification_requires_action`, `upcoming_run_started`, `complete_next_unavailable` | 409 | The next run cannot be completed early |
| `reminder_started`, `reminder_deleted` | 409 | The Reminder has fired, or was deleted |
| `policy_conflict` | 409 | The birthday policy changed in the same moment |
| `provider_cancellation_failed` | 503 | Pushover did not confirm a cancel, so nothing was deleted |
| `pushover_invalid_credentials`, `pushover_invalid_content` | 422 | Pushover refused the connection test |
| `pushover_unavailable` | 503 | Pushover failed, or its limit was reached. `shown_as_unavailable` says which |
| `response_link_invalid` | 404 | The response link was not accepted |
| `response_link_expired` | 410 | It was once good |
| `callback_not_found` | 404 | The receipt callback was not accepted |

### Wait Reasons

<!-- table: wait-reasons -->

| Reason | Why |
| --- | --- |
| `constant_time_answer` | A password-reset answer is held to 1 to 1.25 s, so its time does not tell whether the account exists |

Anchor's own:

<!-- table: wait-reasons -->

| Reason | Why |
| --- | --- |
| `provider_slot` | Anchor makes at most two calls to Pushover at once; this one waited for its turn |

### Metrics

Prometheus also puts `service_name`, `job`, and `host` on each.

<!-- table: metrics -->

| Metric | In Prometheus | Labels | Values | From |
| --- | --- | --- | --- | --- |
| `http.server.request.duration` | `http_server_request_duration_seconds_bucket`, `_count`, `_sum` | `http.request.method`, `http.route`, `http.response.status_code`, `error.type` | The pattern, also for a request refused before the router. `unmatched` only when no pattern matches | library |
| `db.client.operation.duration` | `db_client_operation_duration_seconds_bucket`, `_count`, `_sum` | `db.operation.name`, `db.system.name` | Here the operation is the database package's method, such as `sql.conn.query`, and not `SELECT` | library |
| `db.sql.connection.*` | `db_sql_connection_open`, `db_sql_connection_wait_total`, ... | `db.system.name`, and `status` (idle, inuse) on some | The connection pool | library |
| `decisions` | `decisions_total` | `kind` | The kinds above, routine ones included. Never a reason | app |
| `auth.attempts` | `auth_attempts_total` | `method`, `outcome` | password, email_code, google, github, api_key, refresh; ok, refused, failed | app |
| `emails.sent` | `emails_sent_total` | `type`, `outcome` | The `type` of `email sent`; sent, failed | app |
| `rate_limit.refused` | `rate_limit_refused_total` | `limiter` | As `limiter` on the line | app |
| `wait` | `wait_seconds_total` | `reason` | The reasons above | app |
| `job.runs` | `job_runs_total` | `job.name`, `outcome` | ok, error, idle, interrupted | app |
| `job.duration` | `job_duration_seconds_bucket`, `_count`, `_sum` | `job.name`, `outcome` | | app |
| `job.last_run` | `job_last_run_seconds` | `job.name` | Unix time at which the last run ended, however it did | app |
| `job.last_success` | `job_last_success_seconds` | `job.name` | Unix time of the last run that ended `ok` or `idle` | app |

Anchor's own:

<!-- table: metrics -->

| Metric | In Prometheus | Labels | Values | From |
| --- | --- | --- | --- | --- |
| `anchor.notifications.created` | `anchor_notifications_created_total` | `origin`, `state` | automation, reminder, api; queued, suppressed, completed (a run completed early) | app |
| `anchor.notifications.ended` | `anchor_notifications_ended_total` | `state`, `reason` | sent, acknowledged, completed, skipped, canceled, missed, suppressed, delivery_failed; delivered, owner, pushover, deadline, catch_up_grace, no_allowed_time, superseded, global_pause, recovery_window, refused, credentials_cleared, reminder_changed, reminder_deleted | app |
| `anchor.scheduler.lag` | `anchor_scheduler_lag_seconds_bucket`, `_count`, `_sum` | `rule_kind` | automation, one_time, birthday, expiration. One for each rule worked on; those held are not in it | app |
| `anchor.backlog.items` | `anchor_backlog_items` | `queue` | The [queues](#backlog-queues), empty ones too | app |
| `anchor.backlog.oldest` | `anchor_backlog_oldest_seconds` | `queue` | 0 when the queue is empty | app |
| `anchor.provider.duration` | `anchor_provider_duration_seconds_bucket`, `_count`, `_sum` | `operation`, `outcome` | pushover.send, pushover.receipt, pushover.cancel; ok, refused (4xx), limited (429), failed (5xx, no answer, or not JSON). Without the wait for a slot | app |
| `anchor.delivery.results` | `anchor_delivery_results_total` | outcome, urgency, error_type | accepted, retry_scheduled, suspended, failed, and not "not_sent"; routine, important, emergency; a `safe_error` | app |
| `anchor.delivery.send.duration` | `anchor_delivery_send_duration_seconds_bucket`, `_count`, `_sum` | outcome | accepted, error. The wait for a slot included | app |
| `anchor.delivery.time_to_accept` | `anchor_delivery_time_to_accept_seconds_bucket`, `_count`, `_sum` | urgency | From the delivery being queued, retries included. Not from `due_at`. From whole seconds, so each can be one off | app |

- `auth.attempts` counts a password-reset or recent-auth check nowhere, an OAuth callback only when its state was accepted and it was a sign-in, and a refresh only when it brought a token.
- A label's dots become underscores: `job_name`, `http_route`.
- `increase()` does not see the first count of a series ([more](#when-a-metric-shows-nothing)).
- `job_runs_total` of a command that is a new process each time starts at 1 on every run, so `increase()` shows nothing. Use `job_last_run_seconds` and `job_last_success_seconds`. Its series end minutes after the run: ask with `last_over_time(...[3d])`.

### Backlog Queues

Measured once a minute by a query that only reads. A gauge is what the last
measurement found.

<!-- table: backlog-queues -->

| `queue` | What waits | Since |
| --- | --- | --- |
| `rules_due` | Automations and Reminders that are due | `next_due_at` |
| `rules_without_integration` | The same, of owners without Pushover credentials. The scheduler does not see them | `next_due_at` |
| `prompts_due` | Notifications whose prompt is due | `next_prompt_at`, `snoozed_until` |
| `prompts_behind_delivery` | The same, waiting because an earlier delivery is still queued or its receipt is still active | `next_prompt_at`, `snoozed_until` |
| `deliveries_due` | Deliveries the dispatcher could take now | The delivery's creation |
| `deliveries_retrying` | Deliveries whose next attempt is later. Those with unreadable credentials are here | The delivery's creation |
| `deliveries_held` | Deliveries of owners whose connection is unhealthy or gone | The delivery's creation |
| `receipts_active` | Emergencies that ring, as far as Anchor knows | Pushover's acceptance |
| `receipts_to_cancel` | Receipts Pushover has not confirmed canceled: phones that may ring for nothing | The cancellation |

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

Anchor's own:

<!-- table: error-kinds -->

| Kind | Meaning |
| --- | --- |
| `invalid_credentials`, `invalid_content` | Pushover refused the token or user key; or the message, a receipt check or a cancel |
| `provider_temporary`, `provider_rate_limited`, `provider_quota_exhausted`, `provider_missing_receipt` | Pushover failed, set a limit, has no quota left, or gave no receipt. A call without an answer has the network's own word, such as `timeout` |
| `notification_conflict` | Another write changed the row first |
| `notification_not_found`, `automation_not_found`, `reminder_not_found`, `settings_not_found` | The row is gone |
| `idempotency_conflict` | The key belongs to other content |
| `no_integration`, `credential_ciphertext_invalid` | No Pushover credentials, or credentials that cannot be decrypted |
| `automation_inactive` | It was paused in the same moment |
| `invalid_schedule`, `invalid_automation`, `invalid_reminder`, `invalid_document` | A stored rule that cannot be worked with |

## What Is Not Recorded, And The Limits

Left out on purpose:

- **What a notification says**, and a rule's name: they are often about a person. They are only in the database.
- **Credentials.** No Pushover token or user key, API key, response token, code, cookie or header. An API key appears as its public id.
- **Pushover's receipt ids and the callback's id**, because whoever has one can use it. A callback's `url.path` is its pattern.
- **Pushover's own error text.** It can quote the message. `matched` and `http_status` say how it was read.
- **Which timezone** an owner moved from and to: it says where a person lives. `home_timezone` is in the database.
- **Whether an account exists**, where a caller could learn it, and whether a refused API key's id exists.
- **Request and response bodies, headers, and query strings**, the names of the parameters too. So requests to the same list cannot be told apart by their filters or page, but [partly by their statements](#13-what-did-this-one-address-do).
- **Raw paths, where they could hold a secret**, and what a caller made up in a path nobody serves ([the rule and its limits](#what-is-shown-of-a-path)).
- **Anything about the key behind `api_key_not_allowed`** but its shape and its public id. It is refused without being looked up.
- **An error's text on a span.** It is on the line of the same trace.
- **Each check of an active receipt**, and each quiet tick. They are counted.
- **How many notifications went with a deleted Automation.** Its rows are gone, and counting them would be another query.
- **The reasons for a plain refusal** that the problem code says already.

Limits to know when reading:

| Limit | What you see |
| --- | --- |
| A tick records at most 40 statements; an item 100, and 20 calls and waits, 5 of them kept for failed or slow ones; a request 200 and 50; the cleanup 200 | `db.spans_refused`, `client.spans_refused` on the root |
| A request or a run writes at most 50 decisions, and the same kind and reason 3 times | `decisions_dropped`. The totals and the metric count all |
| A routine decision has no line | The `routine` group on the request line; `job.routine.<reason>` on the root; its event, at most 3 for each reason |
| A held item, `tick_ended_by_error`, `pass_ended_by_error` and `Anchor worker item failed` speak once an hour | `repeats` counts the tries between, where the line has it. The metric counts every one. A restart starts the hour again |
| A decision is recorded when it is made, also when the work around it failed afterwards | A decision whose result is not in the database. The same trace has the error |
| A run that found nothing has no trace | `job_runs_total{outcome="idle"}` |
| A process that was killed | Its last seconds of traces and metrics are lost, an unfinished job's trace too. The line `Anchor delivery lease recovered` follows when it was sending |
| `increase()` does not see the first count of a series after a start | For something rare, count lines in Loki, or read the counter itself ([more](#when-a-metric-shows-nothing)) |
| `sum` over the gauges would add the values of two processes in the minutes of a deploy | Use `max by (queue)` |
| Traces end after 14 days, lines after 30, metrics after 90 | The database alone has the older history, without the reasons |
| A wait under 50 ms has no span | It is in `wait_seconds_total` |
| The preflight of an allowed origin | Only the span, with an empty `client.address` and without `request.id` |
| A token refresh that succeeded | Neither the user nor the session ([question 9](#9-why-could-this-person-not-sign-in-or-why-were-they-signed-out)) |
| A queue that fills and empties within a minute | Nothing in `anchor_backlog_items`. It is in `queued_ms` |
| `GET /health` | Nothing at all |
| Anyone can send a `traceparent` header | One trace can hold requests of strangers |
| The collector was down | The time has lines, read later from Docker's files, and no traces or metrics |
| The cleanup's lines | Not in Loki when it is run with `docker exec` ([question 11](#11-did-the-last-cleanup-run-what-did-it-do-and-what-is-left)) |
| The last minute | Not in Prometheus yet |

## Keeping This Guide

For whoever changes Anchor; nothing here helps an investigation. The rules for
recording something are in [Operations](../operations.md#logs-traces-and-metrics).
This file began as the boilerplate's. A name that is recorded goes in its table in
the same change; `go test ./internal/guidetest` fails until the tables and the code
agree. The order of the checks is compared by `internal/routes/burst_test.go`, which
sends requests that fail several at once. Kinds and reasons are registered in
`internal/vocabulary`. For a merge of the boilerplate, take its changes to the first
of two tables, and leave out what Anchor does not have.
