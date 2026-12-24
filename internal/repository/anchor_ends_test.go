package repository_test

// These tests replace the process-wide tracer provider and logger, so none of
// them runs in parallel.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const lineEnded = "Anchor notification ended"

func inform(input *service.DirectNotificationInput) {
	response := model.ResponseInform
	input.ResponseRequirement = &response
}

// asRequest runs work inside a request's span and returns the spans it left.
func (w *tracedWorkers) asRequest(work func(context.Context) error) map[string]string {
	w.t.Helper()

	request := spanNamed(w.t, w.mustRun(func(ctx context.Context) error {
		ctx, span := telemetry.Tracer().Start(ctx, "request")
		defer span.End()

		return work(ctx)
	}), "request")

	attributes := map[string]string{}
	for _, attr := range request.Attributes {
		attributes[string(attr.Key)] = attr.Value.String()
	}

	return attributes
}

// Hypothesis: nothing says that a notification ended as sent. Its delivery's trace
// says "active", which it was before the work; the line of the queued prompt
// promises another; and the waits on the line and the trace do not agree.
func TestADeliveredNotificationSaysHowItEnded(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.createWith("inform", inform)

	traced.wait(400 * time.Millisecond)
	item := spanNamed(t, traced.mustRun(traced.workers.RunSweeper), "anchor.sweeper.notification")
	wantAttributes(t, item, map[string]string{"anchor.notification.state": "active", "anchor.prompt.again": "false"})
	traced.lines.Expect("Anchor delivery queued", map[string]any{
		"notification_id": notification.ID, "prompts_again": false, "next_prompt_at": "2026-07-04T12:01:00Z",
	})
	if len(traced.lines.With(lineEnded)) != 0 {
		t.Error("it ended before it was sent")
	}

	traced.wait(1360 * time.Millisecond)
	delivery := spanNamed(t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery")
	wantAttributes(t, delivery, map[string]string{
		"outcome": "accepted", "anchor.notification.state": "sent", "anchor.delivery.queued_ms": "1360",
	})
	traced.lines.Expect("Anchor delivery accepted", map[string]any{"queued_ms": 1360.0, "queued_seconds": 1.0, "next_prompt_at": "none"})
	traced.lines.Expect(lineEnded, map[string]any{
		"level": "INFO", "notification_id": notification.ID, "user_id": tracedOwner, "origin": "api", "state": "sent", "reason": "delivered",
		"trace_id": delivery.SpanContext.TraceID().String(),
	})

	// What is scheduled is as it was: the row keeps the time the sweeper gave it.
	if got := mustCount(t, traced.database, "SELECT COUNT(*) FROM notifications WHERE state='sent' AND next_prompt_at='2026-07-04T12:01:00Z'"); got != 1 {
		t.Error("the row is not what it was before this was recorded")
	}
}

// Hypothesis: the queued line says that a prompt follows the last one, or that none
// follows one that repeats; or an open notification is said to have ended.
func TestAQueuedPromptSaysWhetherAnotherFollows(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*service.DirectNotificationInput)
		want   []bool
	}{
		"repeats, twice at most": {func(input *service.DirectNotificationInput) {
			prompts, repeat := 2, 60
			input.MaximumPrompts, input.RepeatSeconds = &prompts, &repeat
		}, []bool{true, false}},
		"deadline before the next": {func(input *service.DirectNotificationInput) {
			deadline, repeat := 90, 120
			input.DeadlineSeconds, input.RepeatSeconds = &deadline, &repeat
		}, []bool{false}},
	} {
		t.Run(name, func(t *testing.T) {
			traced := newTracedWorkers(t)
			notification := traced.createWith("repeats", test.change)

			for prompt, want := range test.want {
				traced.mustRun(traced.workers.RunSweeper)
				lines := traced.lines.With("Anchor delivery queued")
				if len(lines) != prompt+1 || lines[prompt]["prompts_again"] != want {
					t.Fatalf("prompt %d: %d lines, the last %v, want prompts_again %v", prompt+1, len(lines), lines[len(lines)-1], want)
				}
				wantAttributes(t, spanNamed(t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery"),
					map[string]string{"outcome": "accepted", "anchor.notification.state": "active"})
				traced.wait(time.Minute)
			}
			if len(traced.lines.With(lineEnded)) != 0 {
				t.Error("an open notification is said to have ended")
			}

			answer := traced.asRequest(func(ctx context.Context) error {
				_, err := traced.anchor.Respond(ctx, tracedOwner, notification.ID, "complete", nil, nil)

				return err
			})
			if answer["anchor.notification.state"] != "completed" {
				t.Errorf("the answer's span = %v", answer)
			}
			traced.lines.Expect(lineEnded, map[string]any{"notification_id": notification.ID, "state": "completed", "reason": "owner"})
		})
	}
}

// Hypothesis: a notification that a deadline, a refusal of Pushover's or a change of
// the owner's ended has no line that says so under its own id, or has two.
func TestEveryEndHasOneLine(t *testing.T) {
	for reason, test := range map[string]struct {
		state string
		end   func(t *testing.T, traced *tracedWorkers) []string
	}{
		"deadline": {"missed", func(_ *testing.T, traced *tracedWorkers) []string {
			notification := traced.createWith("deadline", func(input *service.DirectNotificationInput) {
				deadline := 60
				input.DeadlineSeconds = &deadline
			})
			traced.wait(2 * time.Minute)
			item := spanNamed(traced.t, traced.mustRun(traced.workers.RunSweeper), "anchor.sweeper.notification")
			wantAttributes(traced.t, item, map[string]string{"anchor.notification.state": "missed"})

			return []string{notification.ID}
		}},
		"refused": {"delivery_failed", func(_ *testing.T, traced *tracedWorkers) []string {
			notification := traced.create("refused", model.UrgencyRoutine)
			traced.mustRun(traced.workers.RunSweeper)
			traced.pushover.answer(http.StatusBadRequest, `{"status":0,"errors":["message is empty"]}`)
			delivery := spanNamed(traced.t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery")
			wantAttributes(traced.t, delivery, map[string]string{"anchor.notification.state": "delivery_failed"})

			return []string{notification.ID}
		}},
		"global_pause": {"suppressed", func(t *testing.T, traced *tracedWorkers) []string {
			t.Helper()
			one, two := traced.create("one", model.UrgencyRoutine), traced.create("two", model.UrgencyRoutine)
			until := timestamp.From(traced.clock.now.Add(time.Hour))
			if err := traced.settings(func(update *service.SettingsUpdate) { update.GlobalPauseUntil = &until })(context.Background()); err != nil {
				t.Fatal(err)
			}

			return []string{one.ID, two.ID, traced.create("three", model.UrgencyRoutine).ID}
		}},
		"credentials_cleared": {"canceled", func(t *testing.T, traced *tracedWorkers) []string {
			t.Helper()
			open := traced.create("open", model.UrgencyRoutine).ID
			if err := traced.settings(func(update *service.SettingsUpdate) { update.ClearPushoverCredentials = true })(context.Background()); err != nil {
				t.Fatal(err)
			}

			return []string{open}
		}},
		"reminder_deleted": {"canceled", func(t *testing.T, traced *tracedWorkers) []string {
			t.Helper()
			reminder, _, err := traced.anchor.CreateReminder(context.Background(), tracedOwner, service.ReminderInput{
				IdempotencyKey: "one", Kind: model.ReminderKindBirthday, Name: markerName, Birthday: &model.BirthdayDate{Month: 7, Day: 5},
			})
			if err != nil {
				t.Fatal(err)
			}
			traced.clock.now = time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
			traced.mustRun(traced.workers.RunScheduler)
			created := traced.lines.With("Anchor notification created")
			if err := traced.anchor.DeleteReminder(context.Background(), tracedOwner, reminder.ID); err != nil {
				t.Fatal(err)
			}
			id, _ := created[0]["notification_id"].(string)

			return []string{id}
		}},
	} {
		t.Run(reason, func(t *testing.T) {
			traced := newTracedWorkers(t)
			counts := traced.endedCounts()
			ids := test.end(t, traced)
			assertNoSecrets(t, nil, traced.lines.String())

			lines := map[any]int{}
			for _, line := range traced.lines.With(lineEnded) {
				if line["state"] != test.state || line["reason"] != reason || line["user_id"] != tracedOwner {
					t.Errorf("line = %v", line)
				}
				lines[line["notification_id"]]++
			}
			if len(lines) != len(ids) || counts()[test.state+" "+reason] != int64(len(ids)) {
				t.Errorf("%d notifications have a line and %v were counted, want %d", len(lines), counts(), len(ids))
			}
			for _, id := range ids {
				if lines[id] != 1 {
					t.Errorf("%d lines for one notification", lines[id])
				}
			}
		})
	}
}

// Hypothesis: after a restart the wait of a delivery that was queued before it is
// made up, or the delivery is not sent.
func TestADeliveryOfAnotherProcessHasNoExactWait(t *testing.T) {
	traced := newTracedWorkers(t)
	traced.create("before", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)

	server := httptest.NewServer(traced.pushover)
	defer server.Close()
	provider := pushover.NewClient(server.URL, server.Client())
	repo := repository.NewAnchorRepository(traced.database)
	restarted := service.NewWorkers(repo, traced.anchor, service.NewResponseTokenService(repo, traced.anchor, traced.clock), provider,
		traced.clock, "https://anchor.example", "https://anchor-api.example")

	traced.wait(3 * time.Second)
	delivery := spanNamed(t, traced.mustRun(restarted.RunDispatcher), "anchor.delivery")
	wantAttributes(t, delivery, map[string]string{"outcome": "accepted", "anchor.delivery.queued_ms": "", "anchor.delivery.queued_seconds": "3"})
	traced.lines.Expect("Anchor delivery accepted", map[string]any{"queued_ms": nil, "queued_seconds": 3.0})
}

// Hypothesis: a run the owner completed early looks like a rule that did not fire:
// no trace of the scheduler's, and nothing that names the run or what comes next.
func TestARunCompletedEarlySaysWhichRunAndWhatIsNext(t *testing.T) {
	traced := newTracedWorkers(t)
	title, message := markerTitle, markerMessage
	automation, err := traced.anchor.CreateAutomation(context.Background(), tracedOwner, &model.Automation{
		Name: markerName, State: model.AutomationStateActive, ResponseRequirement: model.ResponseComplete,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine, RepeatSeconds: 60,
		CompletionGraceSeconds: 60, MaximumPrompts: 3, Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01", Times: []string{"13:00"}},
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}
	complete := func(due timestamp.Time) func(context.Context) error {
		return func(ctx context.Context) error {
			_, _, err := traced.anchor.CompleteNextAutomation(ctx, tracedOwner, automation.ID, service.CompleteNextAutomationInput{ExpectedDueAt: due})

			return err
		}
	}

	span := traced.asRequest(complete(*automation.NextDueAt))
	for key, want := range map[string]string{
		"anchor.action": "complete_next", "anchor.rule_id": automation.ID, "anchor.due_at": "2026-07-04T13:00:00Z",
		"anchor.next_due_at": "2026-07-05T13:00:00Z", "anchor.notification.state": "completed",
	} {
		if span[key] != want {
			t.Errorf("%s = %q, want %q", key, span[key], want)
		}
	}
	traced.lines.Expect("Anchor automation run completed early", map[string]any{
		"level": "INFO", "rule_id": automation.ID, "user_id": tracedOwner, "notification_id": span["anchor.notification_id"],
		"due_at": "2026-07-04T13:00:00Z", "next_due_at": "2026-07-05T13:00:00Z",
	})

	// Asked again it completes nothing, and a run that is not the next is refused.
	if replay := traced.asRequest(complete(*automation.NextDueAt)); replay["anchor.notification.replay"] != "true" {
		t.Errorf("the replay's span = %v", replay)
	}
	if _, err := traced.run(complete(timestamp.From(automation.NextDueAt.Add(time.Hour).Time))); err == nil {
		t.Error("a run that is not the next was completed")
	}
	if lines := traced.lines.With("Anchor automation run completed early"); len(lines) != 1 {
		t.Errorf("%d lines for one completed run", len(lines))
	}

	traced.wait(2 * time.Hour)
	if spans := traced.mustRun(traced.workers.RunScheduler); len(spans) != 0 {
		t.Errorf("the scheduler worked on the completed run: %v", names(spans))
	}
}

// Hypothesis: a tick and what it worked on are matched by time alone, or an item
// names the trace of something that is not its tick.
func TestAnItemNamesItsTick(t *testing.T) {
	traced := newTracedWorkers(t)
	createScheduledAutomationFor(t, traced.anchor)
	emergency := traced.create("receipt", model.UrgencyEmergency)
	traced.exec("UPDATE notification_rules SET next_due_at='2026-07-04T11:59:00Z'")
	joined := func(loop func(context.Context) error, tick, item string) {
		t.Helper()
		spans := traced.mustRun(loop)
		id := spanNamed(t, spans, tick).SpanContext.TraceID().String()
		wantAttributes(t, spanNamed(t, spans, item), map[string]string{"anchor.tick_trace_id": id})
		wantAttributes(t, spanNamed(t, spans, tick), map[string]string{"anchor.tick_trace_id": ""})
	}

	joined(traced.workers.RunScheduler, "anchor.scheduler", "anchor.scheduler.rule")
	joined(traced.workers.RunSweeper, "anchor.sweeper", "anchor.sweeper.notification")

	// A delivery has no tick: its run is the dispatcher's own.
	wantAttributes(t, spanNamed(t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery"),
		map[string]string{"anchor.tick_trace_id": "", "anchor.notification_id": emergency.ID})

	traced.pushover.receipt = pushoverAcknowledged
	joined(traced.workers.RunReceiptReconciler, "anchor.reconciler", "anchor.reconciler.receipt")
}

// racedRepository lets another write come between the owner's read and update.
type racedRepository struct {
	repository.AnchorRepository
	repository.AnchorDeliveryRepository

	first func()
}

func (r *racedRepository) UpdateNotificationState(
	ctx context.Context, userID, notificationID string, from []model.NotificationState, to model.NotificationState,
	at timestamp.Time, snoozedUntil *timestamp.Time, note *string,
) (*model.Notification, error) {
	r.first()

	return r.AnchorRepository.UpdateNotificationState(ctx, userID, notificationID, from, to, at, snoozedUntil, note)
}

// Hypothesis: an answer that came too late is said to have ended a notification
// that a deadline, or the same answer from another device, had ended just before.
func TestALateAnswerEndsNothing(t *testing.T) {
	for name, test := range map[string]struct {
		state, reason string
		first         func(traced *tracedWorkers, id string) error
	}{
		"the deadline": {"missed", "deadline", func(traced *tracedWorkers, _ string) error {
			return traced.workers.RunSweeper(context.Background())
		}},
		"the same answer": {"canceled", "owner", func(traced *tracedWorkers, id string) error {
			_, err := traced.anchor.Respond(context.Background(), tracedOwner, id, "cancel", nil, nil)

			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			traced := newTracedWorkers(t)
			notification := traced.createWith("raced", func(input *service.DirectNotificationInput) {
				deadline := 60
				input.DeadlineSeconds = &deadline
			})
			traced.wait(2 * time.Minute)
			counts := traced.endedCounts()

			repo := repository.NewAnchorRepository(traced.database)
			raced := service.NewAnchorService(&racedRepository{AnchorRepository: repo, AnchorDeliveryRepository: repo, first: func() {
				if err := test.first(traced, notification.ID); err != nil {
					t.Errorf("the first write: %v", err)
				}
			}}, nil, traced.clock)

			answered, err := raced.Respond(context.Background(), tracedOwner, notification.ID, "cancel", nil, nil)
			if err != nil || string(answered.State) != test.state {
				t.Fatalf("Respond() = %v, %v, want the notification as it had ended", answered, err)
			}

			ended := traced.lines.With(lineEnded)
			if len(ended) != 1 || ended[0]["state"] != test.state || ended[0]["reason"] != test.reason {
				t.Errorf("ended lines = %v, want the first write's alone", ended)
			}
			if got := counts(); len(got) != 1 || got[test.state+" "+test.reason] != 1 {
				t.Errorf("counted %v, want one end", got)
			}
			lines := traced.lines.With("Anchor notification answered")
			if len(lines) == 0 || lines[len(lines)-1]["already_ended"] != true {
				t.Errorf("the late answer's line = %v, want already_ended", lines)
			}
		})
	}
}

// Hypothesis: an acknowledgment at Pushover whose receipt could not be saved at
// first is never said to have ended its notification, or is said twice.
func TestAnAcknowledgmentCutOffHalfWayEndsOnce(t *testing.T) {
	traced := newTracedWorkers(t)
	traced.sent("half-way")
	traced.pushover.receipt = pushoverAcknowledged
	traced.exec(`CREATE TRIGGER cut_off BEFORE UPDATE OF acknowledged_at ON notification_deliveries BEGIN SELECT RAISE(ABORT, 'cut off'); END`)
	if _, err := traced.run(traced.workers.RunReceiptReconciler); err == nil {
		t.Fatal("the receipt was saved, so this proves nothing")
	}
	traced.exec("DROP TRIGGER cut_off")
	traced.mustRun(traced.workers.RunReceiptReconciler)

	if ended := traced.lines.With(lineEnded); len(ended) != 1 || ended[0]["reason"] != "pushover" {
		t.Errorf("ended lines = %v, want one", ended)
	}
}

// Hypothesis: an inform notification whose end was cut off is counted twice or not
// at all, or nothing says why it ended without another send.
func TestACutOffInformEndsOnceInTheRecord(t *testing.T) {
	cutOff := `CREATE TRIGGER cut_off BEFORE UPDATE ON notification_deliveries WHEN NEW.state='accepted' BEGIN SELECT RAISE(ABORT, 'cut off'); END`
	for name, test := range map[string]struct {
		prepare func(traced *tracedWorkers)
		finish  func(traced *tracedWorkers) func(context.Context) error
		span    string
		want    map[string]string
	}{
		"in one go": {func(traced *tracedWorkers) {}, func(traced *tracedWorkers) func(context.Context) error {
			return traced.workers.RunDispatcher
		}, "anchor.delivery", map[string]string{"outcome": "accepted"}},
		"by the dispatcher, from the saved attempt": {func(traced *tracedWorkers) {
			traced.exec(cutOff)
			if _, err := traced.run(traced.workers.RunDispatcher); err == nil {
				t.Fatal("the acceptance was saved, so this proves nothing")
			}
			traced.exec("DROP TRIGGER cut_off")
			traced.wait(time.Minute)
		}, func(traced *tracedWorkers) func(context.Context) error {
			return traced.workers.RunDispatcher
		}, "anchor.delivery", map[string]string{"outcome": "not_sent", "anchor.reason": "already_accepted", "anchor.delivery.lease_recovered": "true"}},
		"by the sweeper, from an older build's row": {func(traced *tracedWorkers) {
			// What a build that saved the two apart left behind; it wrote no end.
			traced.exec(`UPDATE notification_deliveries SET state='accepted',accepted_at=updated_at`)
		}, func(traced *tracedWorkers) func(context.Context) error {
			return traced.workers.RunSweeper
		}, "anchor.sweeper.notification", map[string]string{"outcome": "already_accepted"}},
	} {
		t.Run(name, func(t *testing.T) {
			traced := newTracedWorkers(t)
			counts := traced.endedCounts()
			notification := traced.createWith("cut-off", inform)
			traced.mustRun(traced.workers.RunSweeper)
			test.prepare(traced)
			if len(traced.lines.With(lineEnded)) != 0 {
				t.Fatal("it is said to have ended before it did")
			}

			span := spanNamed(t, traced.mustRun(test.finish(traced)), test.span)
			wantAttributes(t, span, test.want)
			wantAttributes(t, span, map[string]string{"anchor.notification.state": "sent"})
			for range 3 {
				traced.wait(10 * time.Minute)
				traced.mustRun(traced.workers.RunSweeper)
				traced.mustRun(traced.workers.RunDispatcher)
			}

			if ended := traced.lines.With(lineEnded); len(ended) != 1 || ended[0]["reason"] != "delivered" || ended[0]["notification_id"] != notification.ID {
				t.Errorf("ended lines = %v, want one", ended)
			}
			if got := counts(); len(got) != 1 || got["sent delivered"] != 1 {
				t.Errorf("counted %v, want one end", got)
			}
			settled := 0
			for _, line := range traced.lines.With("decision") {
				if line["reason"] == "already_accepted" && line["notification_id"] == notification.ID {
					settled++
				}
			}
			if want := map[bool]int{true: 0, false: 1}[name == "in one go"]; settled != want {
				t.Errorf("%d decisions say already_accepted, want %d", settled, want)
			}
		})
	}
}
