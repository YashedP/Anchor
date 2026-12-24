package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/logger/logtext"
	"github.com/YashedP/Anchor/internal/metrics"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

// Traces and failure lines of the four loops (docs/operations.md, "What is
// traced"). A loop's tick is one job, and each rule, notification, delivery or
// receipt it works on is another, so a search for one id finds a small trace.
// Nothing here changes what a loop does: an error is returned as before, only
// marked as logged.

// The names of the jobs: trace roots, and the job.name label of job.runs.
const (
	jobScheduler      = "anchor.scheduler"
	jobSchedulerRule  = "anchor.scheduler.rule"
	jobSweeper        = "anchor.sweeper"
	jobSweeperItem    = "anchor.sweeper.notification"
	jobDelivery       = "anchor.delivery"
	jobReconciler     = "anchor.reconciler"
	jobReconcilerItem = "anchor.reconciler.receipt"
	workerScheduler   = "scheduler"
	workerDispatcher  = "dispatcher"
	workerSweeper     = "notification_sweeper"
	workerReconciler  = "receipt_reconciler"
	triggerTimer      = "timer"
	triggerCallback   = "callback"
	phasePrepare      = "prepare"
	phaseStoreResult  = "store result"
	phaseReconcile    = "reconcile receipts"
	receiptStepCancel = "cancel"
	receiptStepCheck  = "check"
	receiptStepExpire = "expire"
	decidedByAnchor   = "anchor_clock"
	decidedByPushover = "pushover"
	promptEscalation  = "escalation"
	promptCalendar    = "calendar_step"
	promptSnooze      = "snooze_replay"
	promptGrace       = "completion_grace_replay"
	noTimeLeft        = "none"
	// actionCompleteNext is what the owner did to a rule's next run, beside the
	// answers to a notification.
	actionCompleteNext = "complete_next"
	ruleKindAutomation = "automation"
)

// What one job may record. An ordinary item needs 10 to 32 statements and one or
// two calls; the limits only cut off one that has gone wrong.
const (
	tickSpanBudget          = 40
	itemSpanBudget          = 100
	itemClientSpanBudget    = 20
	itemClientSpanReserve   = 5
	sweepFailureLinesPerRun = 10
)

const (
	// repeatInterval spaces out the trace and line of an item that is in the
	// same trouble at every tick.
	repeatInterval = time.Hour
	// loopFailureInterval spaces out the line of a loop that cannot read its work.
	loopFailureInterval = time.Minute
	// maxRepeats is how many troubled items are told apart at once.
	maxRepeats = 1000
)

const (
	userIDKey             = attribute.Key("user.id")
	ruleIDKey             = attribute.Key("anchor.rule_id")
	ruleKindKey           = attribute.Key("anchor.rule_kind")
	originKey             = attribute.Key("anchor.origin")
	reasonKey             = attribute.Key("anchor.reason")
	triggerKey            = attribute.Key("anchor.trigger")
	requestTraceIDKey     = attribute.Key("anchor.request_trace_id")
	tickTraceIDKey        = attribute.Key("anchor.tick_trace_id")
	dueAtKey              = attribute.Key("anchor.due_at")
	lagSecondsKey         = attribute.Key("anchor.lag_seconds")
	nextDueAtKey          = attribute.Key("anchor.next_due_at")
	nextPromptAtKey       = attribute.Key("anchor.next_prompt_at")
	promptNumberKey       = attribute.Key("anchor.prompt.number")
	promptKindKey         = attribute.Key("anchor.prompt.kind")
	promptsAgainKey       = attribute.Key("anchor.prompt.again")
	notificationStateKey  = attribute.Key("anchor.notification.state")
	notificationReplayKey = attribute.Key("anchor.notification.replay")
	actionKey             = attribute.Key("anchor.action")
	claimOrderKey         = attribute.Key("anchor.delivery.claim_order")
	attemptLagKey         = attribute.Key("anchor.delivery.attempt_lag_seconds")
	nextAttemptAtKey      = attribute.Key("anchor.delivery.next_attempt_at")
	retryRuleKey          = attribute.Key("anchor.delivery.retry_rule")
	retryClippedKey       = attribute.Key("anchor.delivery.retry_clipped")
	callbackRefusedKey    = attribute.Key("anchor.callback.refused_reason")
	linkRefusedKey        = attribute.Key("anchor.response_link.refused_reason")
)

// Outcomes of the scheduler's, sweeper's and reconciler's items. A delivery's
// are in delivery_telemetry.go, because they are metric labels too.
const (
	outcomeCreated          = "created"
	outcomeReplayed         = "replayed"
	outcomeSuppressed       = "suppressed"
	outcomeMissedLate       = "missed_late"
	outcomeOccurrencePassed = "occurrence_passed"
	outcomeNothingToSend    = "nothing_to_send"
	outcomeConflict         = "conflict"
	outcomeHeld             = "held"
	outcomeQueued           = "queued"
	outcomeDeferred         = "deferred"
	outcomeMissed           = "missed"
	outcomePromptsEnded     = "prompts_ended"
	outcomeStepExpired      = "step_expired"
	outcomeNotDue           = "not_due"
	outcomeAlreadyAccepted  = "already_accepted"
	outcomeAcknowledged     = "acknowledged"
	outcomeExpired          = "receipt_expired"
	outcomeCanceled         = "canceled"
	outcomeReceiptNotFound  = "receipt_not_found"
	outcomeUnchanged        = "unchanged"
)

// Why something due was not sent, or ended.
const (
	reasonNoIntegration      = "no_integration"
	reasonUnhealthy          = "connection_unhealthy"
	reasonCredentials        = "credentials_unreadable"
	reasonProviderTemporary  = "provider_temporary"
	reasonNotificationEnded  = "notification_ended"
	reasonAlreadyAccepted    = "already_accepted"
	reasonDeadlinePassed     = "deadline_passed"
	reasonNoAllowedTime      = "no_allowed_time"
	reasonRecoveryWindowOver = "recovery_window_over"
	reasonPastCatchUpGrace   = "past_catch_up_grace"
	reasonOccurrenceCutoff   = "cutoff_passed"
	reasonGlobalPause        = "global_pause"
	reasonMaximumPromptsUsed = "maximum_prompts_used"
	reasonRefusedByProvider  = "refused_by_pushover"
)

// work is one running job, found through its context. An attribute noted deep
// inside a phase still goes on the root, where searches look.
type work struct {
	job  *telemetry.Job
	span trace.Span
	// quiet says that the run left no trace: nothing changed, or only what an
	// earlier trace already said.
	quiet bool
}

type workKey struct{}

// runWork runs one tick or item as a job and reports whether it was quiet. An
// item's trace is its own, and names the trace of the tick it ran in.
func runWork(
	ctx context.Context,
	name string,
	attributes []attribute.KeyValue,
	fn func(ctx context.Context) error,
	options ...telemetry.JobOption,
) (bool, error) {
	options = append(options, decision.PerJob("job"))
	current := &work{}
	tick, _ := ctx.Value(workKey{}).(*work)
	err := telemetry.RunJob(ctx, name, func(ctx context.Context, job *telemetry.Job) error {
		current.job, current.span = job, trace.SpanFromContext(ctx)
		job.SetAttributes(attributes...)
		job.SetAttributes(tickAttributes(tick)...)

		return fn(context.WithValue(ctx, workKey{}, current))
	}, options...)

	return current.quiet && err == nil, err //nolint:wrapcheck // The run's own error.
}

// tickAttributes name the trace of the tick an item was worked on in. tick is nil
// for a job that is no item.
func tickAttributes(tick *work) []attribute.KeyValue {
	if tick == nil || !tick.span.SpanContext().HasTraceID() {
		return nil
	}

	return []attribute.KeyValue{tickTraceIDKey.String(tick.span.SpanContext().TraceID().String())}
}

func itemOptions() []telemetry.JobOption {
	return []telemetry.JobOption{
		telemetry.WithJobSpanBudget(itemSpanBudget),
		telemetry.WithJobClientSpanBudget(itemClientSpanBudget, itemClientSpanReserve),
	}
}

// noteWork puts facts on the root span of the job, or on the request's span when
// a request is doing the work.
func noteWork(ctx context.Context, attributes ...attribute.KeyValue) {
	if current, ok := ctx.Value(workKey{}).(*work); ok {
		current.span.SetAttributes(attributes...)

		return
	}

	trace.SpanFromContext(ctx).SetAttributes(attributes...)
}

// failWork marks the root of the trace failed although no error is returned: the
// work ended badly in a way the loop handles. The reason is in attributes.
func failWork(ctx context.Context) {
	if current, ok := ctx.Value(workKey{}).(*work); ok {
		current.span.SetStatus(codes.Error, "")
	}
}

// noteState puts a notification's state on the trace again after the work changed
// it. notificationAttributes and the delivery's preparation put the one before.
func noteState(ctx context.Context, updated *model.Notification) {
	if updated != nil {
		noteWork(ctx, notificationStateKey.String(string(updated.State)))
	}
}

func noteOutcome(ctx context.Context, outcome, reason string) {
	noteWork(ctx, deliveryOutcomeKey.String(outcome))

	if reason != "" {
		noteWork(ctx, reasonKey.String(reason))
	}
}

// quietWork drops the job's trace: there is nothing new in it.
func quietWork(ctx context.Context) {
	if current, ok := ctx.Value(workKey{}).(*work); ok {
		current.quiet = true
		current.job.Idle()
	}
}

// repeatGate limits what is written about an item that is in the same trouble at
// every tick: the first time, then once in an interval with a count. It lives in
// memory, so a restart says everything once more.
type repeatGate struct {
	mu    sync.Mutex
	items map[string]*repeatedItem
}

type repeatedItem struct {
	first, last time.Time
	// kinds spaces each kind of trouble by itself, so a new one is said at once
	// and two that take turns are not said at every tick. They come from
	// workErrorKind, whose words are few.
	kinds map[string]*repeatedKind
}

type repeatedKind struct {
	said   time.Time
	unsaid int
}

// allow reports whether to speak now about this kind of trouble, and how many
// times it did not since it last did.
func (g *repeatGate) allow(key, kind string, now time.Time, interval time.Duration) (int, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	item := g.items[key]
	if item == nil {
		if len(g.items) >= maxRepeats {
			g.prune(now)
		}

		if len(g.items) >= maxRepeats {
			// Too many to tell apart: the rest share one place.
			key = ""
			item = g.items[key]
		}
	}

	if item == nil {
		if g.items == nil {
			g.items = map[string]*repeatedItem{}
		}

		item = &repeatedItem{first: now, kinds: map[string]*repeatedKind{}}
		g.items[key] = item
	}

	item.last = now

	trouble := item.kinds[kind]
	if trouble == nil {
		item.kinds[kind] = &repeatedKind{said: now}

		return 0, true
	}

	if now.Sub(trouble.said) < interval {
		trouble.unsaid++

		return 0, false
	}

	unsaid := trouble.unsaid
	trouble.said, trouble.unsaid = now, 0

	return unsaid, true
}

// known reports an item that is in this kind of trouble already.
func (g *repeatGate) known(key, kind string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	item := g.items[key]

	return item != nil && item.kinds[kind] != nil
}

// clear forgets an item that is well again, and returns since when it was not.
func (g *repeatGate) clear(key string) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	item := g.items[key]
	if item == nil {
		return time.Time{}, false
	}

	delete(g.items, key)

	return item.first, true
}

// prune drops items nobody asked about for longer than any interval.
func (g *repeatGate) prune(now time.Time) {
	for key, item := range g.items {
		if now.Sub(item.last) > repeatInterval {
			delete(g.items, key)
		}
	}
}

// loggedError marks a failure whose line was written where its ids are known, so
// no caller writes a second one. It reads and unwraps as the error it holds.
type loggedError struct{ err error }

func (e *loggedError) Error() string { return e.err.Error() }
func (e *loggedError) Unwrap() error { return e.err }

// ErrorType is the error.type of a job that ends with this error.
func (e *loggedError) ErrorType() string { return workErrorKind(e.err) }

// FailureLogged reports whether the failure already has its line, with the ids
// of what failed.
func FailureLogged(err error) bool {
	var logged *loggedError

	return errors.As(err, &logged)
}

// workErrorKind is telemetry.ErrorKind with words for Anchor's own errors, whose
// Go type says nothing.
func workErrorKind(err error) string {
	if kind := pushover.FailureKind(err); kind != "" {
		return kind
	}

	for _, known := range []struct {
		err  error
		kind string
	}{
		{pushover.ErrInvalidCredentials, "invalid_credentials"},
		{pushover.ErrInvalidContent, "invalid_content"},
		{pushover.ErrMissingReceipt, "provider_missing_receipt"},
		{pushover.ErrRateLimited, "provider_rate_limited"},
		{pushover.ErrQuotaExhausted, "provider_quota_exhausted"},
		{pushover.ErrTemporary, "provider_temporary"},
		{repository.ErrNotificationConflict, "notification_conflict"},
		{repository.ErrNotificationNotFound, "notification_not_found"},
		{repository.ErrAutomationNotFound, "automation_not_found"},
		{repository.ErrReminderNotFound, "reminder_not_found"},
		{repository.ErrAnchorSettingsNotFound, "settings_not_found"},
		{repository.ErrIdempotencyConflict, "idempotency_conflict"},
		{ErrAnchorSettingsRequired, "settings_not_found"},
		{ErrDeliveryIntegrationRequired, reasonNoIntegration},
		{ErrAutomationInactive, "automation_inactive"},
		{ErrInvalidSchedule, "invalid_schedule"},
		{ErrInvalidAutomation, "invalid_automation"},
		{ErrInvalidReminder, "invalid_reminder"},
		{ErrCredentialCiphertextInvalid, "credential_ciphertext_invalid"},
		{model.ErrInvalidAnchorDocument, "invalid_document"},
	} {
		if errors.Is(err, known.err) {
			return known.kind
		}
	}

	return telemetry.ErrorKind(err)
}

// providerRefused reports an error of Pushover's making, which is a warning:
// the outside world misbehaved, not Anchor.
func providerRefused(err error) bool {
	for _, refusal := range []error{
		pushover.ErrInvalidCredentials, pushover.ErrInvalidContent, pushover.ErrMissingReceipt,
		pushover.ErrRateLimited, pushover.ErrQuotaExhausted, pushover.ErrTemporary,
	} {
		if errors.Is(err, refusal) {
			return true
		}
	}

	return false
}

func interrupted(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled)
}

// loopFailed writes the line of a loop that could not read its work, at most
// once a minute, and returns the error marked as logged.
func (w *Workers) loopFailed(ctx context.Context, worker string, err error) error {
	if interrupted(ctx) || FailureLogged(err) {
		return err
	}

	if repeats, ok := w.repeats.allow("loop:"+worker, "", w.clock.Now(), loopFailureInterval); ok {
		slog.ErrorContext(ctx, "Anchor worker iteration failed",
			"worker", worker, "repeats", repeats, "error_kind", workErrorKind(err), "error", logtext.Clean(err))
	}

	return &loggedError{err: err}
}

func (w *Workers) loopWorked(worker string) { w.repeats.clear("loop:" + worker) }

// itemFailed writes the line of one item that failed: the first time, then at
// most once an hour for each kind of error while it goes on failing. It returns the error marked as
// logged; the trace of the run has it every time.
func (w *Workers) itemFailed(ctx context.Context, worker, id string, err error, fields ...any) error {
	if FailureLogged(err) {
		return err
	}

	attributes := append([]any{"worker", worker}, fields...)

	if interrupted(ctx) {
		// The process is stopping, or the callback's sender went away.
		slog.InfoContext(ctx, "Anchor worker item interrupted", append(attributes, "error_kind", workErrorKind(err))...)

		return &loggedError{err: err}
	}

	repeats, ok := w.repeats.allow(worker+":"+id, workErrorKind(err), w.clock.Now(), repeatInterval)
	if !ok {
		return &loggedError{err: err}
	}

	attributes = append(attributes, "repeats", repeats, "error_kind", workErrorKind(err))
	if providerRefused(err) {
		slog.WarnContext(ctx, "Anchor worker item failed", append(attributes, "error", logtext.Error(err))...)
	} else {
		slog.ErrorContext(ctx, "Anchor worker item failed", append(attributes, "error", logtext.Clean(err))...)
	}

	return &loggedError{err: err}
}

// itemKnown reports whether the item's line for this kind of error is spaced
// already, so that writing it is not a new line.
func (w *Workers) itemKnown(worker, id string, err error) bool {
	return w.repeats.known(worker+":"+id, workErrorKind(err))
}

func (w *Workers) itemWorked(worker, id string) { w.repeats.clear(worker + ":" + id) }

// hold records that an item is due but has to wait. The first time it leaves a
// trace and a line, then once an hour: a delivery on a broken connection is
// taken up again every minute, for as long as it exists. note is counted each
// time, and has a line only the first, when message does not already say it.
func (w *Workers) hold(
	ctx context.Context,
	id, reason string,
	note decision.Note,
	message string,
	level slog.Level,
	fields ...any,
) {
	noteWork(ctx, reasonKey.String(reason))

	if interrupted(ctx) {
		return
	}

	repeats, ok := w.repeats.allow("held:"+id+":"+reason, "", w.clock.Now(), repeatInterval)
	if !ok {
		decision.Record(ctx, note.LoggedElsewhere())
		quietWork(ctx)

		return
	}

	if message != "" {
		slog.Log(ctx, level, message, append(fields, "reason", reason, "repeats", repeats)...)

		note = note.LoggedElsewhere()
	}

	decision.Record(ctx, note)
}

// released forgets why an item was held and returns since when it was.
func (w *Workers) released(id string) (time.Time, bool) {
	var (
		since time.Time
		held  bool
	)

	for _, reason := range []string{
		reasonNoIntegration, reasonUnhealthy, reasonCredentials, reasonProviderTemporary, outcomeNotDue, outcomeNothingToSend,
	} {
		if first, ok := w.repeats.clear("held:" + id + ":" + reason); ok && (!held || first.Before(since)) {
			since, held = first, true
		}
	}

	return since, held
}

// credentialTrouble says why an owner's Pushover credentials could not be used.
// One that cannot be read is Anchor's own fault, such as a wrong key.
func credentialTrouble(err error) (string, slog.Level) {
	if errors.Is(err, ErrDeliveryIntegrationRequired) {
		return reasonNoIntegration, slog.LevelWarn
	}

	return reasonCredentials, slog.LevelError
}

// credentialFields is the error of unreadable credentials for a line. Its text
// is left out, because it comes from decoding them.
func credentialFields(err error) []any {
	return []any{"error_kind", workErrorKind(err)}
}

// notificationFields are the ids a line about a notification has. Its title,
// message and rule's name never are: they are often about a person.
func notificationFields(notification *model.Notification) []any {
	fields := []any{
		"notification_id", notification.ID,
		"user_id", notification.UserID,
		"origin", notification.Origin,
	}
	if notification.RuleID != nil {
		fields = append(fields, "rule_id", *notification.RuleID)
	}

	if notification.AutomationID != nil {
		fields = append(fields, "automation_id", *notification.AutomationID)
	}

	return fields
}

func deliveryFields(notification *model.Notification, delivery *model.NotificationDelivery) []any {
	return append(notificationFields(notification), "delivery_id", delivery.ID, "cycle", delivery.Cycle)
}

func receiptFields(delivery *model.NotificationDelivery) []any {
	return []any{"notification_id", delivery.NotificationID, "delivery_id", delivery.ID, "user_id", delivery.UserID}
}

func notificationAttributes(notification *model.Notification) []attribute.KeyValue {
	attributes := []attribute.KeyValue{
		notificationIDKey.String(notification.ID),
		originKey.String(string(notification.Origin)),
		notificationStateKey.String(string(notification.State)),
		deliveryUrgencyKey.String(string(notification.CurrentUrgency)),
	}
	if notification.RuleID != nil {
		attributes = append(attributes, ruleIDKey.String(*notification.RuleID))
	}

	return attributes
}

// notificationCreated ties the creating request or scheduler run to the
// notification, whose id every later trace carries, and writes its first line.
// pausedUntil is the end of the owner's global pause, if there is one.
func notificationCreated(ctx context.Context, notification *model.Notification, pausedUntil *timestamp.Time) {
	metrics.NotificationCreated(ctx, string(notification.Origin), string(notification.State))
	noteWork(ctx, notificationAttributes(notification)...)

	fields := append(notificationFields(notification),
		"state", notification.State,
		"urgency", notification.CurrentUrgency,
		"response_requirement", notification.ResponseRequirement,
		"due_at", notification.DueAt.String(),
	)

	suppressed := notification.State == model.NotificationSuppressed
	if suppressed {
		noteWork(ctx, reasonKey.String(reasonGlobalPause))

		fields = append(fields, "reason", reasonGlobalPause, "paused_until", atOrNone(pausedUntil))

		decided(ctx, notification, decision.New(vocabulary.NotificationSuppressed, "global_pause",
			decision.Name("paused_until", atOrNone(pausedUntil))).LoggedElsewhere())
	}

	slog.InfoContext(ctx, "Anchor notification created", fields...)

	if suppressed {
		notificationEnded(ctx, notification, model.NotificationSuppressed, metrics.EndedGlobalPause)
	}
}

// completedEarly records that the owner completed an Automation's next run before
// it was due. That run is a notification created as completed, which is never sent,
// and the scheduler never sees it.
func completedEarly(ctx context.Context, notification *model.Notification, nextDueAt *timestamp.Time) {
	noteWork(ctx, nextDueAtKey.String(atOrNone(nextDueAt)))
	slog.InfoContext(ctx, "Anchor automation run completed early", append(notificationFields(notification),
		"due_at", notification.DueAt.String(),
		"next_due_at", atOrNone(nextDueAt),
	)...)
}

// notificationReplayed marks a request whose idempotency key was seen before:
// the old notification was returned and nothing is sent.
func notificationReplayed(ctx context.Context, notification *model.Notification) {
	recordReplay(ctx, notification, replayNote(notification))
}

// triggerReplayed is notificationReplayed for a trigger. The scheduler meets its own
// notification again only after a run that failed or was cut off, and then at every
// tick until one succeeds: the failure has its line, spaced, so this has none.
func triggerReplayed(ctx context.Context, notification *model.Notification, scheduled bool) {
	note := replayNote(notification)
	if scheduled {
		note = note.LoggedElsewhere()
	}

	recordReplay(ctx, notification, note)
}

func replayNote(notification *model.Notification) decision.Note {
	return decision.New(vocabulary.DuplicateIgnored, "idempotency_key_seen",
		decision.Name("state", string(notification.State)), decision.Time("created_at", notification.CreatedAt.Time))
}

func recordReplay(ctx context.Context, notification *model.Notification, note decision.Note) {
	noteWork(ctx, notificationAttributes(notification)...)
	noteWork(ctx, notificationReplayKey.Bool(true))
	decided(ctx, notification, note)
}

// acknowledged records that a notification which has to be completed was only
// acknowledged: it comes back after its completion grace, at graceEnds.
func acknowledged(ctx context.Context, updated *model.Notification, graceEnds timestamp.Time) {
	if updated.State != model.NotificationActive || updated.NextPromptAt == nil || !updated.NextPromptAt.Equal(graceEnds.Time) {
		return
	}

	decided(ctx, updated, decision.New(vocabulary.PromptDeferred, "completion_grace",
		decision.Time("until", graceEnds.Time)).LoggedElsewhere())
}

// notificationAnswered records the owner's answer, however it came in.
func notificationAnswered(ctx context.Context, before, after *model.Notification, action string) {
	noteState(ctx, after)

	// The row keeps its last value when a notification ends.
	next := noTimeLeft
	if !after.Terminal() {
		next = atOrNone(after.NextPromptAt)
	}

	slog.InfoContext(ctx, "Anchor notification answered", append(notificationFields(after),
		"action", action,
		"state", after.State,
		"already_ended", before.Terminal() || after.Unchanged,
		"next_prompt_at", next,
	)...)

	if !before.Terminal() && after.Terminal() {
		notificationEnded(ctx, after, after.State, metrics.EndedByOwner)
	}
}

// promptsAgain says whether Anchor prompts once more, at next, when nobody answers
// the prompt that was just queued. The row has a next time either way: at that
// time an inform notification has ended, and one that used all its prompts, or
// whose deadline has passed, is ended.
func promptsAgain(notification *model.Notification, promptNumber int, next *timestamp.Time) bool {
	switch {
	case next == nil, notification.ResponseRequirement == model.ResponseInform:
		return false
	case notification.DeadlineAt != nil && !next.Before(notification.DeadlineAt.Time):
		return false
	case notification.ScheduleState.State != nil:
		return true // next is a step of its calendar.
	default:
		return promptNumber < notification.MaximumPrompts
	}
}

func atOrNone(at *timestamp.Time) string {
	if at == nil {
		return noTimeLeft
	}

	return at.String()
}

func secondsSince(now timestamp.Time, since *timestamp.Time) int64 {
	if since == nil {
		return 0
	}

	return int64(max(0, now.Sub(since.Time)).Seconds())
}
