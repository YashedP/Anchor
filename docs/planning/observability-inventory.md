# Observability inventory

Written 2026-12-23 from `origin/main` at `112266e5`. Line numbers are for that commit. Paths are under `internal/` unless they start with `cmd/`, `docs/`, or name a file at the root.

This is a read of the code. Nothing was run against production, no outside service was called, and no Go code changed. One throwaway test (written, run and deleted, not committed) checked the claims marked **tested**. What could not be verified is listed at the end.

**Built.** Slices 1, 3, 6 and 7 came with part 1 (#9), and slices 2, 4, 5 and 8 with part 2. What is recorded now is in [Investigating](../guides/investigating.md), and this page stays as it was found. Decided differently: e-mail addresses are not masked (owner, 2026-12-22); rows 20, 21, 22 and 34 have no note, because the problem code says it; row 32 is the span attribute `client.address_source`; the number of ended sessions (rows 14, 15) and the event that won (row 35) are not recorded, because both need another statement or a changed one; `sessions.ended` and the queue's metrics were left out, because the `decisions` counter and one SQL query answer them.

This repo is two things: a small deployment (`boilerplate-api`), and the template Anchor, SpotiNotifs, Tesla Charger and Suzu are built from. A gap here is a gap in all of them, and a fix here reaches them by merge.

## The findings that matter most

1. **A refused request does not say why.** `api.WriteError` answers every 4xx without a line or a span attribute (`api/middleware.go:28-33`), so its `code`, such as `goal_limit_reached`, is lost. The request line has only the status. **Tested.**
2. **The request line does not say who.** `http request` is written with the context from before sign-in was checked (`middleware/logging.go:66-69`), so it never has `user_id` or `session_id`, although `docs/features/logging.md` says it does "when known". The span does have them. **Tested.**
3. **A panic is recorded as INFO, and its text goes on the span.** `net/http` prints it through `slog` with no trace id; there is no `http request` line, no status and no request metric; and the span gets an `exception` event with the panic's text, which breaks the template's own rule. **Tested.**
4. **The nightly cleanup's log line does not reach Loki.** It runs with `docker exec`, whose output is not in the container's log file (`docs/guides/deployment.md`, "Monitoring"). A failed run leaves a trace that says only the error's kind. A run that fails before the job starts leaves nothing.
5. **Several changes to an account leave no named line:** password sign-in, password reset (which ends every session), a completed e-mail change, a revoked session, API keys created or revoked, and the account deletion itself.
6. **Object storage has no spans at all** (`storage/s3.go:107-177`), so a slow avatar request or cleanup cannot be explained.
7. **Webhooks with a bad signature are answered 400 in silence** (`service/payment/stripe.go:342-344`, `handler/billing.go:298-301`). A wrong webhook secret would stop all billing updates with no log line about it.

## 1. The six questions

| # | Question | What it covers here |
|---|---|---|
| 1 | Why was this request refused or failed, and for whom? | The rule that decided: validation, sign-in, scope, CSRF, CORS, rate limit, plan limit, billing state, or a fault of ours |
| 2 | Why could this person not sign in, or why were they signed out? | Code, password, OAuth, refresh-token rotation, reuse, the per-session limit, expiry |
| 3 | Did this e-mail go out, and if not, why? | Sign-in, reset and change codes, notices, newsletter. "Not sent on purpose" is one of the answers |
| 4 | Why does this subscription not match Stripe? | Webhook rejected, ignored, duplicate, older than what is stored, or never received |
| 5 | Did last night's cleanup run, what did it do, and what is left? | `cmd/dbcleanup` and the object-deletion queue |
| 6 | Why was this request slow? | Our database, password hashing, image work, storage, a provider, or a deliberate delay |

Can they be answered today?

| # | Today |
|---|---|
| 1 | Status and route: yes. The reason: only for CSRF, sign-in rate limits, password sign-in, password and e-mail changes, OAuth, and 5xx |
| 2 | OAuth and refresh-token reuse: mostly. Wrong or expired code, unknown refresh token, rejected access token: no |
| 3 | Accepted by Resend: yes, by address. Resend's own message id is thrown away, so it cannot be followed further. Not sent because no such account: no |
| 4 | Mostly: this is the best-logged part. Bad signature: no. Duplicate and stale are one word |
| 5 | That it ran: from the metric. What it deleted: from the trace, if it deleted anything. Why it failed: no |
| 6 | Database and most provider calls: yes. Storage, hashing, image work, the deliberate reset delay: no |

## 2. Where this repo stands against the template

It **is** the template. `HEAD` of `origin/main` is `112266e5`.

| Check | Result |
|---|---|
| Behind by | Nothing |
| `git merge-tree --write-tree HEAD 112266e5` | Returns `HEAD`'s own tree (`6b09782e`). A merge is empty and conflicts on nothing |
| Local changes to the shared pieces | None: these files are the shared pieces |

So "merge boilerplate main" is no slice here. The question for this repo is the reverse: what do the apps have that should come back to the template? I compared the telemetry and logger packages with Suzu at `fc12665d`:

| Piece | Template | Suzu | Do |
|---|---|---|---|
| Telemetry package | Newer: `job.name`, `interrupted`, error kinds, `SpanBudget()` | Older `job.go`; small differences in `metrics.go` and `transport.go` | Suzu merges the template |
| `logger/logtext` | Has it | Not at this path | As above |
| E-mail masking in every line (`logger/mask.go`) | **Lacks it**; logs full addresses as a written exception | Has it | Bring it here (section 8) |
| Logger for a command that prints reports (`logger/command.go`) | Lacks it | Has it | Leave: `dbcleanup` prints no report |
| Decision helper (`internal/decision`) | Lacks it | Not on its `main` yet; planned in its Deploy B | Bring it here once it has landed, before the other apps need it |

What the template provides and what its own app uses:

| Piece | Used by this app |
|---|---|
| Server spans, route names, database spans | Yes (`routes/routes.go:104-117`, `db/db.go:43`) |
| `RunJob`, `Idle`, span budget | Yes, once (`cmd/dbcleanup/main.go:113-121`) |
| `ExternalHTTPTransport` | Yes, four clients (section 4) |
| `HTTPTransport` | No: this app calls none of the owner's services |
| `WithoutStatementSpans` | No, and nothing here needs it |
| `Counter`, `Histogram` | No product metric exists |
| `Tracer()` for named phases | No |

## 3. Every unit of work

### Background work and commands

| Unit | Where | Root span | Idle | Span should carry |
|---|---|---|---|---|
| Database cleanup, once a night | `cmd/dbcleanup/main.go:113` | **Yes** | Nothing deleted and nothing attempted (`:157`) | Has the counts. Add which limits were reached and `objects_deleted`; today both are only on the log line (`:166-178`) |
| The same command before the job starts: configuration, database, storage | `cmd/dbcleanup/main.go:70-102` | **No**, and no metric | Never | Outcome `error` and its kind |
| Server start: open the pool, migrate, check billing state | `cmd/server/main.go:77`, `app/app.go:65-211` | No, by design (`docs/features/logging.md`) | Never | Leave untraced. It needs lines, not spans (section 7) |
| Rate-limiter clean-up, 17 goroutines, every 5 min (13 sign-in limiters, 4 for API keys) | `middleware/ratelimit.go:81`, `:227`; `ratelimit/memory.go:28`, `:80` | No | Always | None. Memory only |
| `cmd/accesstokenkey` | `cmd/accesstokenkey/main.go:24` | No | - | None. It prints a private key: never add telemetry |
| `cmd/consumeriface`, `cmd/openapicontract` | build tools | No | - | None |

There is no queue consumer, no worker and no scheduler in the process. The object-deletion queue is worked by the cleanup command, and once inline when an account is deleted (`service/user.go:87`).

Phases in the cleanup: `delete expired sign-in data` (`service/database_cleanup.go:61`) and `delete queued objects` (`:70`). They exist in the code and split the only two things that can be slow.

### Requests

Every request except `GET /health` (`routes/routes.go:169-179`) has a server span. The ones that matter most:

| Request | Where | Real phases with no span today | Outcome to put on the span |
|---|---|---|---|
| `POST /webhooks/payment/{provider}` | `handler/billing.go:260` | None needed | `payment.event_id`, type, outcome (applied, duplicate, stale, ignored, rejected), subscription id |
| `POST /v1/auth/refresh` | `handler/auth.go:1520` | None | Which of the five branches of `identity/refresh.go:19-32` was taken |
| `GET /auth/{google,github}/callback` | `handler/auth.go:545` | None: provider calls have spans | mode, provider, the error code sent to the browser |
| `POST /v1/auth/email-challenges` and `…/verify` | `handler/auth.go:1289`, `:1332` | None | challenge id, outcome, whether an account was created |
| `POST /v1/auth/password` | `handler/auth.go:1389` | The bcrypt check (`identity/password.go:28`) | outcome |
| `POST /v1/auth/password-reset/email-challenges` | `handler/auth.go:1564` | bcrypt (`identity/password_reset.go:42`), the delay (`handler/auth.go:1654`) | whether an e-mail was sent |
| `POST`, `GET /v1/account/avatar` | `handler/account.go:659`, `:538` | Decode and resize (`service/file.go:93`), storage | bytes, image size |
| `DELETE /v1/account` | `handler/account.go:779` | Storage deletions | objects deleted, objects left for the cleanup |
| `POST /v1/billing/checkout` | `handler/billing.go:104` | None: Stripe has spans | new, reused, replaced or refused; reservation id |
| `POST /v1/goals` | `handler/goal.go:202` | None | None. See section 11: about 108 spans |
| Any API-key request | `middleware/api_key_auth.go:102` | None | why the key was refused |

`CORS` runs before `RequestContext` (`routes/routes.go:107-108`). A refused origin therefore has a span but no request id, no `X-Request-ID` header and no request line (`middleware/cors.go:43-47`).

## 4. Every outside call

All go to other parties, or to storage that may be the owner's own. **No call may carry a trace header:** none goes to a service that continues a trace.

| Client | Where | Talks to | Span today | Transport |
|---|---|---|---|---|
| OAuth code exchange, Google and GitHub | `handler/auth.go:643`, client `:164` | Another party | Yes | `ExternalHTTPTransport`, correct |
| GitHub user and e-mails | `handler/auth.go:923`, `:958` | Another party | Yes, through the same client (`:576`, `:622`) | Correct |
| Google discovery and signing keys | `oidcverify/verifier.go:178`, `:197`, client `:81` | Another party | Yes | Correct |
| Resend: nine e-mail methods | `service/email/email.go:47-265`, client `:34` | Another party | Yes | Correct |
| Resend: newsletter contact | `service/email/email.go:123` | Another party | Yes | Correct |
| Stripe: checkout create and read, portal | `service/payment/stripe.go:226`, `:257`, `:319`, client `:132` | Another party | Yes | Correct |
| **Object storage: put, get, delete** | `storage/s3.go:124`, `:133`, `:168` | S3-compatible: another party, or the owner's SeaweedFS | **No** | By hand; see below |
| **Sentry**, optional | `logger/logger.go:50-61` | Another party | No | Leave without spans: it is part of monitoring |
| OTLP export | `telemetry/telemetry.go:108`, `:115` | The owner's collector | No | Correct: it must not trace itself |

What may and may not be recorded:

| Call | May record | Must not record |
|---|---|---|
| OAuth exchange | host, path, status, kind of error | The body: code, PKCE verifier, client secret. The error's text: `oauth2` quotes the provider's answer. It goes on the log line only through `logtext`, as today (`handler/auth.go:569`) |
| GitHub API | host, path, status | The bearer header; the e-mail list; the GitHub user id |
| Google | host, path, status | The ID token, its claims, the nonce |
| Resend | host, path, status, kind of e-mail, Resend's message id | The API key, address, subject, body, code. The newsletter path holds the audience id (`audiences/{id}/contacts`): an account setting, not a credential |
| Stripe | host, path, status | The secret key, customer e-mail, the checkout and portal URLs (anyone with the URL can open them). A read puts the checkout session id in the path (`stripe.go:257`). It is no credential without the secret key, and the app logs it already (`:240`) |
| Object storage | operation, bucket, bytes, status, kind of error | Credentials and signed headers. The object key holds the user id (`users/{id}/avatars/…`, `service/file.go:108`): fine on a span, never in a metric label |

Object storage needs its spans in `PutObject`, `GetObject` and `DeleteObject`, not in the HTTP transport: the AWS SDK applies its timeouts and redirect rules only to its own client type (`docs/features/logging.md`, "Outbound HTTP"). A span around the method also covers the SDK's own retries; put the attempt count on it.

`ExternalHTTPTransport` spans take nothing from the span budget, which covers database statements only (`telemetry/budget.go:50-65`). Storage spans would have the same gap, and one cleanup run can delete 5,000 objects (500 × 10, `cmd/dbcleanup/main.go:30-31`). **The template needs a budget for client spans before storage is wrapped.**

## 5. Every wait, retry and back-off

| Where | What decides the length | Record |
|---|---|---|
| `handler/auth.go:1654-1676` | A password-reset request is held to at least 1 s plus up to 250 ms, so its time does not reveal whether the account exists | Wait span, reason `constant_time_answer`. Without it question 6 always blames this route |
| Stripe SDK | Up to 2 retries with a sleep between (`stripe-go` `stripe.go:48-54`, `:955-988`) | Each try is its own span already; the gaps are visible. Add the retry count to the parent |
| AWS SDK | Its standard retries, inside each storage call | `attempts` on the storage span |
| `identity/refresh.go:45-50` | No sleep: up to 3 tries when another request changed the session first | `request_repeated`, with the try number |
| `identity/email_sign_in.go:111-122` | No sleep: one second try after a concurrent sign-up of the same address | `request_repeated` |
| `service/object_cleanup.go:122-128`, `:145` | A failed deletion waits 1 min, doubling to 24 h, in the table | A field, not a span: `next_attempt_at`. The attempt number is in the error's text |
| Account and session row locks, such as `identity/store/session.go:368` | Another transaction on the same user | Nothing new: it is inside the statement's span |
| SQLite `busy_timeout(5000)` (`db/db.go:25`) | Another writer, at most 5 s | The same |
| Connection pool, at most 25 (`db/db.go:22`) | A free connection | The pool metrics count it |

Time limits, for reading a trace: 10 s per OAuth step (`handler/auth.go:55`), 5 s for Google's keys (`oidcverify/verifier.go:26`), 60 s for Resend (`email.go:19`), 80 s for Stripe (`stripe.go:27`), 30 s and 10 s for storage writes and deletes (`s3.go:19-20`). `GetObject` has none. The server cuts a response off at 30 s (`cmd/server/main.go:26`), before Resend's and Stripe's limits.

## 6. Decision points

A decision point is a choice that is not an error and that nobody could reconstruct later. Plain validation is left out.

One rule covers most refusals: **record the problem's `code` once, in `api.WriteError`.** A row below for a refusal that has a code asks only for what the code does not say.

### The kinds

| Kind | Meaning here | From Suzu |
|---|---|---|
| `credential_rejected` | A token, cookie, code or key was not accepted | New |
| `session_ended` | The app ended a session, or found it already ended | New |
| `blocked` | A limit or policy refused the request | Yes |
| `event_ignored` | A provider's event was received and not applied | New |
| `followup_skipped` | An e-mail or a clean-up step was not done, or put off | Yes |
| `fallback_used` | A second method or value was used | Yes |
| `request_repeated` | The same work was asked for or done again | Yes |
| `treated_as_empty` | Nothing was there, and that counted as success | Yes |
| `record_set_aside` | Something unreadable was left out | Yes |
| `answer_reclassified` | One outcome was answered as another | Yes |

Ten kinds. An app that merges the template adds its own and keeps these.

### The points

"Now" says what is recorded today.

| # | Where | Kind | When | Now | What a reader wants |
|---|---|---|---|---|---|
| 1 | `middleware/auth.go:61-66` | `credential_rejected` | The access token fails; the request goes on as anonymous | Nothing | Which check. `authtoken/token.go:197-225` gives one error for all of them; expired is normal, an unknown key id after a key rotation is not |
| 2 | `middleware/api_key_auth.go:133-141`, `:163-172` | `credential_rejected` | The bearer value is malformed, or no key of ours | Nothing | Which of the two |
| 3 | `middleware/api_key_auth.go:203` | `credential_rejected` | The key is refused for one of seven reasons (`:257-265`) | Nothing: all answer `invalid_token` | The reason, the public key id, and for an address refusal the address |
| 4 | `handler/auth.go:1523` | `credential_rejected` | Refresh without a refresh cookie | Nothing | That the cookie was missing, not bad |
| 5 | `identity/refresh.go:39`, `:67` | `credential_rejected` | The refresh token is malformed, or matches no live session | Nothing | Which of the two |
| 6 | `identity/store/auth.go:565-587` | `credential_rejected` | An e-mail code fails: wrong code, last try used up, or no such live challenge | Nothing: all answer `invalid_email_code` | Which, the challenge id, tries so far |
| 7 | `handler/auth.go:1141`, `:1349`, `:1628`, `handler/account.go:371` | `credential_rejected` | A code arrives without the browser's own cookie | Nothing | That it was the browser, not the code. The usual cause is opening the mail on another device |
| 8 | `handler/auth.go:1695`, `:1710` | `credential_rejected` | A password reset without a valid grant | Nothing | Missing or expired |
| 9 | `handler/auth.go:657-667` | `credential_rejected` | The provider sent the browser back without a code, as when the person cancels | A line that a field is missing | The provider's `error` value, matched against a fixed list, never copied |
| 10 | `identity/refresh.go:110-113` | `session_ended` | The session passed its refresh-token limit | A line **with no user or session** | Both ids. `refreshOnce` has them (`:75`) |
| 11 | `identity/refresh.go:151-154`, `:164-167` | `session_ended` | The same during recovery; a superseded token was reused | Logged with both ids | Age of the token |
| 12 | `handler/session.go:73`, `:84` | `session_ended` | `GET /v1/session` finds the session or user gone, clears the cookies and answers 200 "signed out" | Nothing | That the server ended it, and the session id. The main gap for question 2 |
| 13 | `middleware/auth.go:178`, `:211` | `session_ended` | A valid access token, but its session is gone | Nothing | As above |
| 14 | `identity/store/auth.go:878` | `session_ended` | A password reset deletes every session of the user | Nothing | User id, how many |
| 15 | `identity/store/auth.go:708` | `session_ended` | A password change deletes the others | A line without the number | How many |
| 16 | `identity/session.go:62-79` | `treated_as_empty` | Logout with a token that matches nothing | Nothing | That no session ended |
| 17 | `middleware/ratelimit.go:1042` | `blocked` | A sign-in limit was reached | Address and path | Which of the 13 limiters, address or account, seconds left |
| 18 | `middleware/api_key_auth.go:291-296` | `blocked` | An API-key limit was reached | Nothing in the log | Which of the four limiters, the limit |
| 19 | `middleware/cors.go:43-47` | `blocked` | The origin is not allowed | A span with status 403 | The origin's host, cut to a fixed length: the caller chooses it |
| 20 | `middleware/api_key_auth.go:126`, `middleware/auth.go:160` | `blocked` | A key on a route that takes none, or without the scope | Nothing | Needed scope |
| 21 | `repository/goal.go:97`, `:111` | `blocked` | The plan changed meanwhile; the goal limit is reached | Nothing | Count, limit, plan |
| 22 | `repository/account.go:178`, `:182` | `blocked` | Account deletion refused: checkout open, or subscription active | Nothing | Subscription status, period end, reservation status |
| 23 | `repository/checkout_reservation.go:91`, `:108`, `:110` | `blocked` | Checkout refused: already billing, another plan pending, or paid and waiting for the webhook | Nothing; the last two share `checkout_pending` | Which. The last one lasts until the webhook arrives |
| 24 | `repository/checkout_reservation.go:99-105`, `service/payment/stripe.go:178` | `request_repeated` | A pending checkout's URL is handed out again | Nothing | Reservation id, age |
| 25 | `service/payment/stripe.go:210-242` | `request_repeated` | A checkout past its time is looked up at Stripe: still open, complete, or replaced | Only the new one is logged | Which, old and new reservation id |
| 26 | `identity/refresh.go:45-50` | `request_repeated` | The session changed under the request | Nothing | Try number |
| 27 | `identity/email_sign_in.go:54-66`, `:111-122` | `request_repeated` | The address changed owner between read and write | Nothing | Which of the two |
| 28 | `identity/refresh.go:82-88` | `fallback_used` | A superseded token inside its 30 s: access token only | Nothing | Span only: it is normal |
| 29 | `identity/refresh.go:89-91` | `fallback_used` | A lost answer is recovered | Logged | - |
| 30 | `service/payment/stripe.go:770-808` | `fallback_used` | The subscription was found by customer or by metadata, not by its own id | Nothing | Which one matched |
| 31 | `handler/auth.go:902-909` | `fallback_used` | GitHub gave no verified address: sign-in goes on with the account id alone | Nothing | That it was so. A new person is then refused with `email_not_verified` |
| 32 | `clientip/resolver.go:61-80` | `fallback_used` | Which source gave the client's address: provider header, forwarded header, or the peer | Nothing | The source, on the span. A wrong proxy setting makes all users share one rate limit |
| 33 | `service/payment/stripe.go:342-344`, `handler/billing.go:298` | `event_ignored` | The webhook's signature or body is invalid | A span with status 400 | Signature or body, WARN |
| 34 | `handler/billing.go:261`, `:294` | `event_ignored` | Billing is off, or no such provider | A span with status 404 | Which |
| 35 | `repository/subscription.go:286`, `:334`; `repository/checkout_reservation.go:278`, `:403` | `event_ignored` | Seen before, or older than what is stored | `duplicate_or_stale` | Which. For stale, the event that won |
| 36 | `repository/checkout_reservation.go:359-361` | `event_ignored` | The event is stale for the subscription, but the reservation is still settled | `applied: false` | That half of it was applied |
| 37 | `service/payment/stripe.go:371`, `:494`, `:558`, `:625`, `:670`, `:684`, `:727`, `:741` | `event_ignored` | Unknown type, unknown subscription, not about a subscription | Logged | Already enough |
| 38 | `identity/password_reset.go:45-47` | `followup_skipped` | No such account, or it has no password: no e-mail, and the answer is the same 202 | Nothing | Which, never the address in full. The answer and its timing must not change |
| 39 | `handler/auth.go:1583-1585` | `followup_skipped` | The reset code could not be sent, answered 202 | A line **with no subject** | Challenge id |
| 40 | `handler/newsletter.go:57-61` | `followup_skipped` | Sign-up failed, or no audience is set; answered 202 | Logged | Already enough |
| 41 | `service/user.go:88`, `:93`, `:118`; `identity/email_change.go:75`; `identity/oauth.go:219`, `:230` | `followup_skipped` | A notice or an object deletion after the main work failed | Logged | Already enough |
| 42 | `service/file.go:116`, `:124`, `:190` | `followup_skipped` | An old avatar could not be deleted | Logged | That **nothing will try again**: these objects are not queued (section 13) |
| 43 | `identity/cleanup.go:92`, `service/object_cleanup.go:93` | `followup_skipped` | The cleanup reached its batch limit | On the log line | Put it on the span, since the line is not collected |
| 44 | `service/blog.go:46-49` | `record_set_aside` | An unreadable post is left out of the list | Nothing | File, reason |
| 45 | `markdown/parser.go:69-72`, `service/blog.go:95-98` | `record_set_aside` | Bad front matter or date is dropped: no title, date zero | Nothing | File, which |
| 46 | `handler/docs.go:41-45`, `handler/legal.go:30-34` | `record_set_aside` | Content does not load at start; the error is discarded | Nothing | One WARN at start |
| 47 | `identity/oauth.go:158-160`, `:167-169`; `service/file.go:207` | `treated_as_empty` | Disconnecting or deleting something that is not there succeeds | Nothing | Span only |
| 48 | `middleware/auth.go:103-115` | `answer_reclassified` | A 500 becomes 401, because the session has ended | Logged | - |
| 49 | `oidcverify/verifier.go:106-116` | `answer_reclassified` | A failed check counts as "Google unreachable" and not as a bad token | Logged, `issuer_unreachable` | - |

That is 49 rows, 9 of them already recorded well enough (11, 29, 37, 40, 41, 48, 49, and 42 and 43 in part). None sits in a loop over items except 44 and 45, which need one summary per request.

**Line or span only.** Every request has its own trace, so the span event is always there. Write a log line as well only when state changed or someone should look: rows 3, 6, 10-15, 18, 23, 25, 33-36, 38, 39, 42 and 44-46. An expired access token (row 1) or a refresh inside its 30 seconds (row 28) happens all day and must stay off the log.

## 7. Logging problems

### Wrong or missing

| Problem | Where | Fix |
|---|---|---|
| The request line has no user, session, key or route | `middleware/logging.go:69-75` | Let the inner middleware hand the principal back, as `routeMatch` does for the route (`telemetry/http.go:26-31`). Add `route` and the problem code |
| An API-key request never logs its key | `logger/context_handler.go:18-21` reads the user and session only | Add `api_key_id` |
| A 4xx has no reason | `api/middleware.go:28-33` | Section 6 |
| A panic is INFO, plain text, no trace, and its text is on the span | No `recover` in the app; `cmd/server/main.go:90` sets no `ErrorLog` | Recover inside the span, write one ERROR line, then panic again with `http.ErrAbortHandler`. The client sees the same cut connection, and neither `net/http` nor the span repeats the text |
| Password sign-in succeeds without a line; e-mail and OAuth sign-ins have one | `handler/auth.go:1408-1415` | One INFO line |
| Password reset completed, all sessions ended: no line | `identity/password_reset.go:102-138` | One INFO line |
| E-mail change completed: no line | `identity/email_change.go:97-99` | One INFO line |
| Account deleted: only "email sent", and only if that worked | `service/user.go:68-98` | One INFO line with the user id |
| A session revoked from the list; API key created, changed, revoked: no line | `identity/session.go:140`; `service/api_key.go:93`, `:152`, `:186` | One INFO line each, ids only |
| Session ended at its limit: no user, no session | `identity/refresh.go:111` | Pass the session in |
| Reset code not delivered: no subject | `handler/auth.go:1584` | Challenge id |
| A clean stop leaves no line, and a start does not say which build it is | `cmd/server/main.go:88`, `:128-143` | "server stopped"; a version field on the start line and `service.version` on the resource (`telemetry/telemetry.go:164-167`) |
| "database connected" is written before the first ping | `db/db.go:55-57` | Move it after the ping |
| A sitemap failure is a 500 with no line | `handler/seo.go:63` | `api.WriteError` or one line |

### Levels

| Where | Now | Rule says |
|---|---|---|
| A panic, through `net/http` | INFO | ERROR |
| An avatar left behind: `service/file.go:117`, `:125` against `:191` | WARN, WARN, ERROR | The same thing in all three. The file is lost track of, so ERROR, until it is queued; then WARN |
| An avatar download the client gave up on: `handler/account.go:590` | ERROR if the write fails before the context reports the cancel (`api/middleware.go:36` asks for `context.Canceled`). From reading, not tested | INFO |

### Not in our format

Three libraries print around the logger:

| Source | What appears |
|---|---|
| goose, through the standard `log` | A changing sentence as the message at INFO: `goose: no migrations to run. current version: 7`. Use `goose.SetLogger`, or drop it and put the version on our line |
| The Stripe SDK (`stripe-go` `log.go:50`, `:87-93`) | `[ERROR] …` as plain text on stderr, with no service and no trace. It repeats a failure we log. A connection error prints Go's text, address included |
| `net/http` | Panics and its own complaints, as INFO with no trace |

### Logged twice

Stripe API failures (above). Nothing else: the one-failure-one-line rule is followed.

### Calls without `ctx` (14)

| Where | Verdict |
|---|---|
| `config/config.go:411`, `:538`, `:571` | Fine: before the logger exists |
| `cmd/server/main.go:48`, `cmd/dbcleanup/main.go:50`, `:130` | Fine: no trace is open |
| `telemetry/db.go:105`, `errors.go:64`, `internallog.go:89`, `metrics.go:36`, `:58` | Fine: no request behind them |
| `db/migrate.go:83`, `:103` | Harmless. Pass `ctx` when goose's logger is changed |
| `service/payment/stripe.go:137` | Harmless: start-up |

None loses a trace id that existed.

### Sentry, when switched on

- Its events have no `trace_id`, `service` or `env`: only the stdout handler is wrapped (`logger/logger.go:46`, `:55-57`).
- Nothing flushes it at exit, so the error that stopped the process can be lost. There is no `Flush` in the repo.
- It sends "Sentry initialized successfully" on every start (`:60`), and a failed start of Sentry is silent (`:54`).

### Fine as it is

The Stripe webhook lines (event id, type, delay, outcome on every one); the cleanup's single summary; `oauthFailureLevel` and `logRefusal`; the OAuth `issuer_unreachable` split; `logtext` on outbound errors; every message is a fixed phrase; no secret, token or query string is logged in production; no line inside a loop.

## 8. Secrets and personal data

| Value | Where it could leak | State |
|---|---|---|
| Access, refresh and CSRF tokens; browser secrets; reset grants | Headers and cookies | Never recorded. Keep it so |
| E-mail codes | `service/email/email_dev.go:30`, `:38`, `:46`, `:70` log them | Development only (`app/app.go:120`), and `APP_ENV` accepts only two values (`config/config.go:582-586`). Fine |
| API keys | `Authorization` header | Never recorded. `api_key.id` is the row's id |
| OAuth code and state | Query of `/auth/*/callback` | Cut from the span (`telemetry/redact.go:24-35`); the request line logs the path only |
| ID token, client secrets, Stripe, Resend and storage keys, webhook secret, signing key, pepper | Configuration, request bodies | Not recorded |
| Checkout and portal URLs | `checkout_reservations.checkout_url` | In the database only. Never log them |
| **E-mail addresses** | 18 production log calls: 10 in `service/email/email.go`, `identity/email_sign_in.go:73`, `:136`, `identity/oauth.go:90`, `identity/password_reset.go:57`, `service/user.go:94`, `:119`, `handler/newsletter.go:58`, `handler/auth.go:1403` | Allowed by the template's written exception, kept 30 days by default. Suzu already masks them. **Mask here too** (`o***@example.com`), and add a user or challenge id wherever the address was the only subject |
| Client address | `remote_addr` and `ip` on lines; `client.address` and `network.peer.address` on spans | Intended for security. **But the span's `client.address` is the first `X-Forwarded-For` value, which any caller can set** (tested: `203.0.113.9` from an untrusted peer). It can disagree with the line, which uses the checked resolver. Overwrite it with the resolver's |
| User agent | Span, `sessions.user_agent` | Fine |
| User, session, challenge, subscription, reservation, Stripe event, customer and subscription ids | Lines and spans | Internal ids. Never metric labels |
| Provider subject (Google or GitHub account number) | `auth_identities.provider_subject` | Not logged. Keep it out |
| Goal titles and notes, profile names, avatar file names | Request bodies | Not logged. The name goes into e-mail text only |
| **Panic text** | Span event and log | Can hold anything. Section 7 |
| Statement text | `db.query.text` with placeholders | No values |

## 9. What the database already records

| Question | Table | Answers | Does not |
|---|---|---|---|
| 2 | `sessions` | Live sessions: start, last seen, expiry, address, browser | An ended session: its row is deleted, so why it ended is only in the log |
| 2 | `superseded_refresh_tokens` | When each token was replaced | Goes with the session |
| 2 | `email_auth_challenges` | Open challenges, `failed_attempts`, expiry | Used ones are deleted at once; expired ones at the next cleanup |
| 3 | None | - | Nothing records an e-mail. The log is the only record |
| 4 | `subscriptions` | Current state, and the last event that won: time, rank, id | History |
| 4 | `provider_events` | Which event ids were seen, for which subscription | Type, time, applied or not |
| 4 | `checkout_reservations` | Status, plan, times, Stripe session | Only the latest per subscription |
| 5 | `object_cleanup_jobs` | What waits, `attempt_count`, `last_attempt_at`, `next_attempt_at` | The error. Finished rows are deleted |
| 1 | `api_keys` | Status, times, `revoked_reason`, last use (updated at most hourly, `config/config.go:55`) | Refused attempts |

No schema change is proposed. The log carries what is missing: how a session ended, the type and outcome of an event, the result of an e-mail.

## 10. Metrics

| Exists | From |
|---|---|
| `http.server.*`, labelled method, status, route, `error.type` | `telemetry/telemetry.go:183-194` |
| `job.runs`, `job.duration`, labelled `job.name`, `outcome` | `telemetry/job.go:203-212` |
| `db.sql.*` connection pool | `telemetry/db.go:103-107` |

| Missing | Labels, all from fixed lists | Question |
|---|---|---|
| `auth.attempts` | method (password, email_code, google, github, api_key, refresh), outcome | 2 |
| `sessions.ended` | reason | 2 |
| `emails.sent` | type (the 9 kinds), outcome | 3 |
| `webhooks.received` | provider, type (the 7 handled, else `other`), outcome | 4 |
| `requests.refused` | limiter (the 17, by purpose) | 1 |
| Time of the last cleanup that succeeded | none | 5 |
| Rows left in `object_cleanup_jobs`, oldest age | none | 5 |

**A counter is the wrong shape for the cleanup.** Each night is a new process whose `job.runs` starts at 0 and is exported at 1. Prometheus sees `1` again, not an increase, so `increase()` finds nothing. Until there is a "last success" time, ask whether the series was present at all, as in `present_over_time(job_runs_total{job_name="database cleanup"}[26h])`.

Reserved names: no label is called `job`, `instance` or `le`. The rename to `job.name` is done here (`telemetry/job.go:22`).

## 11. Volume

Production traffic was not measured. From the code:

| Unit | Spans now | Lines now | After the pass |
|---|---|---|---|
| `GET /health`, every 10 s from Docker (`compose.yaml:34`) and every minute from the uptime check | 0 | 0 | 0 |
| A content page | 1 | 1 | 1 / 1 |
| `GET /v1/session`, signed in (`handler/session.go:72-99`) | 5 | 1 | 5 / 1 |
| `POST /v1/goals` | about 108 | 1 | Same, or capped |
| Avatar upload | about 7 | 1 | about 10 / 1 |
| Webhook | about 8 | 3 | Same / 3 |
| Refused request | 1 to 5 | 1 or 2 | Same; the reason joins the existing line |
| An idle cleanup run | 0 kept (6 dropped) | 1, not collected | 0 / 1 |

Spans a day ≈ requests × 1 to 10. For a template deployment with few users that is small beside Suzu's 60 a second, and the pass adds a few percent.

What has no bound and needs one:

| What | Why | Proposal |
|---|---|---|
| `POST /v1/goals` | 100 entries are inserted one statement at a time (`repository/goal.go:123-130`), and requests have no span budget (`telemetry/budget.go:36`) | A default budget for requests, about 200, set in `HTTPMiddleware`. Batching the insert is a separate change |
| Storage deletions in one cleanup | Up to 5,000 | A client-span budget (section 4) |
| Requests from strangers: scans, floods of refused sign-ins | One trace and one or two lines each, all kept | Leave. The logs are capped at 60 MB per container (`compose.yaml:29-30`) |
| Traces a stranger joins | Any caller's `traceparent` is continued (`telemetry/http.go:33-36`), so one id can gather any number of requests | Section 13 |

## 12. Proposed build slices

"Merge boilerplate main" comes first in the other apps. Here it is empty, so slice 0 is only that check.

| # | Slice | Deploy |
|---|---|---|
| 0 | Confirm that `main` is still the template's newest commit. Nothing to merge | No |
| 1 | **Requests explain themselves:** problem code, user, key and route on the request line and span; one ERROR line for a panic and no panic text on the span; checked client address on the span; which limiter refused | Yes |
| 2 | **Template pieces:** the decision helper from Suzu, e-mail masking from Suzu, a client-span budget, a default span budget for requests | With 3 |
| 3 | **Outside calls and waits:** spans for storage; Resend's message id and the kind of e-mail; Stripe's own log through `slog`; the reset delay as a wait span | Yes |
| 4 | **Sign-in and session decisions,** rows 1-18, 26-29, 31, 32, 38, 39 | With 5 |
| 5 | **Billing decisions,** rows 22-25, 30, 33-36, and the event on the webhook's span | Yes |
| 6 | **Cleanup:** the whole command inside the job; limits and phases on the span; its line in Loki; a "last success" time | Yes, and a change to the schedule in Dokploy |
| 7 | **Logging review:** the missing account lines, levels, start and stop lines with the version, goose, Sentry, content that fails to load (rows 44-46) | With 8 |
| 8 | **Metrics and the guide:** section 10, `docs/guides/investigating.md` with the six questions, `logging.md` and `security.md` brought in line | Yes |

Slices 1, 2 and 3 are what the other apps gain most from. They should be on `main` before those apps finish their own passes; otherwise each app builds its own version and the next merge conflicts.

### When a deploy may happen

From `home_infra/AGENTS.md`; not checked against the live server:

- **Merging to `main` deploys.** The app is on `arch` with auto-deploy on push. That includes documentation changes, this one too, unless a path filter is set.
- **Not between 03:10 and 03:30 ET.** The cleanup runs inside the container at 03:15; replacing the container kills it. The next night does what was left.
- One container, no overlap: expect a short gap. The uptime alert fires after about 4 minutes.
- Rate limits live in memory and start again at zero. Sessions survive: the signing key is configured.
- Requests get 10 s to finish at a stop (`cmd/server/main.go:28`).
- No migration is needed by any slice.

## 13. Risks and open questions

### What could change behaviour if done carelessly

| Risk | Guard |
|---|---|
| **Telling callers more.** Refresh, e-mail code, API key and reset answers are the same on purpose for every cause | Reasons go on the span and line only. Test that body, status and headers stay identical |
| **Reset timing.** Work added only when the account exists shows in the response time | Log before the pacing in `paceForgotPasswordResponse` runs, which it does if the line is written inside the handler |
| **Wrapping the storage client's transport** turns off the SDK's own timeouts | Spans around the three methods |
| **Recovering a panic** and answering 500 would be a change | Panic again with `http.ErrAbortHandler` |
| **Setting Stripe's logger** is global | Set it once, beside `SetHTTPClient` |
| **Refresh paths that only read** must not start to write (`docs/features/security.md`) | No new statement in these branches |
| **Every change here reaches four other apps** | Names of span attributes, kinds and fields are an interface. Settle them once, with Suzu's |

### Questions for the owner

1. **Mask e-mail addresses in the template, as Suzu does?** It ends the written exception in `security.md` and `logging.md`. Recommended: yes.
2. **How should the cleanup's line reach Loki?** Let the scheduled command write to the container's own output (`> /proc/1/fd/1 2>&1`), or run it as a job inside the server. Recommended: the first; it changes only the schedule. It needs one trial on the server.
3. **Continue a stranger's trace?** The owner's own services need it, but the public API accepts it from anyone. Options: leave it, or start a new trace linked to the caller's unless the caller is known. Recommended: leave it, and write it down.
4. **Avatars that could not be deleted are never tried again** (`service/file.go:116`, `:124`, `:190`), although a queue for this exists. That is a bug to fix on its own, not part of this pass.
5. **Decision helper: wait for Suzu's, or build it here?** Recommended: wait for Suzu's Deploy B and bring it here unchanged.

### Not verified

- Live settings: whether billing, Sentry, OAuth and SQLite are what production uses (`.env` was not read), the schedule's exact command, and whether it sets `OTEL_SERVICE_NAME`. If it does not, the cleanup's metrics mix with the API's.
- Real request and span counts.
- How Dokploy keeps the output of a scheduled command, and for how long.
- That `/proc/1/fd/1` can be written by the container's user.
- That a counter from a one-shot process behaves in this Prometheus as section 10 says. It is how Prometheus counts, not a measurement.
- The per-request span counts marked "about" were counted from the code.
- Library behaviour (goose, Stripe, AWS, otelhttp) was read in the module cache at the versions in `go.mod`, not run, except where marked tested.
