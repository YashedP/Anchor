# Dedicated Reminder API

Updated: 2026-09-19
Status: implemented
Approved: 2026-09-19

## Objective and discovery decisions

Allow the account owner and authorized API clients to manage birthday reminders without creating entries in the Automations collection.
The user also identified frequent one-off reminders as a problem with the current Automations organization.
This release is API-only, as explicitly requested on 2026-09-19.
No canonical discovery file existed in either Anchor repository when planning began; this document consolidates the conversation and becomes the canonical plan.
The requirements below are the approved execution contract.

## Confirmed boundaries

- Anchor owns reminder definitions, scheduling, occurrence creation, delivery policy, and notification outcomes.
- Retain existing authentication, settings, API keys, automations, notifications, provider delivery, capabilities, webhooks, operational tooling, and database support.
- Add a dedicated reminder API and durable resource instead of one Automation per reminder.
- Support both one-off reminders and annually recurring birthdays.
- Birthday notifications remain actionable until that occurrence is completed.
- Users configure one shared birthday alert schedule with relative days, local delivery times, and urgency for each step.
- The shared schedule applies to all birthday reminders with no per-person overrides in this release.
- Completing an annual birthday occurrence cancels every remaining alert for that occasion, including completion before the birthday itself.
- Birthday urgency and delivery restrictions follow existing Automation behavior: scheduled Routine and Important alerts obey Anchor quiet hours, Emergency bypasses them, and explicit Snooze replays bypass quiet hours.
- Support Routine, Important, and Emergency birthday steps with the existing explicit emergency-escalation safeguards.
- Shared-policy edits apply only to annual occasions that have not started; started occasions retain their original policy snapshot.
- Deleting a reminder stops future alerts and cancels outstanding delivery while preserving notification history.
- After downtime, deliver birthday alerts while it is still the birthday locally, and deliver overdue one-off reminders when Anchor recovers.
- Exclude frontend implementation, dedicated pages, navigation changes, imports, contact sync, provider OAuth integration, calendar integration, and new delivery providers.
- Exclude bulk ingestion jobs, person/address-book resources, gift planning, and generic recurrence frameworks.
- Migrate existing Automations internally onto the shared rule foundation while preserving their public identity and behavior.
- Do not reclassify existing one-time Automations as reminders.
- Do not push, release, deploy, or operate on production data under this plan.

## Review status

The user delegated recovery and snooze details to existing Automation behavior where applicable, and accepted a calendar-step adaptation where necessary.
The concrete choices below are approved adaptations of existing Automation behavior.
The user approved the shared persistent foundation beneath Automations, one-off reminders, and birthdays on 2026-09-19.
The persistence and execution phases below incorporate that decision.
The user approved the reconciled execution contract on 2026-09-19.

### Approved shared foundation

Use a common internal scheduled-rule resource with feature-specific records, shared policy storage, and the existing notification execution/delivery system.
Its internal table is `notification_rules`; no generic rule-management API is exposed.
The common record owns owner identity, active/paused state, policy association, next due cursor, revision, and timestamps.
Feature-specific records own existing Automation schedules/content, one-off dates/content, and birthday names/calendar dates respectively.
Only one feature owns each rule, enforced transactionally and with database constraints where appropriate.
Public Automation collections query Automation-owned rules only.
The reminder API presents one-off and birthday resources through one collection backed by their distinct feature tables.

Separate occurrence scheduling from within-occurrence alert timing.
Use typed timing strategies for the two concrete cases: existing interval/count-based escalation and calendar-relative birthday steps.
Do not put birth dates, optional future feature fields, or a universal workflow language in the base record.
The existing Notifications, deliveries, attempts, receipts, and capability system remain the common execution layer.
Shared birthday policy updates affect unstarted occasions through a policy reference; started notifications retain immutable snapshots.
Automation and one-off policies remain independently owned unless a future product requirement explicitly introduces sharing.
Immediate API-created notifications do not need artificial scheduled-rule records.

Migrate existing Automations onto this foundation while preserving their public IDs, API shapes, lifecycle behavior, history, and frontend behavior.
Shared state and policy have one runtime source of truth in the common tables.
Adding a feature should generally require a domain record and adapter to existing scheduling/policy strategies; genuinely new timing semantics may still require extending the engine.
No claim is made that every future feature can be implemented by adding only a table.

## Repository foundation

Implementation repository: `/Users/yash/Desktop/projects/Anchor`.
Observed branch: `feature.init`.
Observed baseline: `8773837b416d5ecf84ca7cf14f1b3c2f7928e99d`.
The working tree was clean before this planning document was added.
Execution must inspect for drift and preserve subsequent user changes.
Do not reset or switch away from user work to recreate this baseline.

Reference-only frontend: `/Users/yash/Desktop/projects/Anchor-Frontend`.
Its source is outside the implementation boundary.
Boilerplate and all other sibling repositories remain unchanged.
No inherited subsystem is designated for removal.
Remove superseded code only when directly replaced by this feature and after tracing its callers.

Applicable instructions: `/Users/yash/Desktop/projects/Anchor/AGENTS.md`.
Retain Go 1.25, the declared Go toolchain, standard-library routing, sqlx, SQLite and PostgreSQL, embedded Goose startup migrations, and Handler -> Service -> Repository responsibilities.
Use existing request decoding, validation, merge-patch, Problem Details, timestamp, context, authentication, and logging infrastructure.
The current last migration is `005` in both database directories.
Append migrations; never rewrite retained migration history.

## Canonical concepts

| Concept | Meaning |
| --- | --- |
| Reminder | An owner-managed definition that produces a notification for a date or occasion. |
| One-off reminder | A reminder with one due instant. |
| Birthday reminder | A name and calendar month/day that recur each year, optionally including birth year. |
| Birthday alert policy | An account-owned sequence of alert steps shared by birthday reminders. |
| Birthday alert step | A calendar-day offset from the birthday, a local time, and an explicitly selected urgency. |
| Automation | The existing reusable schedule and policy resource, independent of reminders. |
| Notification rule | Internal owner-scoped scheduling identity shared by each scheduled feature, without creating an Automation product entry. |
| Notification policy | An independently owned or deliberately shared definition of response and within-occurrence alert behavior. |
| Notification | One occurrence with its own delivery attempts, response capability, policy snapshot, and outcome. |

A birthday is not completed forever when its current occurrence is completed.
Completion applies to that occurrence; the next annual occurrence remains scheduled.
All steps for one person's birthday year belong to one actionable occurrence, including advance alerts in the previous calendar year.
Completing its notification terminates the whole occasion's remaining steps, rather than only the alert most recently delivered.
Repeated completion is idempotent and must not close another year's occurrence.
Completion racing with dispatch must cancel queued work and prevent any later step from being queued; an already accepted external delivery cannot be recalled.
Reminder state and notification state must remain distinct.
Reminder definitions must not appear in Automation lists, counts, bulk actions, or Automation upcoming queries.
Actual reminder notifications may participate in the existing notification history and operational notification metrics.

## Proposed API contract

Use `/v1/reminders` as the dedicated collection.
Keep birthday-specific date fields structured rather than encoding dates or source identity in names.
API-only means no new UI; existing session authentication remains usable alongside API-key authentication.

| Operation | Authorization | Observable result |
| --- | --- | --- |
| `POST /v1/reminders` | Owner session + CSRF, or `anchor:manage` | Create a definition; return `201`, or `200` for an identical idempotent replay. |
| `GET /v1/reminders` | Owner session, or `anchor:read` | Owner-scoped paginated collection. |
| `GET /v1/reminders/{reminder_id}` | Owner session, or `anchor:read` | Return the definition and its next occurrence time. |
| `PATCH /v1/reminders/{reminder_id}` | Owner session + CSRF, or `anchor:manage` | Validate final state and return the updated definition. |
| `DELETE /v1/reminders/{reminder_id}` | Owner session + CSRF, or `anchor:manage` | Stop future occurrences, cancel outstanding delivery, and preserve notification history. |
| `GET /v1/birthday-policy` | Owner session, or `anchor:read` | Return the account's shared birthday alert schedule. |
| `PATCH /v1/birthday-policy` | Owner session + CSRF, or `anchor:manage` | Validate and update the shared birthday alert schedule. |

Existing notification action routes handle completion, acknowledgement, snooze, skip, and cancellation according to the occurrence policy.
Reminder CRUD accepts neither response-capability authentication nor webhook authentication.
A `notifications:create` key cannot manage reminders.
No administrator or cross-owner operation is introduced.
Other-owner identifiers return the same not-found behavior as missing identifiers.

The concrete contract below defines reminder fields, defaults, filtering, and error semantics.
Use `application/merge-patch+json` for PATCH and reject fields that do not belong to the selected kind.
Normalize before validation and use the normalized value in persistence and idempotency comparison.
Create replay must neither duplicate a reminder nor restore a previously deleted one accidentally.
Names are not identity keys; different people can share a name and birthday.
Ordinary sequential requests with retry-safe identity are sufficient for agent-assisted ingestion; no bulk endpoint is currently required.

## Architecture and persistence requirements

Keep feature-specific reminder data separate from Automation feature data, with both composed over shared rules and policies.
A common rule service and repository own activation, scheduling cursor transitions, occurrence deduplication, policy snapshots, and ownership enforcement.
Feature adapters validate their domain input and compute occurrence identity, due time, content, next occurrence, and catch-up disposition.
Automation adapters preserve existing recurrence, overlap, catch-up, manual trigger, duplication, and complete-next behavior.
One-off adapters produce one occurrence; birthday adapters use the birthday year and shared policy.
Typed policy evaluators determine interval-based or calendar-step follow-ups without feature-name branching throughout the dispatcher.
Keep handler-facing interfaces consumer-owned, repository interfaces cohesive, and wiring in `internal/app/app.go`.
Reuse dispatcher, sweeper, receipts, and response capabilities at their actual dependency boundaries.
Do not create reminder notifications by calling the public immediate-notification endpoint internally.
That endpoint assigns immediate due time and direct-API identity, which do not express a scheduled reminder occurrence.

Reminder records must be owner-scoped in SQL and cascade on account deletion.
Add durable occurrence identity and a shared rule association to notifications with explicit ownership rules.
Preserve existing public `automation_id` and expose `reminder_id` as feature projections rather than adding one notification foreign-key column per future feature.
Occurrence creation and advancing the next due pointer must commit atomically or use an equivalently verified conditional protocol.
Concurrent workers, duplicate ticks, process restarts, and retries must not create a second notification for the same logical occurrence.
Edits and pause/delete operations must compete with scheduling through database conditions, not preflight reads alone.
Existing notifications retain their policy and content snapshots after a definition is edited.
Shared-policy edits apply to annual occurrences that have not started, while started occurrences retain their policy snapshot.
Account deletion remains the boundary that removes all owner data, including reminder history.
Reminder deletion must not cascade into historical notifications; retain sufficient snapshot data to interpret them after the definition is removed.
The current Automation escalation mechanism uses prompt-count thresholds and a fixed repeat interval.
It cannot represent the requested calendar-relative birthday steps correctly.
Add a birthday scheduling strategy that feeds existing delivery machinery without approximating the requested times using prompt counts.
Persist step progress with the annual occurrence so a restart cannot replay already consumed steps.

The existing direct-notification unique index covers every notification with `automation_id IS NULL`.
The existing notification constraint also requires those rows to have an idempotency key and request hash.
The migration must explicitly reconcile these assumptions for reminders and preserve the existing direct-API deduplication guarantee.
Do not share caller-controlled direct notification keys with internal reminder occurrence keys.
Prove SQLite and PostgreSQL equivalence using migration-backed tests.

Application timestamps use `internal/timestamp`, UTC second precision, and the existing DB timestamp conventions.
Birthday month/day and optional year are calendar data, not UTC instants.
Do not introduce an artificial birth year when the year is unknown.
No new secret storage or external credential lifecycle is required.

## Temporal behavior

Birthday delivery uses configurable calendar-relative alert steps.
The user supplied this acceptance example, not a mandatory default:

| Relative day | Local time | Urgency |
| --- | --- | --- |
| Day before birthday | 22:00 | Routine, described by the user as normal |
| Birthday | 10:00 | Routine |
| Birthday | 17:30 | Important |

The policy is shared among all birthday reminders in the account.
Alert steps must resolve relative to the person's birthday for the target year, including when a pre-birthday step falls in the previous calendar year.
The occurrence identity is the birthday's year, not the year in which its first alert is sent.
Use the owner's home timezone for these local times.
Do not add unattended fixed-interval prompts between configured steps or infer escalation that the user did not configure.
Explicit response actions may schedule the replay behavior specified below.
Birthday delivery follows the existing Automation urgency and quiet-hour semantics, as requested by the user after review of the initial quiet-hour decision.
Scheduled Routine and Important steps obey the account's quiet hours, including alerts with explicitly chosen local delivery times.
Emergency steps bypass Anchor quiet hours and use the existing provider delivery behavior.
A configured 22:00 Routine step during quiet hours waits for the next allowed delivery time.
If that delay would extend past the end of the birthday locally, consume the step without sending a stale automatic alert and keep the occurrence actionable.
Routine, Important, and Emergency are supported.
Escalation from lower urgency to Emergency requires explicit opt-in and follows the existing intermediate-Important requirement for Routine-to-Emergency escalation.
Apply these safeguards to the configured chronological steps rather than substituting prompt-count timing for the requested calendar times.
Explicit Snooze replays follow Automation behavior: bypass quiet hours and replay the current urgency without consuming another scheduled escalation step.
When snooze spans scheduled steps, suppress those elapsed steps, replay the current urgency at snooze expiry, and resume steps strictly after that replay time.
The replay does not advance urgency or shift future calendar times.
Before the first delivery, snooze defers the first pending step rather than replaying an undelivered prompt.
February 29 birthdays occur on February 28 in non-leap years, documented as a fixed first-version policy rather than a configurable policy framework.
Reuse the existing DST rule: shift nonexistent local times to the next valid minute and use the earlier occurrence of an ambiguous local time once.
Use calendar-year recurrence rather than a fixed 365-day interval.
Confirmed recovery: a missed birthday alert may deliver on recovery through the end of the birthday in the configured local timezone.
After the birthday has passed, do not send stale automatic birthday alerts.
An overdue one-off reminder delivers on recovery; it does not expire merely because the account's existing Automation catch-up grace elapsed.
This does not promise provider delivery after an explicit delivery deadline or provider-recovery exhaustion.
Existing Automation follow-ups resume one pending prompt at its existing escalation position, then schedule the next interval relative to the current time.
Birthday recovery likewise resumes the earliest pending step once at its configured urgency, without advancing urgency merely because wall-clock time elapsed.
After that recovered step is queued, consume other steps whose scheduled instants have already elapsed without delivery, and resume steps strictly in the future.
Record the skipped step dispositions so recovery cannot replay them after restart.
Apply this rule when quiet-hour delays cause several steps to become eligible together.
For example, recovery at 16:00 after missing the prior-day 22:00 and birthday 10:00 Routine steps queues one Routine step and retains the future 17:30 Important step.
Do not send an overnight backlog as a burst when quiet hours end.
Recovery before the birthday uses the same rule once the first configured step is due.
The lifecycle contract below resolves creation, edits, timezone changes, and pause/resume.
The existing scheduler's account catch-up grace, whose default is 15 minutes, must not override the confirmed reminder recovery behavior.
Provider acceptance remains distinct from user completion.
Preserve existing at-least-once provider delivery semantics without promising exactly-once push delivery.
Reuse existing provider behavior; any provider behavior change requires renewed primary-source verification.

## Compatibility and frontend boundary

No frontend files are to be changed.
The current frontend understands `automation` and `api` notification origins and falls back to an API label for an unfamiliar origin.
Use `origin: reminder` and optional `reminder_id` on reminder-created notification resources, and allow these fields in notification list filters.
The existing frontend may label these rows as API and cannot filter specifically by reminder origin until a later frontend release.
This is an explicit presentation limitation of this API-only release.
Existing response pages operate on notification state and policy; verify that reminder notifications can use them without requiring a new page.
The dashboard's upcoming list continues to show Automations only in this API-only release.
No immediate reminder-management UI is promised.

## Concrete request and resource contract

All decisions in this section are planning defaults for final review.

Reminder creation requires `idempotency_key`, `kind`, and `name`.
`kind` is immutable and is either `one_time` or `birthday`.
`name` is trimmed, nonempty, and limited to 250 Unicode characters.
`state` is `active` or `paused`, defaulting to `active`.
Active creation and activation require configured owner settings and delivery credentials; paused drafts require settings but no delivery credentials.
Use the existing `delivery_integration_required` error when activation cannot deliver.

For `one_time`, require `due_at` as an RFC 3339 instant; normalize to the application UTC timestamp contract.
Require a future due time on creation and on changes to `due_at`; past-due recovery is a worker behavior, not an implicit immediate-create API.
Optional `message` defaults to `name` and is limited to the existing notification message bound of 1024 characters.
The title is `name`.
Expose existing Automation delivery-policy controls as optional request fields, including response requirement, urgency, repetition, prompt limits, completion grace, escalation opt-in and thresholds, snooze/skip, deadline, and delivery window.
Resolve omitted values on the backend using the same rules as Automation creation, with completion as the default response requirement and Routine as the default urgency.
Do not expose overlap control or a general recurrence schedule for a one-off reminder.
Return the resolved policy in the resource so clients can inspect the actual behavior.

For `birthday`, require `birthday: {month, day, year?}` with a valid Gregorian month/day and optional year from 1 through the current local year.
Limit birthday names to 240 characters so the generated notification title fits the existing 250-character bound.
Allow February 29 without a known year; when a year is provided, validate the full original birth date.
Do not allow birthday records to override times, urgency, or delivery policy.
Birthday notification title is `Birthday: <name>` and message is `<name>'s birthday is <YYYY-MM-DD>.` using the observed occasion date.
Do not infer age or require date-of-birth information beyond month/day.
Return `birthday`, `next_due_at`, and `next_occasion_date` alongside common fields.

Common server fields are `id`, `kind`, `name`, `state`, `status`, `next_due_at` when present, `created_at`, and `updated_at`.
Derived status is `active`, `paused`, or `ended`; one-off definitions end after occurrence creation and birthdays continue annually.
An ended definition does not imply its notification is completed.
Reject edits to server fields, idempotency identity, or `kind` with validation errors.
Reject a patch that changes the due time or policy of an already-started one-off reminder; callers manage its existing notification or create a new reminder.
This release does not add duplication, restore, manual trigger, or early-completion endpoints for unstarted reminders.
Completion after the first advance alert is supported through the existing notification action API.

`idempotency_key` is trimmed and limited to 200 characters, scoped to the owner and reminder-create operation.
Persist a canonical normalized request hash and reminder association atomically with creation.
Hash the normalized supplied request before resolving mutable account defaults so an identical replay remains valid after settings changes.
Look up an existing key before future-time and credential preconditions so a valid replay still succeeds after the due time or credential disconnection.
An identical replay returns the current resource with `200`; a changed payload returns `409 idempotency_conflict`.
Retain a minimal key/hash tombstone after deletion; a replay against a deleted resource returns `409 reminder_deleted`, never recreates it, and does not preserve the deleted name or birthday.
Remove these records on account deletion.
No external sync reference fields or upsert-by-name behavior are needed for this release.

GET collection supports `kind`, `status`, trimmed `q` up to 120 characters, `limit` default 25 and maximum 100, and opaque `cursor`.
Use deterministic `created_at DESC, id` ordering and existing cursor response conventions, including `items`, `limit`, `total_count`, and next/previous cursors.
Bind cursors to owner and filters and reject invalid cursors with `422`.
An empty collection returns `200` with an empty items array.
An owner-scoped missing resource returns `404`; invalid fields return `422`; missing authentication returns `401`; insufficient scope or CSRF failures follow the existing middleware contract.
DELETE returns `204` after cancellation is recorded and the definition is removed; missing or already-deleted IDs return `404`.
Use existing safe Problem Details and do not return provider errors or raw parser details.

The birthday policy exposes `steps`, `emergency_escalation_enabled`, `completion_grace_seconds` bounded to 60 through 86400, and a server-managed `revision`.
Each step has `day_offset` from -30 through 0, `local_time` in `HH:MM`, and `urgency` in `routine`, `important`, or `emergency`.
Allow 1 through 20 steps; normalize chronological order and reject duplicate day/time pairs.
Urgency is nondecreasing, preserving Automation escalation direction and the intermediate-Important safeguard.
An initial Emergency policy follows Automation initial-Emergency validation; a later transition to Emergency requires explicit escalation opt-in.
Do not infer intermediate steps or times.
GET on an unconfigured account returns the backend default of one Routine step on the birthday at 10:00, no emergency escalation, and the account's completion-grace default.
The first valid policy PATCH persists the complete normalized policy; a supplied steps array replaces the array under merge-patch semantics.
Reject null or empty steps and caller changes to revision.
Birthdays always require completion and allow skip and snooze.

## Lifecycle and temporal edge cases

An annual occasion starts when its durable notification and policy snapshot are first created, even if quiet hours defer the actual push.
Before that boundary, changes to birthday policy, person date, or owner timezone recompute scheduling.
After that boundary, the occasion retains its date, timezone, content, and policy snapshot.
Its logical identity is `(reminder_id, birthday_year)` even if the birthday date is subsequently edited.
Do not create a second occasion for the same reminder/year after date edits, completion, skip, or cancellation.
Newly created or resumed birthdays on or before the occasion date may start that year's occasion if a step is already due, applying the recovery rule.
After the occasion date, schedule next year and do not generate years of retrospective history.
Do not schedule an occasion before the supplied birth year.
Timezone changes leave one-off UTC due times unchanged and recalculate only unstarted birthday occasions.

Pause prevents new occurrences, matching Automation pause; an existing actionable occurrence keeps its snapshot and continues.
Resume recomputes unstarted work using the recovery rules and never reopens a terminal occurrence.
Skip and cancel terminate the current annual occasion only; the birthday definition remains scheduled for next year.
Acknowledgement follows Automation completion-required behavior: cancel the current provider cycle and allow a completion-grace replay if still incomplete.
An acknowledgement-induced grace replay, like an explicit snooze, replays the current urgency and does not consume another configured escalation step.
Suppress configured steps through that grace time and then resume only future steps.
Use the existing quiet-hour rules for acknowledgement replays; only explicit snooze and Emergency receive the existing bypasses.

Automatic birthday scheduling and provider retries stop at the exclusive start of the next local day after the birthday.
This is an automatic-delivery cutoff, not a terminal notification deadline; unfinished occurrences remain actionable.
Explicit snooze can request a later replay after that cutoff, following existing actionable-notification behavior, but never reactivates expired automatic steps.
Each year's unfinished occurrence is independent; an old unfinished occurrence does not suppress the next year's birthday.
One-off explicit notification deadlines retain their existing semantics and may prevent a late recovery delivery.
No new fixed deadline is added implicitly to a one-off reminder.

Global pause follows Automation behavior: Routine/Important occurrences due during a pause are suppressed, Emergency can bypass, and resume does not resurrect suppressed work.
Do not treat global pause as an outage catch-up.
Clearing delivery credentials must also require all active future reminder definitions to be paused, and must cancel outstanding reminder deliveries using the existing owner lifecycle.

Deleting a reminder atomically disables future scheduling and cancels unresolved notifications and local queued deliveries before removal.
Cancel active provider receipts using the established provider lifecycle; if cancellation fails, retain recoverable state and return a safe retryable error rather than deleting the only receipt reference.
Already delivered notifications remain in history, with `reminder_id` absent after deletion and content preserved in their snapshot.
History remains owner-scoped and response links reflect the resulting terminal state.

## Persistence and concurrency details

Use `notification_rules`, `notification_policies`, feature tables `automations`, `one_off_reminders`, and `birthdays`, plus reminder-create idempotency records.
Rule fields include `id`, `user_id`, `feature_kind`, `state`, `policy_id`, `next_due_at`, `revision`, `created_at`, and `updated_at`.
Use rule IDs as feature/public IDs; backfill existing Automation rules with their exact current IDs.
Feature tables reference their rule with a unique primary/foreign key and own only their domain data as the final runtime model.
Rule creation, policy association, and exactly one matching feature record commit in one transaction.
Service validation and repository joins enforce the kind/feature relationship; test cross-kind IDs and missing or mismatched feature records explicitly.
Owner-scoped composite references or equivalent SQL constraints prevent cross-owner policy and rule associations.
Index active due rules by state, next due time, and ID; index owner/kind listing and feature name lookup for the public collection queries.

Policy fields include `id`, `user_id`, timing strategy, a versioned validated configuration document, revision, and timestamps.
Support only the two concrete timing strategies required here: existing interval/count escalation and calendar-relative alert steps.
Keep common response/delivery controls distinct from strategy-specific fields in code and validation.
Each Automation and one-off rule owns an independent policy; duplicating an Automation copies its policy rather than linking future edits.
The account settings record holds one nullable birthday-policy reference, and every birthday rule for that owner uses that policy.
Materialize the default birthday policy on the first policy mutation or birthday creation; GET remains read-only and returns the same default if no record exists.
Prevent concurrent first-use requests from creating divergent shared policies with an atomic owner-settings update.
There is no separate `birthday_policies` table duplicating the common policy data and no public arbitrary-policy CRUD API.

Notifications gain a nullable `rule_id` association with delete behavior preserving reminder history.
Retain the existing `automation_id` database association for the verified legacy Automation cascade/API contract; require it to agree with `rule_id` for Automation-origin records.
This compatibility requirement is specific to existing Automations and must not be copied for future features.
Project public `reminder_id` from rule provenance; preserve notification origin and content after the reminder's rule is deleted.
Store annual occurrence identity, consumed step positions, immutable resolved step instants, and automatic-delivery cutoff in a cohesive versioned notification scheduling document or equivalent dedicated occurrence record.
Choose the representation after tracing existing notification document validation; do not overload a fixed-interval policy with misleading calendar values.
Enforce uniqueness for one one-off occurrence per reminder and one birthday occurrence per reminder/year.
Separate direct-API, Automation, and reminder idempotency indexes by origin and association.
Preserve ownership when associating notification and reminder IDs, through scoped SQL and an appropriate database constraint where supported.

Lock or compare revisions when policy edits, timezone edits, definition edits, scheduling, and deletion compete.
Do not let a stale scheduler snapshot overwrite a newly computed due pointer or resurrect paused/deleted work.
Claim each delivery cycle and step transition conditionally using the existing repository transaction/lease patterns.
Cancel or supersede still-pending retries for an earlier step before a later step replaces it; retain attempt history and cancel active receipts.
Network calls remain outside database transactions, with durable state retaining the information required to retry cancellation.
The common scheduler selects due rules in bounded per-kind batches and invokes feature adapters, so one kind's backlog cannot starve other kinds.
Preserve existing Automation tick cadence and independently process owner-specific delivery configuration failures.

## Migration and compatibility gate

Append paired SQLite/PostgreSQL expansion migrations after the latest retained version, rechecking numbering at execution admission.
Backfill one rule and private interval policy for every Automation without changing its public ID, state, due time, content, timestamps, schedule, or resolved delivery policy.
Backfill `rule_id` on existing Automation notifications; leave direct-API notifications without rules.
Do not rebuild existing policy snapshots from current definitions, change occurrence keys, or recreate notifications, receipts, attempts, or capabilities.
Upgrade fixtures include active/paused/ended Automations, one-time schedules, early-completed notifications, snoozed and exhausted actionable notifications, active Emergency receipts, and direct-API idempotency records.
Every added migration has an upgrade test from its immediately preceding version.

After backfill, runtime Automation reads join feature data with shared rule/policy state, and runtime writes update the common source of truth transactionally.
Update every Automation list/filter/sort, dashboard count, worker query, credential-clearing check, timezone recomputation, and complete-next compare-and-update operation to that source.
Old Automation state/policy/cursor columns may remain inert for the existing expand/backfill/switch/contract deployment policy; no application dual-write layer or fallback reads remain.
Document retained columns explicitly as transitional migration compatibility, with removal deferred to a later release under repository policy.
Do not deploy old and new scheduler binaries concurrently across this switch; document stopping old instances before running the new migration/startup sequence.
This is a documented future deployment procedure, not authorization to perform deployment during execution.
After new runtime writes occur, old binaries cannot safely resume from stale legacy columns; rollback requires a forward fix or a tested pre-upgrade backup restoration with its data-loss implications documented.

Automation deletion preserves its existing historical-cascade semantics; reminder deletion preserves its history as specified above.
Implement these policies explicitly in the feature service while shared cancellation code handles provider work.
Remove unreferenced private policies when their rule is deleted; retain the shared birthday policy for the account.
Account deletion removes feature records, rules, policies, idempotency data, and notifications through the owner lifecycle.
No retained history or rule may point to another owner's data.

## Security and operational requirements

Retain session CSRF protections, API-key availability checks, owner SQL scoping, and capability-token isolation.
Retain existing global request limits and request-size bounds.
Add a shared reminder-management write budget of 120 requests per 15 minutes per owner using the existing limiter infrastructure, returning the existing `429` Problem Details.
Include reminder CRUD writes and birthday-policy updates in this budget; creating, testing, and triggering notifications has no budget of its own.
Document the existing in-process limiter's restart and multi-instance limitations rather than introducing a distributed limiter for this feature.
Never log names, birthdays, reminder text, credentials, tokens, or arbitrary client references.
Log bounded scheduler counts, lag, internal IDs when required, and safe operation/error codes.
Ensure one owner's missing delivery configuration cannot starve other owners' reminders.
Integrate reminder activation and credential clearing with the existing delivery-availability rules.
Account deletion must also remove reminder state and cancel outstanding provider retries through the existing lifecycle.

Use existing process topology, database, deployment configuration, health checks, backup procedures, and shutdown behavior.
No new queue, service, cron platform, environment secret, or external integration is proposed.
Document reminder lag/recovery and include new tables in restore checks.
Roll back application code only when the prior binary is compatible with the expanded schema and any new notification data; otherwise document a forward fix or restoration into an isolated database.
Do not prescribe destructive down migrations as an operational rollback.

## Verification and proposed phases

Runtime verification was completed during execution on 2026-09-19.
The final `make verify` release gate and `git diff --check` passed.
PostgreSQL migration syntax validation passed, while database-backed PostgreSQL compatibility tests skipped because `GOBOILERPLATE_POSTGRES_TEST_DSN` was not configured.

1. Shared foundation and Automation migration: add common rules/policies, feature adapters, forward backfill migrations, and joined Automation persistence; move existing Automation execution onto the common orchestration path.
   Gate: migration upgrades preserve representative data and all existing Automation behavior, including IDs, API shapes, list ordering, dashboard counts, early completion, duplication independence, manual triggers, overlap, quiet hours, snooze, Emergency receipts, and deletion semantics.
   Test owner isolation, policy association integrity, and conditional occurrence creation on real migrations.
   Recovery follows the documented no-mixed-binary migration procedure; do not remove retained schema columns in this release.
2. Reminder management API: implement one-off and birthday feature records, creation, replay, reads, pagination, edits, lifecycle controls, and deletion over shared rules.
   Gate: HTTP-level tests prove authentication, independent scopes, CSRF, normalization, forbidden-field rejection, replay conflicts, shared birthday policy updates, and durable effects.
3. One-off vertical slice: schedule one-off rules through the common engine and existing interval policy strategy, with the agreed recovery, response, credential, and history behavior.
   Gate: routed HTTP-to-database-to-worker-to-fake-provider tests prove due delivery, recovery after restart, atomic deduplication, completion, snooze, deletion/history, and no entries in Automation collections.
4. Birthday vertical slice: implement calendar-step policy evaluation and annual feature scheduling on the shared engine.
   Gate: fake-clock and fake-provider tests prove the user's three-step birthday example, quiet-hour delays, year-boundary advance alerts, annual dates, DST, leap-day behavior, concurrency, retries, downtime, shared policy snapshots, cancellation of remaining steps on early completion, and credential/account lifecycle behavior.
5. Contracts and verification: finalize Swagger annotations, both generated OpenAPI surfaces, Bruno requests, product API docs, and operator runbooks.
   Gate: `make verify` and `git diff --check` pass, generated diffs are reviewed, and the reference frontend remains unchanged.

Each API-changing phase updates its generated contracts and Bruno requests as part of its own gate; phase 5 audits the whole result rather than deferring contract correctness.
Each later phase reruns affected Automation regression tests to demonstrate the shared foundation does not leak new feature behavior into Automations.

Use the smallest test tier that catches each named failure mode.
A routed HTTP -> service -> real migrated database -> worker -> fake provider -> response-action scenario must prove the primary API workflow.
Add regression coverage that reminders leave Automation listings and counts unchanged.
Use no live Pushover, Resend, OAuth, or production services in automated verification.
PostgreSQL compatibility tests use `GOBOILERPLATE_POSTGRES_TEST_DSN` and skip cleanly when absent; record whether they actually ran.
Optional real-device delivery checks require explicit user initiation and are not a hidden execution dependency.

## Proposed definition of done

1. Authorized callers can manage the agreed reminder types independently of Automations through documented API contracts.
2. Retry-safe creation and scheduling produce one durable occurrence per logical occasion under concurrent execution and restart.
3. Shared configurable birthday steps, agreed recovery behavior, and lifecycle rules are observable through notification delivery and existing response actions.
4. Existing Automation, direct-notification, session, API-key, and capability behavior remains valid.
5. Permanent migrations preserve existing data across supported databases and document rollback constraints.
6. Generated contracts, Bruno, API documentation, operational documentation, and required verification agree with the implementation.
7. Automations, one-off reminders, and birthdays all use shared rules, policies, occurrence orchestration, and delivery execution, without independent duplicate scheduling engines or mutable shadow state.

Traceability: item 1 maps to phases 2-4; items 2-3 to phases 1, 3, and 4; items 4-5 to phase 1 and subsequent regression gates; item 6 to phase 5 and per-phase contract updates; item 7 to phases 1-4.
The review traced each definition-of-done item to these gates and checked creation, duplicate requests, owner denial, policy edits, quiet hours, recovery, snooze, completion, deletion, and restart paths.
Phase 2 must cover replay after due time/settings changes/deletion, policy array replacement, rate limits, unknown fields, and other-owner identifiers.
Phases 3-4 must cover concurrent policy/timezone updates against scheduling, partial cancellation failure, overdue recovery without escalation-by-time, and cross-feature isolation.
Phase 4 additionally covers snooze across a step, old unresolved annual occasions, and end-of-day cutoff without terminal completion.
Phase 5 includes reference-frontend response-page compatibility inspection without modifying frontend files.
The architecture audit verifies that public Automation queries join only Automation features, every policy/rule association is owner-scoped, duplication copies private policies, birthday policy sharing is explicit, and source deletion preserves the correct feature-specific history semantics.
No credential-dependent acceptance is required for the automated definition of done.
The inherited live-device smoke remains optional and requires explicit initiation.

Documentation surfaces are `content/docs/api/`, `content/docs/notifications-and-responses.md`, `docs/operations.md`, `bruno/`, and the four generated `docs/*swagger.{json,yaml}` files.
Update the repository guidance where new reminder entry points belong, without changing unrelated custom rules.
During execution, use `go test ./internal/service ./internal/repository ./internal/handler ./internal/routes` for targeted iteration and `make verify` as the final mandatory gate.
Use `make docs` when regenerating contracts, then review the generated diff.
Report optional PostgreSQL skips and any environment-blocked verification explicitly; these do not count as successful checks.
Planning itself changed documentation only; `git diff --check` was run, and runtime checks are deferred to execution admission.

## Exact `/goal` objective

This is the approved execution objective.

```text
/goal Use $enter-execution to implement the shared notification-rule and policy foundation, migrate existing Automations onto it, and deliver the dedicated one-off reminder and birthday API according to /Users/yash/Desktop/projects/Anchor/PRODUCT_PLAN.md in /Users/yash/Desktop/projects/Anchor, starting from the documented feature.init baseline after inspecting drift. Validate the execution admission gate before coding; if the plan is not execution-ready, report the failed gate and return to $enter-planning. Preserve user changes, existing Automation public contracts and behavior, SQLite/PostgreSQL support, and documented authentication boundaries. Leave Anchor-Frontend and other reference repositories unchanged. Complete every phase and verification requirement, using fake providers instead of live services. Do not push, release, deploy, or mutate production data. Keep secrets out of output. Make evidence-based reversible technical decisions and ask only for a blocking product choice, irrecoverable conflict, or new authority. Run make verify and git diff --check, review generated contracts, fix introduced failures, distinguish baseline failures and skipped checks, and report evidence for every definition-of-done item. Continue until all required outcomes and gates are verified; do not count documented unfinished work as completion.
```

## Planning exit gate

Passed on 2026-09-19.
The shared architecture, persistence, migration phases, verification gates, and traceability are reconciled, and the complete execution contract is approved.
Implementation completed on 2026-09-19 with all required automated gates passing.

## Implementation evidence

- `internal/model/anchor.go`: existing schedule, automation, notification, and delivery models.
- `internal/service/schedule.go`: local-time and DST resolution.
- `internal/service/delivery_policy.go` and `internal/service/delivery_policy_test.go`: scheduled Routine/Important quiet-hour deferral and Emergency bypass.
- `content/docs/automations.md`: documented explicit Snooze bypass and escalation safeguards.
- `internal/service/workers.go`: scheduler and durable delivery loops.
- `internal/service/anchor.go`: policy defaults, notification creation, credentials, and lifecycle actions.
- `internal/repository/anchor.go`: owner-scoped persistence and notification deduplication.
- `internal/db/migrations/{sqlite,postgres}/001_initial_schema.sql`: notification constraints and indexes.
- `internal/routes/routes.go`, `internal/middleware/anchor_rate_limit.go`: route authorization and action limits.
- `internal/model/api_key.go`: independent API-key actions.
- `docs/operations.md`, `Makefile`, `go.mod`: operational and verification foundations.
- `../Anchor-Frontend/src/components/anchor/notifications-view.tsx`: current origin presentation.
