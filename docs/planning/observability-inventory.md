# Observability inventory

Written 2026-12-23 from `origin/main` at `89891ce4`. Line numbers are for that commit. Paths are under `internal/` unless they start with `cmd/`, `docs/` or a root file name. The method and the model are Suzu's (`Suzu/docs/planning/observability-inventory.md`). "The template" is go-boilerplate at `112266e5`.

This is a read of the code. No Go code changed, nothing ran against production, and Pushover was not called. Section 13 lists what was not verified.

**Built.** Slices 1 to 5 came with #10, slices 6 to 8 with #11, and what a blind test of the guide asked for with the pull request after that. What is recorded now is in [Investigating](../guides/investigating.md), and this page stays as it was found. Decided differently: points 1 and 10 are the backlog gauges, because the SQL leaves those rows out and nothing in Go knows them; point 57 has no decision, because the problem code on the request line says it; points 58 and 59 use the template's kinds `credential_rejected` and `blocked`; the counter is `decisions`, the template's name. The six faults are not fixed; the guide says how to recognise each.

## The findings that matter most

1. **The callback credential is in the logs.** The request line prints the raw path of `/webhooks/pushover/receipts/{delivery_public_id}` (`middleware/logging.go:71`, `:91-97`). The span hides it (`middleware/span_path.go:16`); the log does not. Confirmed with a throwaway test through the real middleware chain.
2. **Three of the four delivery loops leave no trace, and most reasons for "late" or "never" leave no record.** Quiet hours, the global pause, a passed cutoff and an unhealthy connection change the outcome without a line. See section 6.
3. **A loop's failure does not say whose it was.** `Anchor worker iteration failed` (`service/workers.go:100`) is the only line for every unexpected failure. It has no user, notification or delivery id and no trace id.
4. **One bad row can stop a whole loop.** The scheduler returns at the first unexpected error (`service/workers.go:134`, `:151`), so one Automation that always fails holds back every rule behind it. The reconciler does the same (`:1157`, `:1207`). These are existing behaviours, not part of this pass, but telemetry must make them visible. See section 13.
5. **A suspended delivery is unbounded.** While a connection is unhealthy, each queued delivery is claimed once a minute for as long as it exists (`service/workers.go:771`): 1,440 traces a day each, none saying why.
6. **No line says that a notification was created or answered.** The request line has only a method, a path and a status, and no user id.

## 1. The questions

| # | Question | Where the answer has to come from |
|---|---|---|
| 1 | **Why was this notification late?** Scheduler lag, quiet hours, a delivery window, a queue behind urgent work, a retry, Pushover being slow, a restart | Scheduler, sweeper and dispatcher traces; `prompt_deferred`, `delivery_held`, `request_repeated` |
| 2 | **Why was it never delivered,** or why did it end Missed, Suppressed or Delivery Failed? | Decision kinds `notification_missed`, `notification_suppressed`, `gave_up`, `delivery_held`; the attempts table |
| 3 | **Why did my phone ring twice, or go on ringing after I answered?** Prompt repeat, completion grace, a recovered lease, a missing receipt, a receipt that could not be canceled | `anchor.delivery` traces of one notification; receipt reconciliation |
| 4 | **A service says it sent a notification. What did Anchor do with it?** Refused key, refused request, replay, suppressed, queued, accepted | The request's trace, continued from the caller, then every trace with the same notification id |
| 5 | **Why did this Automation or Reminder not fire, or fire at that time?** | Scheduler trace of the rule; `prompt_skipped`, `delivery_held`; the next due time |
| 6 | **Are the four loops running, keeping up and failing for anyone?** | `job.runs` by name and outcome, backlog and lag metrics, one error line per failed item |

Question 4 starts outside Anchor. Suzu (`internal/anchorclient/client.go:67`), Tesla Charger (`internal/anchorclient/client.go:104`) and SpotiNotifs (`internal/anchor/client.go:43`) already send `traceparent`, so their traces continue into `POST /v1/notifications`. They stop there: the delivery is another trace, joined only by `anchor.notification_id`.

## 2. Where this repo stands against the template

The last merge from the template was `3895cfd3`. Nine commits are missing: `git log 3895cfd3..112266e5`.

| Piece | Here | In the template |
|---|---|---|
| `telemetry.Setup`, OTLP export, JSON logs with service, env and trace id | Yes (`cmd/server/main.go:69`) | Same |
| Request spans, route metric, `traceparent` continued | Yes (`routes/routes.go:109-110`) | Also labels unmatched routes `unmatched` |
| Database spans | Yes, all named by the library, such as `sql.conn.exec` (`telemetry/db.go:45`) | `SELECT notifications`; a failed statement keeps its kind, not its text |
| `RunJob`, `Job.Idle()`, job metrics | **No** | Yes |
| Span budgets, `WithoutStatementSpans` | **No** | Yes |
| `ExternalHTTPTransport` | **No** | Yes; used for Google, GitHub and Resend |
| `HTTPTransport` | Old version (`telemetry/http.go:62`), no caller | Rewritten |
| `ErrorKind`, `SQLStateKind`, `logger/logtext` | **No** | Yes |
| User, session, API-key and request ids on the request span | **No** | `middleware/trace.go` |
| Written level rule; one failure, one line | **No** | `docs/features/logging.md` |
| Client-cancelled requests logged at info with status 499 | **No** (`api/middleware.go:28` is an error and a 500) | Yes |
| Traces and metrics flushed side by side at shutdown | **No**, one after the other | Yes |
| `cmd/dbcleanup` traced | **No**, never calls `Setup` | Yes, the working example of `RunJob` |

**What Anchor added:**

- `service/delivery_telemetry.go`: the `anchor.delivery` trace, the `pushover.send` span and three metrics.
- `middleware/span_path.go`: `HideSpanPath` for the receipt callback.
- `docs/operations.md`, "Logs, traces and metrics": replaces the deleted `docs/features/logging.md`.
- `internal/telemetry` and `internal/logger` themselves differ from the merge base only in two import paths. The merge there is clean.

### What the merge conflicts on

Simulated with `git merge-tree --write-tree HEAD 112266e5`. Nothing was committed. 25 files conflict: 12 in content, 13 because Anchor deleted the file. The template brings no migration and no change to `go.mod`.

| File | Resolution |
|---|---|
| `docs/architecture.md`, `docs/capabilities.md`, `docs/configuration.md`, `docs/features/logging.md`, `docs/features/security.md`, `docs/guides/deployment.md`, `docs/guides/updating.md` | Keep deleted. Copy the level rule, "Errors in lines", "Who made the request" and "Background jobs" into `docs/operations.md`, or those rules exist nowhere in this repo |
| `handler/billing.go`, `handler/newsletter.go`, `service/file.go`, `service/object_cleanup.go`, `service/payment/stripe.go`, `storage/s3.go` | Keep deleted |
| `cmd/dbcleanup/main.go` | Take the template's shape (`Setup`, `RunJob`, one line at the right level). Leave out storage, `ObjectCleanupService` and every `objects_*` field |
| `cmd/server/main.go` | Anchor's import paths, plus `logtext`. Use `slog.InfoContext` with `cfg.AppURL` |
| `config/config.go` | Keep Anchor's side: `envBool` has no use here |
| `handler/account.go` | Keep Anchor's file without the avatar code. In the second block delete Anchor's `api account delete failed` line and leave out the subscription errors. `logRefusal` and the two `map…Error` functions merge by themselves |
| `handler/auth.go`, `identity/email_change.go`, `identity/oauth.go`, `middleware/auth.go` | Imports only: Anchor's paths plus the new `logtext` and `telemetry` lines |
| `service/email/email.go` | Take the wrapped Resend client. Keep the three-argument `NewEmailService`; drop the newsletter audience and its error |
| `service/user.go` | Anchor's imports plus `logtext`. Leave out the object clean-up |
| `compose.yaml`, `compose.development.yaml` | Keep Anchor's side. The template's extra `default` network is not needed for this pass and would change the deployment |

**Files that merge without a conflict and still do not compile,** because they import `github.com/YashedP/go-boilerplate/...`: `api/middleware.go`, `api/middleware_test.go`, `middleware/trace.go`, `middleware/trace_test.go`, `oidcverify/verifier.go`, `logger/logtext/logtext_test.go`, `cmd/dbcleanup/main_test.go`, and in `telemetry/` the tests `bookkeeping_test.go`, `budget_test.go`, `db_test.go`, `errorkind_test.go`. Search the whole tree for the old path after the merge. A search of `cmd/dbcleanup/main_test.go` found no object-storage code in it.

Changes that arrive with the merge and are visible outside the logs: a request its client cancelled is recorded as 499, not 500; the receipt callback is not affected. Follow the merge procedure in `AGENTS.md`, "Spin-off Git workflow".

## 3. Every unit of work

One process, `anchor-api`, runs the API and the four loops. `Workers.Start` (`service/workers.go:80`) starts each loop in its own goroutine; each runs once at start and then on its ticker.

### Requests

All requests except `GET /health` get a server span named by route (`routes/routes.go:109-110`, `:173`). No request has a user id on its span or on its request line: `RequestLogging` runs outside the authentication middleware and holds the request from before it (`routes/routes.go:116-119`).

| Request | Missing on its span |
|---|---|
| `POST /v1/notifications` (`routes.go:85`) | **The most important one.** Has `anchor.notification_id` only on creation. Add it on a replay, plus `replay`, `origin`, the resulting state, urgency, and the problem code when refused |
| `POST /v1/automations/{id}/trigger`, `/complete-next` (`:75`, `:76`) | The same. `complete-next` never marks the notification id (`service/anchor.go:855`) |
| `POST /v1/notifications/{id}/acknowledge`, `complete`, `snooze`, `skip`, `cancel` (`:87-91`) | `anchor.notification_id`, action, resulting state |
| `GET` and `POST /v1/notification-responses/{public id}/...` (`:92-96`) | `anchor.notification_id`. The path holds the **public** id, so the owner's answer cannot be joined to the deliveries today |
| `POST /webhooks/pushover/receipts/{id}` (`:97`) | `anchor.delivery_id`. This request runs a **full reconciler pass for every owner** (`service/workers.go:1284`), so other people's work appears in its trace |
| `PATCH /v1/anchor-settings` (`:65`), `DELETE /v1/automations/{id}`, `/v1/reminders/{id}`, `/v1/account` | How many receipts, notifications and rules were changed. They call Pushover in a loop |
| `POST /v1/anchor-settings/pushover-test` (`:66`) | The provider span and the safe error code |
| Everything else, sign-in included | Nothing beyond what the template adds |

### Loops

| Loop | Every | One unit | Root span today | Idle when | The span should carry |
|---|---|---|---|---|---|
| Scheduler (`service/workers.go:112`) | 30 s | One due Automation (`:341`) or Reminder (`:158`) | **No** | `DueAutomations` and `DueReminders` both return nothing | rule id, kind, user id, due, lag, outcome (`created`, `suppressed`, `missed_late`, `occurrence_passed`, `conflict`, `held`), notification id, next due |
| Sweeper (`:382`) | 10 s | One notification (`:419`) | **No** | `SweepableNotifications` returns nothing | notification id, user id, state, outcome (`queued`, `deferred`, `missed`, `prompts_ended`, `step_expired`, `held`, `conflict`), delivery id, prompt number, urgency, replay kind |
| Dispatcher (`:677`) | 1 s, one delivery each | One claimed delivery | **Yes,** `anchor.delivery` (`:688`) | `ClaimDelivery` returns not found | Exists. Add: user id, **the reason for `not_sent`**, claim order, whether the lease was recovered, next attempt time, retry rule, seconds from the prompt being due |
| Receipt reconciler (`:1140`) | 30 s, and on every callback | One receipt that changed | **No** | No receipt was canceled, expired or changed. **Active receipts alone are not work:** each is polled every 30 s for up to 30 minutes | delivery id, notification id, user id, outcome (`acknowledged`, `expired`, `canceled`, `not_found`, `failed`), who started it |

Phases that exist in the code, and no others:

- **Dispatcher:** claim (`:679`), prepare (`:700`), `pushover.send` (`:814`), then store the result (`:850`, `:853`). Name `prepare` and `store result`; the claim is a few statements.
- **Scheduler, sweeper:** none are worth a name. One item is about ten statements.
- **Reconciler:** `cancel receipts` (`:1141-1164`), `expire receipts` (`:1166-1177`), `check active receipts` (`:1179-1264`).

**Proposed shape.** Two levels, both through `telemetry.RunJob`:

- The **tick** (`anchor.scheduler`, `anchor.sweeper`, `anchor.reconciler`) calls `Idle()` when its list was empty. It gives `job.runs`, which is the only proof that a quiet loop is alive, and an error trace when the list query fails.
- Each **item** is its own `RunJob` with its ids, so a search for one notification finds small traces and not a tick with 200 others. `RunJob` always starts a new root, so an item inside a tick or a callback does not join its parent; put the trace id of the callback's request on the item if that link is wanted.
- The **dispatcher** stays one trace per claimed delivery and keeps the name `anchor.delivery`, which `docs/operations.md` tells people to search for. Moving it to `RunJob` with `Idle()` brings the claim's statements into the trace and drops empty polls. `repository/anchor_delivery_telemetry_test.go` checks both properties today.

### Commands and helpers

| Unit | Trace | Note |
|---|---|---|
| `/app/dbcleanup` (`cmd/dbcleanup/main.go:36`) | **No;** arrives with the merge | Hourly by an outside scheduler. Never idle by the template's design. Through `docker exec` its lines do not reach Loki (`docs/operations.md`), so the trace will be the only record there |
| Migrations at start (`app/app.go:88`) | No, and none needed | |
| Rate-limiter clean-up (`ratelimit/memory.go:81`, `middleware/ratelimit.go:228`) | No, and none needed | Memory only |
| `cmd/accesstokenkey`, `cmd/consumeriface`, `cmd/openapicontract` | No, and none needed | Developer tools |

## 4. Every outside call

Anchor calls no service of the owner's. **No request that leaves Anchor may carry a trace header.**

| Client | Where | Talks to | Span today | Transport | May be recorded | Must not be recorded |
|---|---|---|---|---|---|---|
| Pushover send | `pushover/client.go:135`, from `service/workers.go:816` | Pushover | `pushover.send`, by hand | Keep the hand-made span | Operation, status, safe code, wait for a slot, Pushover's request id | Form body: application token, user key, title, message, **response link with its token**, callback link |
| Pushover send, connection test | `service/pushover_connection.go:36` | Pushover | **None** | Same helper | As above | As above |
| Receipt check | `pushover/client.go:162-163`, from `service/workers.go:1193` | Pushover | **None** | Hand-made `pushover.receipt` | Operation, status, acknowledged, expired | **The application token is in the query string; the receipt id is in the path** |
| Receipt cancel | `pushover/client.go:187`, from `service/workers.go:1153`, `:1311`, `service/anchor.go:397`, `:735`, `:770`, `service/reminder.go:499` | Pushover | **None** | Hand-made `pushover.cancel` | Operation, status, confirmed or not | Receipt id in the path, token in the body |
| Google code exchange | `handler/auth.go:609` | Google | **None** | `ExternalHTTPTransport`, by the merge | Host, path, status | Code, verifier, client secret (body) |
| Google signing keys | `oidcverify/verifier.go:81` | Google | **None** | Same, by the merge | Host, path, status | ID token |
| GitHub exchange, `/user`, `/user/emails` | `handler/auth.go:609`, `:868`, `:903` | GitHub | **None** | Same, by the merge | Host, path, status | Bearer token, addresses in the answer |
| Resend | `service/email/email.go:23` | Resend | **None** | Same, by the merge | Host, path, status | API key, recipient, subject, code |
| Sentry, when `SENTRY_DSN` is set | `logger/logger.go:50` | Sentry | None | Leave | - | Every ERROR line goes there with its fields, so an ERROR line must not hold an address |

**Do not put `ExternalHTTPTransport` on the Pushover client.** It records the path, and two of the three calls have the receipt id there. The comment at `service/delivery_telemetry.go:195` already says so. Make the span in one place, around `Client.do` (`pushover/client.go:217`) with a fixed operation name, and all nine call sites are covered. The body, URL and error text stay out: `:227` already drops the network error, whose text would hold the token. Record `telemetry.ErrorKind(err)` there instead; today a timeout, a DNS failure and a refused connection cannot be told apart.

## 5. Every wait, retry and backoff

| Where | What decides the length | What to record |
|---|---|---|
| `pushover/client.go:218-223` | Two calls at once for the whole process. The dispatcher, the reconciler, callbacks and requests share the two slots. The caller waits inside `Send`, so the wait is counted as Pushover's time in `anchor.delivery.send.duration` | Wait span `wait for pushover slot` over about 50 ms, reason `provider_slot`; time the call after it |
| `pushover/client.go:98` | 15 s timeout | `error.type=timeout` |
| `service/workers.go:82` | One delivery a second, one at a time. A burst of 60 takes a minute, and a slow Pushover call holds up all the rest | `anchor.delivery.queued_seconds` exists, counted from creation. For a retry add the time since `next_attempt_at` |
| `service/workers.go:998-1040` | 5 s, 30 s, 2 min, 5 min, 15 min, 30 min, 1 h with up to 10% added; or Pushover's Retry-After; or hourly for a used-up quota | `retry_rule` (`backoff`, `retry_after`, `quota`), the delay, `clipped_by` |
| `service/workers.go:982` | Cut to the end of the recovery window | See section 13, item 5 |
| `service/workers.go:772`, `:784`, `:960` | One minute, without end, while the connection is unhealthy or credentials are missing | `delivery_held` with a reason, limited in time |
| `service/workers.go:716` | 30 s lease | `lease_recovered` on the span |
| `service/workers.go:488`, `:594` | Quiet hours or delivery window | `prompt_deferred`, until when |
| `service/workers.go:508-511`, `:893-900` | Repeat interval; 30 minutes for an Emergency | `next_prompt_at` on the line that says queued or accepted |
| `service/workers.go:1228`, `service/anchor.go:1285` | Completion grace | `prompt_deferred`, `completion_grace` |
| `service/workers.go:1145-1164`, `:1184-1264` | Up to 200 Pushover calls, one after another | Count and total time on the tick |
| `service/reminder.go:406`, `:597`, and the same loop from `:642` | Optimistic retries, no pause | Nothing unless the last try fails |
| `identity/refresh.go:45` | Refresh classified again, no pause | Nothing |
| `handler/auth.go:561`, `:606`, `oidcverify/verifier.go:91` | 10 s, 10 s and 5 s limits | The client span |
| `handler/auth.go:1602-1624` | Minimum answer time on a password reset, 1 s plus up to 0.25 s | **Nothing.** It is a security measure. The request metric already includes it |
| `db/db.go:51` | Pool of 25; SQLite waits up to 5 s when busy (`:25`) | Pool metrics exist |

A notification that waits in the database for its next prompt or attempt is not a wait inside work: it needs a log field, not a span.

## 6. Decision points

A decision point is a branch that is not an error and changes what is sent, when, or what the caller is told. Left out: validation of a form field, choices already in the notification's own policy (escalation by prompt number, `service/workers.go:463`), and the template's sign-in code, whose lines are adequate.

There are **63** points, and a fixed list of twelve kinds.

| Kind | Meaning | Points |
|---|---|---|
| `notification_suppressed` | Created, or turned, Suppressed because of the global pause: nothing will be sent. | 3 |
| `notification_missed` | Marked Missed. Reason: deadline, late_past_grace, no_allowed_time, superseded_by_next_run. | 5 |
| `prompt_deferred` | A prompt moved to a later time. Reason: quiet_hours, delivery_window, completion_grace, timezone_changed. | 4 |
| `prompt_skipped` | A prompt, step or whole occurrence passed without a send. | 7 |
| `delivery_held` | Something is due but is not sent, and stays waiting: no integration, unhealthy connection, unreadable credentials, an earlier delivery still open. | 7 |
| `gave_up` | Anchor stopped for good: prompts used up, recovery window over, content refused, schedule ended, canceled. | 7 |
| `request_repeated` | The same send will be made again (Suzu's name). | 2 |
| `answer_reclassified` | Pushover's answer was read as something other than its status says (Suzu's name). | 7 |
| `followup_skipped` | A follow-up at Pushover, a receipt check or cancel, was put off or dropped (Suzu's name). | 6 |
| `fallback_used` | The normal order or batch was not enough and the other one was used (Suzu's name). | 2 |
| `duplicate_ignored` | A repeat or a lost race: nothing new was done. | 6 |
| `request_refused` | A caller was refused: which rule, not only which status. | 7 |
| | | **63** |

Reasons are fixed phrases in the code; values go in fields. The dispatcher, scheduler and sweeper each handle one item per trace, so one decision line per item is normal and a cap of 10 is ample. The template has no decision helper. Suzu's `main`, as last fetched here, does not have `internal/decision` yet; it belongs to Suzu's Deploy B. Take it from wherever it lands rather than writing a second one.

#### Scheduler

| # | Where | Condition | Kind | What a reader needs | Recorded today |
|---|---|---|---|---|---|
| 1 | `repository/anchor.go:547`, `repository/reminder.go:693` | A due Automation or Reminder whose owner has no Pushover integration is left out by the SQL itself | `delivery_held` | Which rules are waiting, since when. Nothing shows it today: no line, no row | No |
| 2 | `service/workers.go:129-133`, `:146-150` | The integration disappeared between the query and the work | `delivery_held` | Rule and user id | WARN line |
| 3 | `service/workers.go:143` | Another write claimed the Reminder first | `duplicate_ignored` | Reminder id, revision | No |
| 4 | `service/workers.go:342` | An Automation with no title or message returns nil and stays due for ever | `prompt_skipped` | Automation id. It holds one of the 100 places in every tick | No |
| 5 | `service/workers.go:190-193` | A birthday was picked up after its cutoff: the whole occurrence is passed over and only the next due time moves | `prompt_skipped` | Reminder id, due, cutoff, next due | No, and no database row |
| 6 | `service/workers.go:200-203` | An expiration was picked up after its cutoff: same, and nothing is scheduled again | `prompt_skipped` | As above | No, and no database row |
| 7 | `service/workers.go:217`, `:260`, `:299` | A Reminder's notification is created Suppressed because of the global pause | `notification_suppressed` | Notification id, pause end | State only; no event of its own |
| 8 | `service/workers.go:362-367` | The notification was created and at once marked Missed: later than the catch-up grace | `notification_missed` | How late, the grace. Looks exactly like a deadline miss in the database | No |
| 9 | `service/workers.go:374-379` | The schedule has no next run, so the Automation will not fire again | `gave_up` | Automation id, last due | No |

#### Sweeper

| # | Where | Condition | Kind | What a reader needs | Recorded today |
|---|---|---|---|---|---|
| 10 | `repository/anchor.go:879-890` | A notification with a queued, claimed or unexpired accepted delivery is not swept, so its next prompt waits | `delivery_held` | Which delivery is holding it back | No |
| 11 | `service/workers.go:389-400` | The batch was full, so the oldest are processed too | `fallback_used` | Both counts: work is backing up | No |
| 12 | `service/workers.go:421` | A calendar notification changed meanwhile | `duplicate_ignored` | Notification id | No |
| 13 | `service/workers.go:428-437` | The deadline passed | `notification_missed` | Deadline, prompts sent | Event `missed`, without a reason |
| 14 | `service/workers.go:441-459` | All prompts are used up; automatic reminders end, the notification stays Active | `gave_up` | Prompt count | INFO line and event |
| 15 | `service/workers.go:449`, `:539` | Another write won the race | `duplicate_ignored` | Notification id, which write | No |
| 16 | `service/workers.go:480-487` | No allowed time is left before the deadline | `notification_missed` | Window, quiet hours, deadline | Event `missed`, without a reason |
| 17 | `service/workers.go:488-492` | Quiet hours or the delivery window put the prompt off | `prompt_deferred` | Until when, and which of the two. **The most likely answer to "why was it late"** | No. `next_prompt_at` is overwritten |
| 18 | `service/workers.go:497-504` | No integration at queueing time | `delivery_held` | Notification id | WARN line, every 10 s |
| 19 | `service/workers.go:557-563` | Calendar cutoff passed: every remaining step expires | `prompt_skipped` | Steps expired | `schedule_state` only |
| 20 | `service/workers.go:588-592` | No allowed time for this step before the cutoff | `prompt_skipped` | Step, urgency | `schedule_state` only |
| 21 | `service/workers.go:594-596` | Calendar step put off by quiet hours | `prompt_deferred` | Until when | No |
| 22 | `service/workers.go:603-606` | Later steps already due are folded into this prompt | `prompt_skipped` | Steps superseded | `schedule_state` only |

#### Dispatcher

| # | Where | Condition | Kind | What a reader needs | Recorded today |
|---|---|---|---|---|---|
| 23 | `repository/anchor_delivery.go:504-507` | A lease ran out and the delivery is taken again. The earlier send may have reached the phone | `request_repeated` | Notification id is missing; say a duplicate is possible | INFO line |
| 24 | `service/workers.go:680` | The claim was lost to another worker | `duplicate_ignored` | None needed beyond a count | No |
| 25 | `service/workers.go:713` | After ten urgent claims in a row the oldest is taken | `fallback_used` | Which order was used | No |
| 26 | `service/workers.go:744-747` | The notification had already ended, so its delivery is canceled unsent | `prompt_skipped` | State it was in | `not_sent` on the span, no reason |
| 27 | `service/workers.go:754-761` | Deadline passed while the delivery waited in the queue | `notification_missed` | How long it was queued | `not_sent`, no reason |
| 28 | `service/workers.go:763`, `:1042-1071` | The 24-hour recovery window is used up | `gave_up` | Attempts, last error code | WARN line |
| 29 | `service/workers.go:771-773` | The connection is marked unhealthy: the delivery goes back for one minute, again and again | `delivery_held` | User id, since when. **The likely answer to "never delivered" after a bad key** | `not_sent`, no reason, no line |
| 30 | `service/workers.go:775-785` | No credentials, **or credentials that could not be read or decrypted** | `delivery_held` | Which of the two. The second is a broken app and is swallowed | WARN line for the first; nothing for the second |
| 31 | `service/workers.go:944-964` | Pushover refused the credentials: connection marked unhealthy, every delivery of this owner stops | `delivery_held` | User id is missing | WARN line |
| 32 | `service/workers.go:965-977` | Pushover refused the content, or left out the receipt five times | `gave_up` | Attempt, code | WARN line |
| 33 | `service/workers.go:980-991` | Another attempt is scheduled; the delay is the larger of the backoff and what Pushover asked | `request_repeated` | Delay, and which rule set it: backoff, retry_after, quota, clipped by deadline | INFO line, without the rule |
| 34 | `service/workers.go:1109-1118` | An Emergency Inform notification is Sent while Pushover goes on repeating it | `followup_skipped` | Delivery id | INFO line |

#### Reconciler, callback and receipt cancellation

| # | Where | Condition | Kind | What a reader needs | Recorded today |
|---|---|---|---|---|---|
| 35 | `service/workers.go:1150`, `:1189` | The owner's credentials cannot be loaded: the receipt is passed over, every 30 s | `followup_skipped` | Delivery id, missing or unreadable | No |
| 36 | `service/workers.go:1154`, `:1195` | Pushover gave a temporary failure; tried again next tick | `followup_skipped` | Count per tick | No |
| 37 | `service/workers.go:1171-1177` | A receipt is closed by the local clock without asking Pushover | `followup_skipped` | An acknowledgment in the last 30 s is lost here | INFO line, same words as `:1249` |
| 38 | `service/workers.go:1198-1205` | 404 from Pushover is read as "expired" | `answer_reclassified` | Delivery id | WARN line |
| 39 | `service/workers.go:1227-1243` | Acknowledged but completion is required: it will prompt again after the grace | `prompt_deferred` | Next prompt time. Explains "I acknowledged it and it came back" | Event, without the next time |
| 40 | `service/workers.go:1252-1263` | The receipt expired and no prompts are left | `gave_up` | Prompt count | Event |
| 41 | `service/workers.go:1272-1280` | A callback is refused | `request_refused` | Unknown id, hash mismatch, or database error: all become 404 | Only the mismatch |
| 42 | `service/workers.go:1306` | No credentials to cancel at Pushover: the phone may go on ringing | `followup_skipped` | Notification id, receipts left | No |
| 43 | `service/workers.go:1311-1314` | Cancelling at Pushover failed | `followup_skipped` | The reason and the delivery id; a temporary failure is not logged at all | WARN line for some |

#### Reading Pushover's answers

| # | Where | Condition | Kind | What a reader needs | Recorded today |
|---|---|---|---|---|---|
| 44 | `pushover/client.go:252-263` | A 429 is a used-up quota or a short limit, by one header | `answer_reclassified` | Reset time or Retry-After | Code in the attempt row |
| 45 | `pushover/client.go:239` | An answer that is not JSON; `{W}:1136` then calls it `provider_temporary` | `answer_reclassified` | HTTP status and that it could not be read | Looks like an outage |
| 46 | `pushover/client.go:148` | Accepted without a receipt is treated as a failure and sent again: a duplicate on the phone | `answer_reclassified` | Attempt | Code in the attempt row |
| 47 | `pushover/client.go:268-274` | Any error text containing "user" or "token" means bad credentials and stops the owner's deliveries; anything else means bad content and fails for good | `answer_reclassified` | HTTP status and the rule that matched. Never Pushover's text | No |
| 48 | `pushover/client.go:191` | 404 on a cancel counts as canceled | `answer_reclassified` | Delivery id | No |

#### Requests

| # | Where | Condition | Kind | What a reader needs | Recorded today |
|---|---|---|---|---|---|
| 49 | `service/anchor.go:181-190` | Turning on the global pause suppresses every open non-Emergency notification | `notification_suppressed` | Count and pause end | Event per notification |
| 50 | `service/anchor.go:959`, `:1098` | An Automation run or API notification is created Suppressed. The caller still gets 201 | `notification_suppressed` | Notification id, origin, pause end. **The likely answer for another service's lost notification** | State only |
| 51 | `service/anchor.go:937-952` | A new scheduled run marks the previous open notification Missed | `notification_missed` | Both ids | Event `missed`, without a reason |
| 52 | `service/anchor.go:272-283` | Changed or cleared credentials cancel receipts; clearing also cancels every open notification | `gave_up` | Count, changed or cleared | Event `canceled`, without a reason |
| 53 | `repository/reminder.go:511-542`, `:544` | Editing or deleting a Reminder cancels its open notifications | `gave_up` | Reminder id, count | Event `canceled`, without a reason |
| 54 | `service/anchor.go:416-428`, `service/reminder.go:595-638`, `:642-691` | A new home timezone moves every next due time | `prompt_deferred` | Count moved, old and new zone | No |
| 55 | `service/anchor.go:802`, `:868-874`, `:922`, `:975`, `:1079`, `:1138` | The idempotency key was seen before: the old notification is returned and nothing is sent | `duplicate_ignored` | Notification id. The replay's span does not carry it (`:981`, `:1143` run only on creation) | HTTP 200 instead of 201 |
| 56 | `service/anchor.go:918`, `:1075` | Same key, other content | `request_refused` | Problem code | HTTP 409 only |
| 57 | `handler/anchor.go:1261-1322` | A request is refused for a business reason, such as `delivery_integration_required` | `request_refused` | The problem code. The request line has only the status | HTTP status only |
| 58 | `middleware/api_key_auth.go:200-213` | An API key is refused: revoked, expired, suspended, not yet valid, wrong address. All answer `invalid_token` | `request_refused` | The reason and the key id. **Another service's notifications stop here** | HTTP 401 only |
| 59 | `middleware/api_key_auth.go:265-287`, `middleware/anchor_rate_limit.go:38`, `:54`, `:68`, `:82` | A rate limit refused the request | `request_refused` | Which limiter | HTTP 429 only; the sign-in limiter does log (`ratelimit.go:1042`) |
| 60 | `service/response_token.go:115-131` | A response link is refused | `request_refused` | Expired, revoked, notification ended, or unknown | HTTP 410 or 404 |
| 61 | `service/automation_list.go:273-280` | One item of a bulk action failed | `request_refused` | Automation id and the error. The real error is thrown away | Count only |
| 62 | `service/pushover_connection.go:50-51` | Rate limit and used-up quota are shown to the owner as "unavailable" | `answer_reclassified` | The real code | No |
| 63 | `repository/anchor.go:787`, `:942` | The notification had already ended; the call succeeds without changing it | `duplicate_ignored` | State found | No |

**Refusals, races and queries.** `duplicate_ignored` and `fallback_used` need a span attribute, not a line. For the SQL filters (points 1 and 10) nothing in Go knows what was left out; a gauge of overdue rules by reason answers it without a line per tick.

## 7. Logging problems

### Failures that are swallowed, or do not say whose they are

| Where | Problem |
|---|---|
| `service/workers.go:100` | The one line for every unexpected failure in four loops. No user, rule, notification or delivery id, no trace id |
| `service/workers.go:134`, `:151` | The Automation or Reminder id is known and not added to the error |
| `service/workers.go:410-416` | Up to 200 failures joined into one line. The ids are only inside the text, so a search on `notification_id` finds nothing |
| `service/workers.go:784` | Credentials that cannot be loaded or decrypted are treated like missing ones, with no line at all. With a wrong encryption key every delivery waits for ever in silence |
| `service/workers.go:1150`, `:1189`, `:1306` | The same, for receipts |
| `service/workers.go:1157`, `:1207` | A refused receipt ends the tick with no id. Both 429 and a refused token end it |
| `service/workers.go:882`, `:901-913` | Pushover took the message but saving that failed. The delivery will be sent again, or, if the owner answered meanwhile, the receipt is lost and the phone goes on ringing. The line says only `notification conflict` |
| `service/workers.go:918`, `:945` | Failure to mark the connection healthy or unhealthy is ignored |
| `service/workers.go:1291` | Failure to revoke response links is ignored |
| `service/workers.go:1311-1314` | A failed cancel names no delivery and no cause; a temporary one is not logged |
| `pushover/client.go:227` | The network cause is dropped |
| `service/automation_list.go:273-280`, `:339` | A bulk item that failed for an unexpected reason: the error is logged nowhere, and the summary line is INFO |
| `service/response_token.go:102-104` | A database failure is answered as "link invalid" |
| `service/workers.go:1272-1274` | A database failure is answered as "callback invalid" |
| `identity/refresh.go:111` | A session ended, without the session or user id |
| `service/workers.go:953`, `:973`, `:985`, `:1063`; `repository/anchor_delivery.go:505` | No user id. The lease line also lacks the notification id, which is at hand |

Many delivery lines carry `automation_id`, which is empty for Reminders and API notifications. Add `origin` and the rule id.

### One failure, several lines

| Failure | Lines | Fixed by the merge |
|---|---|---|
| Sign-in code not sent | `identity/email_sign_in.go:70`, `handler/auth.go:1247`, `api/middleware.go:28` | Yes |
| Password-reset code not sent | `identity/password_reset.go:54`, `handler/auth.go:1532` | Yes |
| Session not created | `handler/auth.go:1356`, `api/middleware.go:28` | Yes |
| Account changes and deletion | `handler/account.go:175`, `:302`, `:420`, `:470`, `:502`, `:546`, each with `api/middleware.go:28` | Yes; `handler/account.go:546` by the conflict resolution in section 2 |
| Receipt canceled | `service/workers.go:1320`, then `:1162` for the same receipt up to 30 s later, because the first leaves the receipt in the row | No |

### Levels

| Where | Now | Should be |
|---|---|---|
| `service/workers.go:100` for a Pushover 429 or refused token in the reconciler | ERROR | WARN, with ids |
| `service/workers.go:973`, `:1063`: a notification is lost for good | WARN | ERROR |
| `service/workers.go:985`: Pushover failed, retry scheduled | INFO | WARN |
| `service/workers.go:784`: credentials unreadable | Nothing | ERROR |
| `handler/auth.go:555`, `:880`, `:916` | ERROR | WARN, by the merge |
| `service/notification_list.go:177`: one line per list request, beside the request line | INFO | DEBUG, with the count on the span |
| `api/middleware.go:28` when the client went away | ERROR | INFO, by the merge |

Does an alert depend on these? The one app alert counts 5xx answers (`home_infra/docker-host/prometheus/rules/apps.yml`), not log lines. The dashboards count warnings and errors, so their numbers will move.

### Lines that repeat

| Where | How often |
|---|---|
| `service/workers.go:778` | Each minute per queued delivery with no integration |
| `service/workers.go:499` | Every 10 s per notification. Creation requires an integration and clearing cancels open notifications, so it needs a race today |
| `service/workers.go:608-611` | A calendar notification with no integration returns an error instead of the warning at `:499`: an ERROR line every 10 s. Same race |
| `service/workers.go:100` | Every tick while a bad row stays: 2,880 a day for the scheduler or reconciler, 8,640 for the sweeper |
| `service/workers.go:1175`, `:1162` | Per receipt in a loop. Fine once each is its own trace; at most 100 a tick |

### Every log call without `ctx`

17 calls.

| Where | Matters? |
|---|---|
| `service/workers.go:100` | **Yes** |
| `cmd/dbcleanup/main.go:68` | Yes, by the merge |
| `cmd/server/main.go:47`, `:64`, `:88`; `cmd/dbcleanup/main.go:31`, `:55` | No: process start and end |
| `config/config.go:343`, `:452` | No trace. They run before `logger.Init`, so they print plain text |
| `db/db.go:55`, `db/migrate.go:83`, `:103` | No: start-up |
| `telemetry/db.go:60`, `errors.go:64`, `internallog.go:89`, `metrics.go:33`, `:48` | No: the telemetry's own |

### Messages and private values

- Every message in Anchor's own code is a fixed phrase. Goose's migration lines hold a file name and a duration; they print at start only.
- `config/config.go:452` prints the bad value of a duration setting. Harmless in practice; the integer version (`:343`) does not.
- The callback id in the request line and in the sign-in limiter's path is covered in section 8.

### Fine as it is

`delivery_telemetry.go` and its fixed labels, the delivery lines' phrases, the scheduler's summary (only when something is due), all of `clientip`, the refresh-token lines except `:111`, the rate-limit and CSRF lines, development e-mail that prints codes (chosen only outside production, `app/app.go:105`), and `context.WithoutCancel` at shutdown.

## 8. Secrets and personal data

| Value | Must never reach | Where it could leak today |
|---|---|---|
| Pushover application token and user key | Anything | Not logged. Risk: the token is in the receipt URL (`pushover/client.go:162`), so any wrapper or raw network error on that client leaks it |
| **Delivery public id,** the callback credential | Log, span, label | **Leaks: `middleware/logging.go:71`.** The rule there only knows `{token}`, and it cannot work for any route: the middlewares below copy the request, so `r.Pattern` is empty at that point (`telemetry/http.go:30-33` explains why). Knowing the id only lets a caller start a reconcile pass, but it is treated as a credential everywhere else |
| Response token | Anything | Not logged: it travels in a URL fragment and a header (`service/workers.go:804`, `handler/notification_response.go:14`). It is in the Pushover form body |
| Pushover receipt id | Span, log, label | Not logged. It is in two URL paths |
| Notification title, message, notes, snooze notes, source URL, external reference | Span, log | Not logged. A Reminder's name is often a person's name and is part of the title (`service/workers.go:263`) |
| Raw API keys and their hashes | Anything | Not logged. The key's **id** may be recorded |
| Session and refresh tokens, OAuth codes and state, sign-in codes, CSRF token | Anything | Not logged in production. Query strings are redacted on spans (`telemetry/redact.go`) |
| Encryption key, pepper, signing keys, client secrets, database address | Anything | Not logged |
| Error text of a failed statement | Span | **Today otelsql puts it on the span,** and PostgreSQL can quote a stored value. Fixed by the merge |
| E-mail addresses | Span, label; log only where allowed | On 18 production lines: `handler/auth.go:1247`, `:1349`; `identity/email_sign_in.go:70`, `:75`, `:138`; `identity/password_reset.go:59`; `identity/oauth.go:89`; `service/user.go:84`, `:109`; nine in `service/email/email.go` (`:44` to `:222`). `AGENTS.md` allows this on purpose. `email_sign_in.go:70` is an ERROR line, so it also goes to Sentry; the merge removes it |
| Client IP address and browser name | Label | On the request line as `remote_addr` (`logging.go:74`) and on the request span, where otelhttp adds client address and user agent by itself. Stored per API key as well (`service/api_key.go:237`) |
| Home timezone, quiet hours | Label | Not logged. A coarse location; `timezone_changed` needs only a count |

User, notification, delivery, rule, session and API-key **ids** may be on spans and lines, never on metrics.

## 9. What the database already records

Read this first and do not repeat it in logs. Notification history is not deleted by the clean-up (`docs/operations.md`, "Scheduled authentication cleanup").

| Question | Table | Columns |
|---|---|---|
| 1, 2, 3 | `notifications` | `state`, `state_changed_at`, `next_prompt_at`, `snoozed_until`, `deadline_at`, `prompt_count`, `current_urgency`, `schedule_state` (each calendar step and its disposition) |
| 1, 2, 3 | `notification_events` | `created`, `prompted` (cycle, position, urgency, replay), every state change with its actor, `provider_acknowledged`, `automatic_reminders_ended` |
| 1, 3 | `notification_deliveries` | `state`, `created_at`, `next_attempt_at`, `lease_expires_at`, `accepted_at`, `expires_at`, `acknowledged_at`, `canceled_at`, `provider_state` (last error code, recovery window) |
| 1, 2 | `notification_delivery_attempts` | One row per send: start, end, outcome, HTTP status, safe code, Pushover's request id |
| 2 | `delivery_integrations` | `connection_health`, `connection_last_tested_at` |
| 5 | `notification_rules` | `state`, `next_due_at`, `revision` |
| 4 | `api_keys` | `last_used_at` (updated at most hourly by default), status, limits |

What it does **not** answer:

- **Why** a notification was missed or canceled. Four different rules write `missed` with no reason.
- That a prompt was put off: `next_prompt_at` is overwritten and no event is written.
- That a birthday or expiration occurrence was passed over.
- That a delivery waited because the connection was unhealthy. No attempt row is written, and `connection_last_tested_at` says when it was last marked, not since when.
- A recovered lease, a lost race, a replayed or refused request.
- Whether Pushover confirmed a cancel: the receipt is only blanked.
- How late the scheduler was. It can be worked out from `due_at` and `created_at`.

## 10. Metrics

| Metric | Labels | State |
|---|---|---|
| `http.server.request.duration` | method, status, route | Good. The merge adds `unmatched` |
| `anchor.delivery.results` | `outcome`, `urgency`, `error.type` | Good. `not_sent` is left out on purpose (`service/delivery_telemetry.go:62`), so **suspended deliveries are invisible after the first refusal** |
| `anchor.delivery.send.duration` | `outcome` | Includes the wait for one of the two slots |
| `anchor.delivery.time_to_accept` | `urgency` | Counts from the delivery's creation, so it leaves out scheduler lag, quiet hours and sweeper delay. Not an answer to "late" by itself |
| Database pool | library's own | Good |

**Reserved names:** none of Anchor's metrics uses `job`, `instance`, `le` or `quantile`. The template's `job.name` arrives with the merge.

Missing, all with fixed labels:

| Metric | Labels | Question |
|---|---|---|
| `job.runs`, `job.duration` | `job.name`, `outcome` | 6. By the merge and slice 3 |
| `anchor.notifications.created` | `origin`, `state` (queued, suppressed) | 2, 4 |
| `anchor.notifications.ended` | `state`, `reason` | 2 |
| `anchor.decisions` | `kind` | 2, 5 |
| `anchor.scheduler.lag`, seconds from due to created | `rule_kind` | 1 |
| Gauges: due rules, deliveries waiting, oldest wait | `reason` or `urgency` | 1, 6. One query a minute under `WithoutStatementSpans` |
| `anchor.provider.duration` | `operation` (`send`, `receipt`, `cancel`), `outcome` | 1, 3. Keep the existing send metric too, or the dashboards break |

## 11. Volume

No production numbers were taken. Statement counts are from reading the code, plus or minus a few.

| Unit | Spans today | After |
|---|---|---|
| `POST /v1/notifications` | about 12 | about 12 |
| Scheduler, one rule | 0 | 10 to 20 |
| Sweeper, one prompt | 0 | 10 to 12 |
| `anchor.delivery`, accepted | 17 to 28 | 20 to 32 |
| `anchor.delivery`, held | about 8 | about 8, limited |
| Receipt that changed | 0 | 10 to 20 |
| Empty tick | 0 | 0 |

The loops tick about 100,800 times a day: 86,400 dispatcher, 8,640 sweeper, 2,880 scheduler, 2,880 reconciler. All of them must stay silent.

**An example, not a measurement:** 100 notifications a day with one prompt each make about 3,000 to 4,000 spans today and 5,000 to 7,000 after, and about 300 lines today and 400 after. That is under 0.1 span a second, against about 60 for Suzu. Ordinary use needs no sampling and no budget.

**What is unbounded and needs a limit:**

| Case | Rate | Proposal |
|---|---|---|
| Delivery held on an unhealthy connection | 1,440 traces a day **per delivery,** about 11,500 spans | Mark a run that only put the delivery back as idle, except the first one and one an hour. One line when the connection turns unhealthy and one when it recovers |
| Active receipts | 60 polls per Emergency cycle | Idle unless something changed |
| Reconciler with a full batch | 200 receipts a tick, 3 or more statements each | One trace per changed receipt; the tick gets `WithJobSpanBudget(40)` |
| Sweeper backlog | 200 items a tick | One trace per item; no line for the tick beyond counts |
| Timezone change, credential change, bulk action, account deletion | One request, a few statements per rule | `WithSpanBudget` of about 200 on these requests |
| A row that always fails | One error line a tick | One line per item, then at most one an hour with a count |

## 12. Proposed slices

One at a time, in this order. All of them build on slice 1.

| # | Slice | Deploy |
|---|---|---|
| 1 | **Merge boilerplate main.** Resolve as in section 2, fix the import paths, move the logging rules into `docs/operations.md`. No product change | With 2 to 5 |
| 2 | **Close the leak and name the caller.** Hide the callback path in the request line by route, not by `r.Pattern`; test it. Put `anchor.notification_id` on replays, responses, actions and early completion, and the problem code on refused requests. Say why an API key was refused | With 1. The leak fix may go out alone, sooner |
| 3 | **Trace the loops.** Tick and item jobs for scheduler, sweeper and reconciler; dispatcher onto `RunJob`; silent idle and held runs; budgets | Deploy A |
| 4 | **Pushover calls.** One span helper for send, receipt and cancel; the wait for a slot measured apart; the network cause as a kind; `ErrorKind` never the text | Deploy A |
| 5 | **Logging review.** Section 7: ids on every failure, one line per failure, levels, `ctx`, created and answered lines | Deploy A |
| 6 | **Decisions.** The helper, twelve kinds, 63 points | Deploy B |
| 7 | **Metrics and dashboard.** Section 10, then a `home_infra` change, which deploys separately | Deploy B |
| 8 | **Guide for agents.** `docs/guides/investigating.md` with the six questions, linked from `AGENTS.md`. Then the blind test | None |

Slices 2, 3 and 6 all edit `service/workers.go`, so they cannot run side by side.

**What constrains a deploy**

- **Stopping the process cancels the workers' context at once** (`cmd/server/main.go:53`, `:86`). A send in flight is cut off. If Pushover already had it, nothing records that, and the delivery is **sent again** when its 30-second lease runs out. Deploy when no delivery is being sent and none is due in the next few minutes. Emergencies matter most.
- While Anchor is down nothing fires, and calls from Suzu, Tesla Charger and SpotiNotifs fail. Due work is picked up at start; Automations later than their catch-up grace are created and marked Missed (`service/workers.go:362`).
- Avoid two instances side by side. Deliveries and Reminders are claimed, but scheduled Automations are protected only by the idempotency key, and the compose file keeps SQLite on a volume.
- `compose.yaml` sets no `stop_grace_period`. Docker's default is 10 seconds, the server alone may take 10 (`cmd/server/main.go:27`) and the telemetry flush 5 more, so the last spans can be lost. Jobs are exported when they end, so this matters more after slice 3. A longer grace period is a deployment change for the owner to accept.
- No slice needs a migration.

## 13. Risks and open questions

### What would change behaviour if done carelessly

1. **A trace header or a wrapper on the Pushover client.** Requests must stay byte for byte the same, and the path and query must not be recorded.
2. **A database write per decision.** An event row for each deferral would be a schema and API change: events feed the state shown to owners (`repository/anchor.go:1394`). Use logs and spans.
3. **Returning early or continuing after an error** while adding ids. Wrapping with `%w` is safe: callers use `errors.Is`. Changing `return err` to `continue` is a behaviour change.
4. **Order in the dispatcher.** `recordOutcome` runs before the row is stored on purpose (`service/workers.go:874`). Do not add a statement or a slow call between the send and `AcceptDelivery`; it widens the window for a duplicate.
5. **`RunJob` and outcome words.** A delivery that failed for good returns no error, so `job.outcome` will say `ok` beside `outcome=failed`. Keep `outcome` as the word people search. `recordOutcome` also sets a status description (`delivery_telemetry.go:180`), which the template's rule forbids; the text is a fixed code, so it is untidy, not unsafe.
6. **Span and metric names.** `anchor.delivery`, `pushover.send` and the three metrics are named in `docs/operations.md`. Add, do not rename.
7. **Refusal reasons.** Say why a key or a response link was refused in the log and on the span only. The answer to the caller must stay the same for every reason.
8. **Tests.** `AGENTS.md` forbids a live Pushover in tests. Every new test uses the local fakes.

### Faults found on the way

None is part of this pass. Each deserves its own issue. All are from reading the code; none was reproduced.

1. **One bad rule stops the scheduler.** An Automation that always fails, for example on a schedule that cannot be computed, ends every tick at `service/workers.go:134`. Rules due after it, and all Reminders, wait.
2. **One bad receipt stops the reconciler.** An owner's refused token makes `Cancel` or `Receipt` return a non-temporary error (`pushover/client.go:172`, `:192`), which ends the tick at `service/workers.go:1157` or `:1207`. Acknowledgments of every other owner are then not seen, and their Emergencies prompt again.
3. **An owner who answers while the send is in flight can lose the receipt.** The answer cancels the claimed delivery (`repository/anchor_delivery.go:605`), so `AcceptDelivery` conflicts and the receipt is never stored. Pushover repeats an Emergency until it expires, and Anchor cannot cancel it.
4. **Held deliveries take the dispatcher's turns.** One claim a second is all there is, so about 60 held deliveries, each back after a minute, use all of it and slow down other owners.
5. **A possible resend loop.** An answer that cannot be decoded does not set `RecoveryActive` (`service/workers.go:939`). After 24 hours of such answers the next attempt is cut to a time already past (`:982`), the check at `:763` does not apply, and the delivery is sent again every second.
6. **Text matching decides who is suspended** (`pushover/client.go:270`): any Pushover error with the word "user" or "token" marks the connection unhealthy.

### Questions for the owner

1. Should the callback-path leak be fixed and deployed at once, before the rest? Recommended. Lines already in Loki age out with its retention.
2. Which of the six faults above should be fixed, and before or after this pass? Items 1 to 3 change whether notifications arrive.
3. Do e-mail addresses stay in the logs? `AGENTS.md` and the template allow them; the brief for this pass counts them as values to keep out. Recommended: leave the template's rule for now, and change it there if at all.
4. May `stop_grace_period` be set in `compose.yaml`?

### Questions for the build

1. Is the link between the creating request and its deliveries by id enough? A real span link would need the trace id stored with the notification. Recommended: by id.
2. Where will the decision helper live: the template, or a copy of Suzu's?
3. Does each callback need its own full reconciler pass? It decides what its trace shows. Recommended: leave the behaviour and give items their own traces.

### Not verified

- Every production number, and which database production uses: `docs/operations.md` recommends PostgreSQL, `compose.yaml` mounts a SQLite volume.
- How Anchor is deployed now, how long a swap takes, and whether `dbcleanup` is scheduled.
- How long Loki and Tempo keep data, and whether any alert outside `prometheus/rules` counts Anchor's lines.
- That the merge compiles and passes `make verify` once resolved. Only the conflicts were computed.
- Span counts per unit. They come from counting statements, not from a recorded trace.
- What Pushover really answers for a refused token on a receipt call. The code's path is certain, the provider's answer is not.
- The sign-in, session and docs handlers beyond their log calls, outside calls and the parts named here.
