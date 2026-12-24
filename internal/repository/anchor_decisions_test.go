package repository_test

// What the loops and the requests that change notifications record as decisions.
// These tests replace the process-wide tracer provider and logger, so none of them
// runs in parallel.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/decision/decisiontest"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/timestamp"
)

// decide runs work once and returns what it decided, as the events on its spans
// have it: with the ids of what it was about. No fact may hold what no line may.
func (w *tracedWorkers) decide(work func(context.Context) error) (decision.Notes, error) {
	w.t.Helper()
	w.spans.Reset()

	// The span of a request, where a request is what decides.
	ctx, span := telemetry.Tracer().Start(context.Background(), "request")
	err := work(ctx)
	span.End()

	var events []sdktrace.Event
	for _, span := range w.spans.GetSpans() {
		events = append(events, span.Events...)
	}
	slices.SortStableFunc(events, func(a, b sdktrace.Event) int { return a.Time.Compare(b.Time) })

	notes := make(decision.Notes, 0, len(events))
	for _, event := range events {
		note := decision.Note{}
		for _, fact := range event.Attributes {
			switch text := fact.Value.String(); fact.Key {
			case "kind":
				note.Kind = decision.Kind(text)
			case "reason":
				note.Reason = decision.Reason(text)
			default:
				note.Facts = append(note.Facts, decision.Name(string(fact.Key), text))
				for _, bad := range []string{"@", "unusual", "/AZone"} {
					if strings.Contains(text, bad) {
						w.t.Errorf("%s holds %q", fact.Key, text)
					}
				}
			}
		}
		notes = append(notes, note)
	}
	assertNoSecrets(w.t, w.spans.GetSpans(), w.lines.String())

	return notes, err
}

// want runs work, which must succeed, and checks everything it decided, in order.
func (w *tracedWorkers) want(work func(context.Context) error, notes ...string) {
	w.t.Helper()

	got, err := w.decide(work)
	if err != nil {
		w.t.Fatalf("work error = %v", err)
	}
	decisiontest.Want(w.t, got, notes...)
}

// decisionLines counts the lines of one reason.
func (w *tracedWorkers) decisionLines(reason string) int {
	w.t.Helper()

	count := 0
	for _, line := range w.lines.With("decision") {
		if line["reason"] == reason {
			count++
		}
	}

	return count
}

// endedCounts starts to count, and returns how many notifications ended since then
// by "state reason".
func (w *tracedWorkers) endedCounts() func() map[string]int64 {
	w.t.Helper()

	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	w.t.Cleanup(func() { otel.SetMeterProvider(metricnoop.NewMeterProvider()) })

	return func() map[string]int64 {
		w.t.Helper()

		var collected metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &collected); err != nil {
			w.t.Fatal(err)
		}

		counts := map[string]int64{}
		for _, scope := range collected.ScopeMetrics {
			for _, found := range scope.Metrics {
				sum, ok := found.Data.(metricdata.Sum[int64])
				if !ok || found.Name != "anchor.notifications.ended" {
					continue
				}
				for _, point := range sum.DataPoints {
					state, _ := point.Attributes.Value("state")
					reason, _ := point.Attributes.Value("reason")
					counts[state.AsString()+" "+reason.AsString()] += point.Value
				}
			}
		}

		return counts
	}
}

func (w *tracedWorkers) exec(query string, args ...any) {
	w.t.Helper()
	mustExec(w.t, w.database, query, args...)
}

func (w *tracedWorkers) wait(duration time.Duration) { w.clock.now = w.clock.now.Add(duration) }

// createWith makes an API notification with more of a policy.
func (w *tracedWorkers) createWith(key string, change func(*service.DirectNotificationInput)) *model.Notification {
	w.t.Helper()

	response, urgency := model.ResponseComplete, model.UrgencyRoutine
	input := service.DirectNotificationInput{
		IdempotencyKey: key, Title: markerTitle, Message: markerMessage, InitialUrgency: &urgency, ResponseRequirement: &response,
	}
	change(&input)

	notification, _, err := w.anchor.CreateDirectNotification(context.Background(), tracedOwner, input)
	if err != nil {
		w.t.Fatalf("CreateDirectNotification() error = %v", err)
	}

	return notification
}

// sent makes an Emergency that Pushover has accepted, with an active receipt.
func (w *tracedWorkers) sent(key string) *model.Notification {
	w.t.Helper()

	notification := w.create(key, model.UrgencyEmergency)
	w.mustRun(w.workers.RunSweeper)
	w.mustRun(w.workers.RunDispatcher)

	return notification
}

func (w *tracedWorkers) settings(change func(*service.SettingsUpdate)) func(context.Context) error {
	return func(ctx context.Context) error {
		update := service.SettingsUpdate{HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00"}
		change(&update)

		_, err := w.anchor.UpdateSettings(ctx, tracedOwner, update)

		return err
	}
}

// Hypothesis: a notification another service sent is dropped by the global pause,
// the service is told 201, and nothing recorded says why, until when, or that
// turning the pause on ended the open ones.
func TestThePauseSaysWhatItSuppressed(t *testing.T) {
	traced := newTracedWorkers(t)
	open := traced.create("open", model.UrgencyRoutine)
	traced.create("emergency", model.UrgencyEmergency)

	until := timestamp.From(traced.clock.now.Add(time.Hour))
	pause := traced.settings(func(update *service.SettingsUpdate) { update.GlobalPauseUntil = &until })
	traced.want(pause, "notification_suppressed pause_started count=1 paused_until=2026-07-04T13:00:00Z first_notification_id="+open.ID)
	traced.want(pause) // Nothing is open any more, so saving again decides nothing.

	traced.want(func(ctx context.Context) error {
		response := model.ResponseInform
		_, _, err := traced.anchor.CreateDirectNotification(ctx, tracedOwner, service.DirectNotificationInput{
			IdempotencyKey: "paused", Title: markerTitle, Message: markerMessage, ResponseRequirement: &response,
		})

		return err
	}, "notification_suppressed global_pause origin=api user_id="+tracedOwner+" paused_until=2026-07-04T13:00:00Z")

	if lines := traced.lines.With("Anchor notification created"); lines[len(lines)-1]["paused_until"] != "2026-07-04T13:00:00Z" {
		t.Errorf("the line of a suppressed notification does not say until when: %v", lines[len(lines)-1])
	}
	if traced.decisionLines("global_pause") != 0 || traced.decisionLines("pause_started") != 1 {
		t.Errorf("one choice has two lines, or none:\n%s", traced.lines)
	}
}

// Hypothesis: the likeliest answer to "why was it late" is on no line, or does not
// say which rule moved the prompt, from and to which local time, and until when.
func TestADeferredPromptSaysUntilWhen(t *testing.T) {
	for reason, test := range map[string]struct{ quiet, hours, window string }{
		"quiet_hours":                     {"UPDATE anchor_settings SET quiet_enabled=TRUE, quiet_start='11:00', quiet_end='15:00'", "11:00-15:00", ""},
		"delivery_window":                 {"UPDATE anchor_settings SET quiet_enabled=FALSE", "", "15:00-20:00"},
		"quiet_hours_and_delivery_window": {"UPDATE anchor_settings SET quiet_enabled=TRUE, quiet_start='11:00', quiet_end='14:00'", "11:00-14:00", "15:00-20:00"},
	} {
		t.Run(reason, func(t *testing.T) {
			traced := newTracedWorkers(t)
			notification := traced.createWith("window", func(input *service.DirectNotificationInput) {
				if reason != "quiet_hours" {
					start, end := "15:00", "20:00"
					input.DeliveryWindowStart, input.DeliveryWindowEnd = &start, &end
				}
			})
			traced.exec(test.quiet)
			traced.want(traced.workers.RunSweeper,
				"prompt_deferred "+reason+" notification_id="+notification.ID+" until=2026-07-04T15:00:00Z urgency=routine origin=api"+
					" quiet_hours="+test.hours+" delivery_window="+test.window)
			traced.want(traced.workers.RunSweeper) // It is not due any more.

			if traced.decisionLines(reason) != 1 {
				t.Errorf("lines:\n%s", traced.lines)
			}
		})
	}
}

// Hypothesis: the rules that write "missed" cannot be told apart, which the
// database does not do.
func TestAMissedNotificationSaysWhichRule(t *testing.T) {
	hour := 3600
	deadline := func(input *service.DirectNotificationInput) { input.DeadlineSeconds = &hour }

	t.Run("deadline", func(t *testing.T) {
		traced := newTracedWorkers(t)
		traced.createWith("deadline", deadline)
		traced.mustRun(traced.workers.RunSweeper)
		traced.mustRun(traced.workers.RunDispatcher)
		traced.wait(time.Hour)
		traced.want(traced.workers.RunSweeper,
			"notification_missed deadline_passed deadline_at=2026-07-04T13:00:00Z prompts_sent=1 state_before=active")
	})

	t.Run("deadline in the queue", func(t *testing.T) {
		traced := newTracedWorkers(t)
		traced.createWith("queue", deadline)
		traced.mustRun(traced.workers.RunSweeper)
		traced.wait(time.Hour)
		traced.want(traced.workers.RunDispatcher, "notification_missed deadline_passed_in_queue queued_s=3600 prompts_sent=1")
	})

	t.Run("no allowed time", func(t *testing.T) {
		traced := newTracedWorkers(t)
		traced.createWith("quiet", deadline)
		traced.exec("UPDATE anchor_settings SET quiet_enabled=TRUE, quiet_start='11:00', quiet_end='15:00'")
		traced.want(traced.workers.RunSweeper,
			"notification_missed no_allowed_time quiet_hours=11:00-15:00 deadline_at=2026-07-04T13:00:00Z prompts_sent=0")
	})

	t.Run("too late, and replaced by the next run", func(t *testing.T) {
		traced := newTracedWorkers(t)
		rule := createScheduledAutomationFor(t, traced.anchor)
		traced.clock.now = time.Date(2026, 7, 5, 9, 0, 10, 0, time.UTC)
		traced.want(traced.workers.RunScheduler)

		traced.clock.now = time.Date(2026, 7, 6, 9, 10, 0, 0, time.UTC)
		notes, err := traced.decide(traced.workers.RunScheduler)
		if err != nil {
			t.Fatal(err)
		}
		decisiontest.Want(t, notes, "notification_missed superseded_by_next_run rule_id="+rule.ID+" state_before=queued",
			"notification_missed past_catch_up_grace late_s=600 grace_s=300 rule_id="+rule.ID)
		if notes[0].Fact("next_notification_id") == "" {
			t.Error("the notification that replaced it is not named")
		}
	})
}

// Hypothesis: an occurrence that was passed over, a rule that will not fire again,
// or one that never can leaves no record at all.
func TestTheSchedulerSaysWhatItPassedOver(t *testing.T) {
	traced := newTracedWorkers(t)
	reminder, _, err := traced.anchor.CreateReminder(context.Background(), tracedOwner, service.ReminderInput{
		IdempotencyKey: "one", Kind: model.ReminderKindBirthday, Name: markerName, Birthday: &model.BirthdayDate{Month: 7, Day: 5},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}
	traced.clock.now = time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	traced.want(traced.workers.RunScheduler,
		"prompt_skipped occurrence_cutoff_passed rule_id="+reminder.ID+" rule_kind=birthday due_at=2026-07-05T10:00:00Z cutoff_at=2026-07-06T00:00:00Z steps=1 next_due_at=2027-07-05T10:00:00Z")

	rule := createScheduledAutomationFor(t, traced.anchor)
	traced.exec("UPDATE automations SET schedule_spec=json_set(schedule_spec,'$.active_end','2026-07-09') WHERE id=$1", rule.ID)
	traced.clock.now = time.Date(2026, 7, 9, 9, 0, 0, 0, time.UTC)
	traced.want(traced.workers.RunScheduler, "gave_up schedule_ended rule_id="+rule.ID+" due_at=2026-07-09T09:00:00Z")
}

// Hypothesis: suspected fault 1 stays invisible: one rule that always fails ends
// every tick, and nothing says that others wait behind it.
func TestATickEndedByOneBadRuleSaysWhatWaits(t *testing.T) {
	traced := newTracedWorkers(t)
	bad, behind := createScheduledAutomationFor(t, traced.anchor), createScheduledAutomationFor(t, traced.anchor)
	traced.exec("UPDATE anchor_settings SET home_timezone='Not/AZone'")
	traced.exec("UPDATE notification_rules SET next_due_at='2026-07-04T11:58:00Z' WHERE id=$1", bad.ID)
	traced.exec("UPDATE notification_rules SET next_due_at='2026-07-04T11:59:00Z' WHERE id=$1", behind.ID)
	ended := traced.endedCounts()

	const hour = 121
	for range hour {
		notes, err := traced.decide(traced.workers.RunScheduler)
		if err == nil {
			t.Fatal("RunScheduler() hid the failure")
		}
		decisiontest.WantOne(t, notes, "delivery_held tick_ended_by_error rule_id="+bad.ID+" rules_left=1 reminders_not_read=true")
		traced.wait(30 * time.Second)
	}
	if lines := traced.decisionLines("tick_ended_by_error"); lines != 2 {
		t.Errorf("%d lines in an hour, want the first and the hourly one", lines)
	}

	// The rule's notification exists since the first tick and is marked Missed once,
	// when its grace is over. The ticks after that change nothing.
	if missed, all := traced.decisionLines("past_catch_up_grace"), len(traced.lines.With("decision")); missed != 1 || all != 3 {
		t.Errorf("%d lines of a missed notification and %d of decisions in an hour, want 1 and 3", missed, all)
	}
	if counts := ended(); len(counts) != 1 || counts["missed catch_up_grace"] != 1 {
		t.Errorf("one notification ended, counted as %v", counts)
	}

	tick := spanNamed(t, traced.spans.GetSpans(), "anchor.scheduler")
	if spanAttribute(tick, "job.decisions.delivery_held") != "1" || len(tick.Events) != 1 {
		t.Errorf("the tick's trace does not say it: %v %v", tick.Attributes, tick.Events)
	}
}

// Hypothesis: a caller's key that is the scheduler's own for an occurrence makes the
// rule fail at every tick, and each tick writes a line that names the notification.
func TestAKeyTheSchedulerCannotUseIsNotSaidAtEveryTick(t *testing.T) {
	traced := newTracedWorkers(t)
	rule := createScheduledAutomationFor(t, traced.anchor)
	traced.exec("UPDATE notification_rules SET next_due_at='2026-07-04T11:59:00Z' WHERE id=$1", rule.ID)

	trigger := func(isTest bool) func(context.Context) error {
		return func(ctx context.Context) error {
			_, _, err := traced.anchor.Trigger(ctx, tracedOwner, rule.ID, service.TriggerInput{
				IdempotencyKey: "schedule:2026-07-04T11:59:00Z", IsTest: isTest,
			})

			return err
		}
	}
	traced.want(trigger(false))

	for range 5 {
		notes, err := traced.decide(traced.workers.RunScheduler)
		if !errors.Is(err, repository.ErrIdempotencyConflict) {
			t.Fatalf("RunScheduler() error = %v", err)
		}
		decisiontest.WantOne(t, notes, "request_refused idempotency_key_reused rule_id="+rule.ID)
		traced.wait(30 * time.Second)
	}
	if lines := traced.decisionLines("idempotency_key_reused"); lines != 0 || len(traced.lines.With("Anchor worker item failed")) != 1 {
		t.Errorf("%d lines beside the rule's own:\n%s", lines, traced.lines)
	}

	// A caller is told apart by its own line, for both.
	if _, err := traced.decide(trigger(true)); !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf("Trigger() error = %v", err)
	}
	traced.want(trigger(false), "duplicate_ignored idempotency_key_seen rule_id="+rule.ID)
	if traced.decisionLines("idempotency_key_reused") != 1 || traced.decisionLines("idempotency_key_seen") != 1 {
		t.Errorf("a caller's repeat has no line:\n%s", traced.lines)
	}
}

// Hypothesis: a rule or a prompt that waits for credentials says so at every tick,
// or is not counted after its first line.
func TestAHeldRuleIsCountedAndSaidOnceAnHour(t *testing.T) {
	traced := newTracedWorkers(t)
	rule := createScheduledAutomationFor(t, traced.anchor)
	traced.exec("UPDATE notification_rules SET next_due_at='2026-07-04T11:59:00Z'")
	traced.exec("UPDATE delivery_integrations SET configuration_ciphertext=NULL")

	for range 5 {
		traced.want(traced.workers.RunScheduler, "delivery_held no_integration rule_id="+rule.ID+" user_id="+tracedOwner)
		traced.wait(30 * time.Second)
	}
	if traced.decisionLines("no_integration") != 0 || len(traced.lines.With("Anchor scheduled delivery deferred because no integration is configured")) != 1 {
		t.Errorf("lines:\n%s", traced.lines)
	}
}

// Hypothesis: a delivery that waits is not counted while its trace is quiet, so
// suspected fault 4, held deliveries using up the dispatcher's turns, cannot be
// seen.
func TestEveryTurnOfAHeldDeliveryIsCounted(t *testing.T) {
	traced := newTracedWorkers(t)
	traced.create("held", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)

	traced.exec("UPDATE delivery_integrations SET connection_health='unhealthy', connection_last_tested_at='2026-07-04T10:00:00Z'")
	for range 3 {
		traced.want(traced.workers.RunDispatcher, "delivery_held connection_unhealthy unhealthy_since=2026-07-04T10:00:00Z user_id="+tracedOwner)
		traced.wait(time.Minute)
	}

	traced.exec("UPDATE delivery_integrations SET connection_health='healthy', encryption_key_version=2")
	traced.want(traced.workers.RunDispatcher, "delivery_held credentials_unreadable")
	if len(traced.lines.With("decision")) != 0 {
		t.Errorf("a line of its own says it already:\n%s", traced.lines)
	}
}

// Hypothesis: what Pushover's answer was taken for, what set the retry, or that a
// delivery was given up is only in the words of a line.
func TestFailedSendsAreExplained(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("failures", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)
	about := " notification_id=" + notification.ID

	traced.pushover.answer(http.StatusInternalServerError, "{}")
	traced.want(traced.workers.RunDispatcher, "request_repeated backoff attempt=1 delay_s=5 clipped=false safe_error=provider_temporary")

	traced.wait(5 * time.Second)
	traced.pushover.retryAfter = "90"
	traced.pushover.answer(http.StatusTooManyRequests, "{}")
	traced.want(traced.workers.RunDispatcher, "answer_reclassified short_limit retry_after_s=90",
		"request_repeated retry_after attempt=2 delay_s=90 safe_error=provider_rate_limited")

	traced.wait(90 * time.Second)
	traced.pushover.answer(http.StatusOK, "<html>")
	traced.want(traced.workers.RunDispatcher, "answer_reclassified unreadable_answer http_status=200 operation=pushover.send",
		"request_repeated backoff attempt=3 safe_error=provider_temporary")

	traced.wait(2 * time.Minute)
	traced.pushover.answer(http.StatusBadRequest, `{"status":0,"errors":["`+markerMessage+`: user key is invalid"]}`)
	traced.want(traced.workers.RunDispatcher, "answer_reclassified read_as_bad_credentials matched=user http_status=400", "delivery_held credentials_refused attempt=4")
	if traced.decisionLines("read_as_bad_credentials") != 1 {
		t.Error("suspected fault 6, text that suspends an owner, has no line that names the word")
	}

	traced.exec("UPDATE delivery_integrations SET connection_health='healthy'")
	traced.wait(time.Minute)
	traced.pushover.answer(http.StatusBadRequest, `{"status":0,"errors":["message is too long"]}`)
	traced.want(traced.workers.RunDispatcher, "answer_reclassified read_as_bad_content", "gave_up content_refused attempt=5"+about)
}

// Hypothesis: the end of the recovery window does not say what kept failing.
func TestTheEndOfTheRecoveryWindowNamesTheLastError(t *testing.T) {
	traced := newTracedWorkers(t)
	traced.create("window", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)
	traced.pushover.answer(http.StatusInternalServerError, "{}")
	traced.mustRun(traced.workers.RunDispatcher)
	traced.wait(24 * time.Hour)
	traced.want(traced.workers.RunDispatcher, "gave_up recovery_window_over last_error=provider_temporary queued_s=86400")
	traced.lines.Expect("Anchor delivery recovery window exhausted", map[string]any{"last_error": "provider_temporary", "queued_seconds": 86400.0})
}

// Hypothesis: suspected fault 3, a receipt lost when the answer comes during the
// send, looks the same as a send that will be repeated.
func TestASendThatWasNotRecordedSaysWhatFollows(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("answered-in-flight", model.UrgencyEmergency)
	traced.mustRun(traced.workers.RunSweeper)
	traced.pushover.onSend = func() {
		if _, err := traced.anchor.Respond(context.Background(), tracedOwner, notification.ID, "acknowledge", nil, nil); err != nil {
			t.Errorf("Respond() error = %v", err)
		}
	}
	notes, err := traced.decide(traced.workers.RunDispatcher)
	if !errors.Is(err, repository.ErrNotificationConflict) {
		t.Fatalf("RunDispatcher() error = %v", err)
	}
	decisiontest.Want(t, notes, "followup_skipped answered_during_send receipt_lost=true error_kind=notification_conflict notification_id="+notification.ID)

	traced = newTracedWorkers(t)
	traced.create("not-saved", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)
	traced.pushover.onSend = func() { traced.exec("DROP TABLE notification_delivery_attempts") }
	notes, err = traced.decide(traced.workers.RunDispatcher)
	if err == nil {
		t.Fatal("RunDispatcher() hid the failure")
	}
	decisiontest.Want(t, notes, "request_repeated sent_not_recorded receipt_lost=true")
}

// Hypothesis: a message that arrived twice cannot be traced to a recovered lease
// or a missing receipt.
func TestASecondSendIsExplained(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("twice", model.UrgencyEmergency)
	traced.mustRun(traced.workers.RunSweeper)
	traced.exec("UPDATE notification_deliveries SET state='claimed', lease_owner='gone', lease_expires_at='2026-07-04T11:59:00Z'")
	traced.pushover.answer(http.StatusOK, `{"status":1,"request":"request-1"}`)
	traced.want(traced.workers.RunDispatcher, "request_repeated lease_recovered notification_id="+notification.ID,
		"answer_reclassified receipt_missing http_status=200", "request_repeated backoff attempt=1 safe_error=provider_missing_receipt")

	for range 3 {
		traced.wait(6 * time.Minute)
		traced.mustRun(traced.workers.RunDispatcher)
	}
	traced.wait(6 * time.Minute)
	traced.want(traced.workers.RunDispatcher, "answer_reclassified receipt_missing", "gave_up receipt_never_given attempt=5")
}

// Hypothesis: "I acknowledged it and it came back", and the end of the automatic
// prompts, are not explained.
func TestAcknowledgedAndUsedUpPromptsAreExplained(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.createWith("complete", func(input *service.DirectNotificationInput) {
		urgency := model.UrgencyEmergency
		input.InitialUrgency = &urgency
	})
	traced.mustRun(traced.workers.RunSweeper)
	traced.mustRun(traced.workers.RunDispatcher)

	traced.pushover.receipt = pushoverAcknowledged
	traced.want(traced.workers.RunReceiptReconciler, "prompt_deferred completion_grace until=2026-07-04T12:01:00Z notification_id="+notification.ID)
	traced.lines.Expect("Anchor emergency receipt acknowledged", map[string]any{"next_prompt_at": "2026-07-04T12:01:00Z"})

	traced.want(func(ctx context.Context) error {
		_, err := traced.anchor.Respond(ctx, tracedOwner, notification.ID, "acknowledge", nil, nil)

		return err
	}, "prompt_deferred completion_grace until=2026-07-04T12:01:00Z")

	traced = newTracedWorkers(t)
	last := traced.sent("last")
	traced.exec("UPDATE notifications SET prompt_count=policy_snapshot->>'maximum_prompts'")
	traced.pushover.receipt = `{"status":1,"expired":1}`
	traced.exec("UPDATE notifications SET next_prompt_at='2026-07-04T12:00:00Z'")
	traced.want(traced.workers.RunReceiptReconciler, "gave_up last_receipt_expired notification_id="+last.ID)

	traced = newTracedWorkers(t)
	used := traced.create("used", model.UrgencyRoutine)
	traced.exec("UPDATE notifications SET state='active', prompt_count=100")
	traced.want(traced.workers.RunSweeper, "gave_up maximum_prompts_used prompts_sent=100 notification_id="+used.ID)
}

// Hypothesis: suspected fault 2 stays invisible: one refused receipt ends every
// pass, and other owners' answers are not read.
func TestAPassEndedByOneBadReceiptSaysWhatWaits(t *testing.T) {
	traced := newTracedWorkers(t)
	traced.sent("first")
	traced.sent("second")
	traced.pushover.receipt = `{"status":0}`

	const hour = 121
	for range hour {
		notes, err := traced.decide(traced.workers.RunReceiptReconciler)
		if !errors.Is(err, pushover.ErrInvalidContent) {
			t.Fatalf("RunReceiptReconciler() error = %v", err)
		}
		decisiontest.Want(t, notes, "answer_reclassified refused_without_reason http_status=200",
			"followup_skipped pass_ended_by_error step=check error_kind=invalid_content receipts_left_in_step=1 active_receipts_not_read=false")
		traced.wait(10 * time.Second)
	}
	if lines := traced.decisionLines("pass_ended_by_error"); lines != 1 {
		t.Errorf("%d lines in twenty minutes, want one", lines)
	}
}

// Hypothesis: a phone that goes on ringing after the answer, or an answer that was
// not read, does not say why.
func TestReceiptsThatWaitAreExplained(t *testing.T) {
	traced := newTracedWorkers(t)
	first := traced.sent("first")
	traced.wait(time.Second)
	traced.sent("second")

	traced.pushover.receipt = "no answer"
	traced.pushover.answer(http.StatusBadGateway, "{}")
	traced.want(func(ctx context.Context) error {
		_, err := traced.anchor.Respond(ctx, tracedOwner, first.ID, "acknowledge", nil, nil)

		return err
	})
	traced.pushover.receipt = `{"status":1}`
	traced.want(traced.workers.RunReceiptReconciler, "followup_skipped pushover_unavailable step=cancel notification_id="+first.ID)

	traced.exec("UPDATE delivery_integrations SET encryption_key_version=2")
	traced.want(traced.workers.RunReceiptReconciler, "followup_skipped receipt_credentials_unreadable step=cancel", "followup_skipped receipt_credentials_unreadable step=check")
	traced.exec("UPDATE delivery_integrations SET encryption_key_version=1, configuration_ciphertext=NULL")
	traced.want(traced.workers.RunReceiptReconciler, "followup_skipped receipt_credentials_missing step=cancel", "followup_skipped receipt_credentials_missing step=check")

	// Nobody can ask Pushover, so Anchor's clock closes the receipt.
	traced.wait(31 * time.Minute)
	traced.want(traced.workers.RunReceiptReconciler, "followup_skipped receipt_credentials_missing step=cancel", "followup_skipped closed_by_own_clock expired_at=2026-07-04T12:30:01Z")
}

// Hypothesis: receipts an answer pushed to the next pass, or a cancel that failed,
// are not counted.
func TestAnAnswerCancelsAndEndsThePass(t *testing.T) {
	traced := newTracedWorkers(t)
	first := traced.sent("first")
	traced.wait(time.Second)
	traced.sent("second")
	traced.exec("UPDATE notification_deliveries SET updated_at='2026-07-04T11:00:00Z' WHERE notification_id=$1", first.ID)
	// A second open receipt of the same notification, which its answer cancels.
	traced.exec(`INSERT INTO notification_deliveries (id,public_id,notification_id,user_id,integration_id,cycle,provider,provider_options,
		provider_state,state,next_attempt_at,provider_receipt,accepted_at,expires_at,created_at,updated_at)
		SELECT 'older','older',notification_id,user_id,integration_id,99,provider,provider_options,provider_state,'accepted',next_attempt_at,
		'`+markerReceipt+`',accepted_at,expires_at,created_at,'2026-07-04T12:00:00Z' FROM notification_deliveries WHERE notification_id=$1`, first.ID)

	traced.pushover.receipt = pushoverAcknowledged
	traced.pushover.answer(http.StatusBadGateway, "{}")
	traced.want(traced.workers.RunReceiptReconciler, "followup_skipped cancel_failed count=1 error_kind=provider_temporary",
		"followup_skipped pass_ended_after_answer count=2")
	if traced.decisionLines("pass_ended_after_answer") != 0 {
		t.Error("a routine choice wrote a line")
	}

	traced.pushover.answer(http.StatusNotFound, `{"status":0}`)
	notes, err := traced.decide(traced.workers.RunReceiptReconciler)
	if err != nil {
		t.Fatal(err)
	}
	decisiontest.WantOne(t, notes, "answer_reclassified cancel_not_found http_status=404 delivery_id=older")
}

// Hypothesis: calendar steps that pass without a send are only in a JSON column.
func TestCalendarStepsThatPassAreExplained(t *testing.T) {
	calendar := func(t *testing.T) (*tracedWorkers, *model.Notification) {
		t.Helper()
		traced := newTracedWorkers(t)
		if _, err := traced.anchor.UpdateBirthdayPolicy(context.Background(), tracedOwner, model.BirthdayPolicyResource{
			CompletionGraceSeconds: 60, Steps: []model.BirthdayAlertStep{
				{DayOffset: -1, LocalTime: "09:00", Urgency: model.UrgencyRoutine},
				{DayOffset: 0, LocalTime: "09:00", Urgency: model.UrgencyRoutine},
				{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := traced.anchor.CreateReminder(context.Background(), tracedOwner, service.ReminderInput{
			IdempotencyKey: "one", Kind: model.ReminderKindBirthday, Name: markerName, Birthday: &model.BirthdayDate{Month: 7, Day: 10},
		}); err != nil {
			t.Fatal(err)
		}
		traced.clock.now = time.Date(2026, 7, 9, 9, 0, 0, 0, time.UTC)
		traced.mustRun(traced.workers.RunScheduler)

		notification := &model.Notification{}
		if err := traced.database.GetContext(context.Background(), &notification.ID, "SELECT id FROM notifications"); err != nil {
			t.Fatal(err)
		}

		return traced, notification
	}

	traced, notification := calendar(t)
	traced.clock.now = time.Date(2026, 7, 10, 10, 30, 0, 0, time.UTC)
	traced.want(traced.workers.RunSweeper, "prompt_skipped later_steps_folded count=2 step=0 notification_id="+notification.ID)

	traced, _ = calendar(t)
	traced.clock.now = time.Date(2026, 7, 11, 0, 0, 0, 0, time.UTC)
	traced.want(traced.workers.RunSweeper, "prompt_skipped steps_cutoff_passed steps_expired=3 cutoff_at=2026-07-11T00:00:00Z")

	traced, _ = calendar(t)
	traced.exec("UPDATE anchor_settings SET quiet_enabled=TRUE, quiet_start='08:00', quiet_end='07:59'")
	traced.clock.now = time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	traced.exec("UPDATE anchor_settings SET quiet_start='11:00', quiet_end='05:00'")
	traced.want(traced.workers.RunSweeper, "prompt_skipped step_has_no_allowed_time step=0 quiet_hours=11:00-05:00 urgency=routine")
}

// Hypothesis: a request that changes many rules or ends notifications does not say
// how many.
func TestOwnersChangesSayWhatTheyTouched(t *testing.T) {
	traced := newTracedWorkers(t)
	rule := createScheduledAutomationFor(t, traced.anchor)
	reminder, _, err := traced.anchor.CreateReminder(context.Background(), tracedOwner, service.ReminderInput{
		IdempotencyKey: "one", Kind: model.ReminderKindBirthday, Name: markerName, Birthday: &model.BirthdayDate{Month: 7, Day: 5},
	})
	if err != nil {
		t.Fatal(err)
	}
	traced.want(func(ctx context.Context) error {
		_, _, err := traced.anchor.CreateReminder(ctx, tracedOwner, service.ReminderInput{
			IdempotencyKey: "one", Kind: model.ReminderKindBirthday, Name: markerName, Birthday: &model.BirthdayDate{Month: 7, Day: 5},
		})

		return err
	}, "duplicate_ignored reminder_key_seen rule_id="+reminder.ID)

	traced.want(traced.settings(func(update *service.SettingsUpdate) { update.HomeTimezone = "Asia/Tokyo" }),
		"prompt_deferred timezone_changed count=2 automations=1 birthdays=1 expirations=0 finished=true")
	if strings.Contains(traced.lines.String(), "Tokyo") {
		t.Error("a line says where the owner lives")
	}
	traced.want(func(ctx context.Context) error {
		_, err := traced.anchor.UpdateBirthdayPolicy(ctx, tracedOwner, model.BirthdayPolicyResource{
			CompletionGraceSeconds: 60, Steps: []model.BirthdayAlertStep{{LocalTime: "12:00", Urgency: model.UrgencyRoutine}},
		})

		return err
	}, "prompt_deferred birthday_policy_changed count=1")

	traced.clock.now = time.Date(2026, 7, 5, 4, 0, 0, 0, time.UTC)
	traced.mustRun(traced.workers.RunScheduler)
	traced.want(func(ctx context.Context) error { return traced.anchor.DeleteReminder(ctx, tracedOwner, reminder.ID) },
		"gave_up reminder_deleted count=1 rule_id="+reminder.ID)
	traced.want(func(ctx context.Context) error { return traced.anchor.DeleteAutomation(ctx, tracedOwner, rule.ID) },
		"gave_up automation_deleted receipts_canceled=0 rule_id="+rule.ID)

	open := traced.sent("open")
	traced.want(traced.settings(func(update *service.SettingsUpdate) {
		update.HomeTimezone, update.ClearPushoverCredentials = "Asia/Tokyo", true
	}), "gave_up credentials_changed receipts_canceled=1 notifications=1 cleared=true", "gave_up credentials_cleared count=1 first_notification_id="+open.ID)
}

// Hypothesis: a caller that repeats a key, or uses it for something else, is not
// told apart from one whose notification was sent.
func TestARepeatedKeyNamesTheFirstNotification(t *testing.T) {
	traced := newTracedWorkers(t)
	first := traced.create("key", model.UrgencyRoutine)
	traced.want(func(context.Context) error { return nil })

	repeat := func(message string) func(context.Context) error {
		return func(ctx context.Context) error {
			response, urgency := model.ResponseAcknowledge, model.UrgencyRoutine
			_, _, err := traced.anchor.CreateDirectNotification(ctx, tracedOwner, service.DirectNotificationInput{
				IdempotencyKey: "key", Title: markerTitle, Message: message, InitialUrgency: &urgency, ResponseRequirement: &response,
			})

			return err
		}
	}
	traced.want(repeat(markerMessage), "duplicate_ignored idempotency_key_seen state=queued notification_id="+first.ID)

	notes, err := traced.decide(repeat("another"))
	if !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf("error = %v", err)
	}
	decisiontest.Want(t, notes, "request_refused idempotency_key_reused notification_id="+first.ID)

	// The owner's second answer changes nothing, which is routine.
	respond := func(ctx context.Context) error {
		_, err := traced.anchor.Respond(ctx, tracedOwner, first.ID, "acknowledge", nil, nil)

		return err
	}
	traced.want(respond)
	traced.want(respond, "duplicate_ignored already_ended state=acknowledged wanted=acknowledged")
	if traced.decisionLines("already_ended") != 0 {
		t.Error("a routine choice wrote a line")
	}
}

// Hypothesis: a backlog, or ten urgent deliveries in a row, changes the order of
// work and nothing says so; or it writes a line at every tick.
func TestTheOtherOrderOfWorkIsRoutine(t *testing.T) {
	traced := newTracedWorkers(t)
	const urgent = 11
	for i := range urgent {
		traced.create(fmt.Sprint("urgent-", i), model.UrgencyImportant)
	}
	traced.mustRun(traced.workers.RunSweeper)
	for range urgent - 1 {
		traced.want(traced.workers.RunDispatcher)
	}
	traced.want(traced.workers.RunDispatcher, "fallback_used oldest_delivery_claimed urgent_in_a_row=10")

	const batch = 100
	for i := range batch {
		traced.create(fmt.Sprint("many-", i), model.UrgencyRoutine)
	}
	notes, err := traced.decide(traced.workers.RunSweeper)
	if err != nil {
		t.Fatal(err)
	}
	decisiontest.WantOne(t, notes, "fallback_used oldest_batch_too urgent=100 oldest=0")
	if len(traced.lines.With("decision")) != 0 {
		t.Errorf("a routine choice wrote a line:\n%s", traced.lines)
	}
}

// Hypothesis: refused bulk items write a line each, or name an id the caller made
// up.
func TestRefusedBulkItemsAreOneChoiceForEachCode(t *testing.T) {
	traced := newTracedWorkers(t)
	ids := append([]string{markerTitle}, slices.Repeat([]string{"6f1a7b0e-1111-4222-8333-444455556666"}, 7)...)
	traced.want(func(ctx context.Context) error {
		traced.anchor.BulkAutomationAction(ctx, tracedOwner, service.BulkAutomationInput{Action: service.BulkAutomationPause, AutomationIDs: ids})

		return nil
	}, "request_refused bulk_item_refused count=8 error_code=not_found action=pause first_automation_id=invalid")
}

// Hypothesis: an owner is told that Pushover is unavailable when the quota is used
// up, and nothing recorded says otherwise.
func TestAConnectionTestSaysWhatItHid(t *testing.T) {
	traced := newTracedWorkers(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Limit-App-Remaining", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	connection := service.NewPushoverConnectionService(traced.repo, traced.anchor, pushover.NewClient(server.URL, nil), traced.clock)

	notes, err := traced.decide(func(ctx context.Context) error { return connection.Test(ctx, tracedOwner) })
	if !errors.Is(err, pushover.ErrTemporary) {
		t.Fatalf("Test() error = %v", err)
	}
	decisiontest.Want(t, notes, "answer_reclassified quota_exhausted resets_in_s=0", "answer_reclassified shown_as_unavailable safe_error=provider_quota_exhausted")
}

// Hypothesis: the delivery's root span does not carry the totals of its steps, so
// a search for them finds nothing.
func TestTheTotalsAreOnTheRoot(t *testing.T) {
	traced := newTracedWorkers(t)
	traced.create("totals", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)
	traced.pushover.answer(http.StatusTooManyRequests, "{}")

	root := spanNamed(t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery")
	wantAttributes(t, root, map[string]string{"job.decisions.request_repeated": "1", "job.decisions.answer_reclassified": "1", "job.decisions_dropped": ""})
}

// Hypothesis: work that found nothing to do, because the rows did not fit or
// someone else was first, is silent, or fills the log.
func TestOddRowsAndLostRacesAreExplained(t *testing.T) {
	traced := newTracedWorkers(t)
	message, soon := markerMessage, timestamp.From(traced.clock.now.Add(time.Minute))
	reminder, _, err := traced.anchor.CreateReminder(context.Background(), tracedOwner, service.ReminderInput{
		IdempotencyKey: "one", Kind: model.ReminderKindOneTime, Name: markerName, Message: &message, DueAt: &soon,
	})
	if err != nil {
		t.Fatal(err)
	}

	// The Reminder changes between the scheduler's list and its work.
	traced.wait(time.Minute)
	traced.exec(`CREATE TRIGGER claimed_first BEFORE UPDATE OF next_due_at ON notification_rules BEGIN SELECT RAISE(IGNORE); END`)
	traced.want(traced.workers.RunScheduler, "duplicate_ignored rule_claimed_elsewhere rule_kind=one_time rule_id="+reminder.ID)
	traced.exec("DROP TRIGGER claimed_first")

	traced.want(traced.workers.RunScheduler)
	moved := *reminder
	due := timestamp.From(traced.clock.now.Add(time.Hour))
	moved.DueAt = &due
	traced.want(func(ctx context.Context) error {
		_, err := traced.anchor.UpdateReminder(ctx, tracedOwner, &moved, nil)

		return err
	}, "gave_up reminder_changed count=1 rule_id="+reminder.ID)
	traced.lines.Expect("Anchor notification ended", map[string]any{"state": "canceled", "reason": "reminder_changed", "rule_id": reminder.ID})

	// An answer reached the row between the dispatcher's claim and its look at it.
	ended := traced.create("ended", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)
	traced.exec("UPDATE notifications SET state='completed' WHERE id=$1", ended.ID)
	traced.want(traced.workers.RunDispatcher, "prompt_skipped notification_ended state=completed notification_id="+ended.ID)

	traced.create("raced", model.UrgencyRoutine)
	traced.exec(`CREATE TRIGGER answered_first BEFORE UPDATE ON notifications BEGIN SELECT RAISE(IGNORE); END`)
	traced.want(traced.workers.RunSweeper, "duplicate_ignored changed_meanwhile")
	if traced.decisionLines("changed_meanwhile")+traced.decisionLines("rule_claimed_elsewhere") != 0 {
		t.Errorf("a routine choice wrote a line:\n%s", traced.lines)
	}
}

// Hypothesis: an Emergency whose phone goes on ringing has no reason for it, or
// Pushover's 404 is taken for an answer without a word.
func TestAnEmergencyThatIsLeftRingingSaysWhy(t *testing.T) {
	traced := newTracedWorkers(t)
	inform := traced.createWith("inform", func(input *service.DirectNotificationInput) {
		urgency, response := model.UrgencyEmergency, model.ResponseInform
		input.InitialUrgency, input.ResponseRequirement = &urgency, &response
	})
	traced.mustRun(traced.workers.RunSweeper)
	traced.want(traced.workers.RunDispatcher, "followup_skipped receipt_left_active notification_id="+inform.ID)

	gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":0}`))
	}))
	defer gone.Close()
	workers := service.NewWorkers(repository.NewAnchorRepository(traced.database), traced.anchor, nil, pushover.NewClient(gone.URL, nil), traced.clock, "https://anchor.example", "https://anchor-api.example")
	traced.want(workers.RunReceiptReconciler, "answer_reclassified receipt_not_found notification_id="+inform.ID)

	deadline := 60
	ringing := traced.createWith("ringing", func(input *service.DirectNotificationInput) {
		urgency := model.UrgencyEmergency
		input.InitialUrgency, input.DeadlineSeconds = &urgency, &deadline
	})
	traced.mustRun(traced.workers.RunSweeper)
	traced.mustRun(traced.workers.RunDispatcher)
	traced.exec("UPDATE delivery_integrations SET configuration_ciphertext=NULL")
	traced.wait(time.Minute)
	traced.want(traced.workers.RunSweeper, "notification_missed deadline_passed",
		"followup_skipped cancel_without_credentials count=1 credentials=no_integration notification_id="+ringing.ID)
}

// Hypothesis: a backlog query that does not fit the schema, or an empty queue that
// keeps its last value, makes the gauges lie.
func TestTheBacklogIsMeasured(t *testing.T) {
	traced := newTracedWorkers(t)
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(metricnoop.NewMeterProvider()) })

	measure := func() map[string]float64 {
		t.Helper()
		if spans := traced.mustRun(traced.workers.MeasureBacklog); len(spans) != 0 {
			t.Errorf("the measurement left %d spans", len(spans))
		}
		var collected metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &collected); err != nil {
			t.Fatal(err)
		}
		values := map[string]float64{}
		var metrics []metricdata.Metrics
		for _, scope := range collected.ScopeMetrics {
			metrics = append(metrics, scope.Metrics...)
		}
		for _, found := range metrics {
			if !strings.HasPrefix(found.Name, "anchor.backlog.") {
				continue
			}
			switch data := found.Data.(type) {
			case metricdata.Gauge[int64]:
				for _, point := range data.DataPoints {
					queue, _ := point.Attributes.Value("queue")
					values[queue.AsString()] = float64(point.Value)
				}
			case metricdata.Gauge[float64]:
				for _, point := range data.DataPoints {
					queue, _ := point.Attributes.Value("queue")
					values["oldest "+queue.AsString()] = point.Value
				}
			}
		}

		return values
	}

	for name, value := range measure() {
		if value != 0 {
			t.Errorf("%s = %v with nothing waiting", name, value)
		}
	}

	createScheduledAutomationFor(t, traced.anchor)
	traced.exec("UPDATE notification_rules SET next_due_at='2026-07-04T11:58:00Z'")
	seedUser(t, traced.database, "owner-without")
	traced.exec(`INSERT INTO notification_policies (id,user_id,timing_strategy,configuration,created_at,updated_at)
		VALUES ('policy','owner-without','interval_count','{"version":1}','2026-07-04T00:00:00Z','2026-07-04T00:00:00Z')`)
	traced.exec(`INSERT INTO notification_rules (id,user_id,feature_kind,state,policy_id,next_due_at,created_at,updated_at)
		VALUES ('rule','owner-without','automation','active','policy','2026-07-04T11:00:00Z','2026-07-04T00:00:00Z','2026-07-04T00:00:00Z')`)
	traced.create("due", model.UrgencyRoutine)
	traced.sent("active")
	behind := traced.sent("behind")
	traced.exec("UPDATE notifications SET next_prompt_at='2026-07-04T11:59:50Z' WHERE id=$1", behind.ID)
	canceled := traced.sent("canceled")
	if _, err := traced.anchor.Respond(context.Background(), tracedOwner, canceled.ID, "acknowledge", nil, nil); err != nil {
		t.Fatal(err)
	}
	values := measure()
	for queue, want := range map[string]float64{
		"rules_due": 1, "oldest rules_due": 120, "rules_without_integration": 1, "oldest rules_without_integration": 3600,
		"prompts_behind_delivery": 1, "oldest prompts_behind_delivery": 10, "receipts_active": 2, "receipts_to_cancel": 1,
	} {
		if got, ok := values[queue]; !ok || got != want {
			t.Errorf("%s = %v (reported: %v), want %v", queue, got, ok, want)
		}
	}
	if values["deliveries_due"]+values["deliveries_held"] != 1 {
		t.Errorf("deliveries: %v", values)
	}

	traced.exec("UPDATE delivery_integrations SET connection_health='unhealthy'")
	if held := measure()["deliveries_held"]; held != 1 {
		t.Errorf("deliveries_held = %v on an unhealthy connection", held)
	}

	traced.exec("DROP TABLE notification_deliveries")
	if spans := traced.mustRun(traced.workers.MeasureBacklog); len(spans) != 0 {
		t.Error("a failed measurement left a trace")
	}
	traced.mustRun(traced.workers.MeasureBacklog)
	traced.lines.Expect("Anchor backlog not measured", map[string]any{"level": "WARN"})
}
