package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

// cutRepository lets a test stop the work between two writes.
type cutRepository struct {
	repository.AnchorRepository
	repository.AnchorDeliveryRepository

	afterAttempt, beforeHealth func()
}

func (r *cutRepository) RecordAttempt(ctx context.Context, attempt *model.NotificationDeliveryAttempt) error {
	err := r.AnchorDeliveryRepository.RecordAttempt(ctx, attempt)
	r.afterAttempt()

	return err //nolint:wrapcheck // The workers must see the repository's own error.
}

func (r *cutRepository) MarkConnectionHealth(ctx context.Context, userID string, health model.ConnectionHealth, at timestamp.Time) error {
	r.beforeHealth()

	return r.AnchorRepository.MarkConnectionHealth(ctx, userID, health, at) //nolint:wrapcheck // As above.
}

// refuse makes the database refuse one kind of update of a table until the returned
// function is called.
func refuse(t *testing.T, database *sqlx.DB, table, when string) func() {
	t.Helper()

	if database.DriverName() == "pgx" {
		mustExec(t, database, `CREATE FUNCTION refuse_update() RETURNS TRIGGER AS $$ BEGIN RAISE EXCEPTION 'refused'; END; $$ LANGUAGE plpgsql`)
		mustExec(t, database, `CREATE TRIGGER refused BEFORE UPDATE ON `+table+` FOR EACH ROW WHEN (`+when+`) EXECUTE FUNCTION refuse_update()`)

		return func() { mustExec(t, database, `DROP TRIGGER refused ON `+table) }
	}

	mustExec(t, database, `CREATE TRIGGER refused BEFORE UPDATE ON `+table+` WHEN `+when+` BEGIN SELECT RAISE(ABORT, 'refused'); END`)

	return func() { mustExec(t, database, `DROP TRIGGER refused`) }
}

// runFor runs the loops as the server does, for a time of the test's clock.
func (f *urgentDeliveryFixture) runFor(t *testing.T, duration time.Duration) {
	t.Helper()

	for end := f.clock.now.Add(duration); f.clock.now.Before(end); f.clock.now = f.clock.now.Add(10 * time.Second) {
		f.sweep(t)
		f.drain(t)
	}
}

// severalRepeats is more than three of the default time between prompts.
const severalRepeats = 20 * time.Minute

// Hypothesis: when a write after Pushover's acceptance fails, or the process is told
// to stop there, an inform notification is sent again.
func TestInformIsSentOnceWhenTheWorkIsCutOff(t *testing.T) {
	t.Parallel()

	// dispatch runs the dispatcher once and cuts it off. It returns what repairs the
	// database.
	for name, dispatch := range map[string]func(t *testing.T, f *urgentDeliveryFixture) func(){
		"the end is refused": func(t *testing.T, f *urgentDeliveryFixture) func() {
			t.Helper()

			restore := refuse(t, f.database, "notifications", "NEW.state = 'sent'")
			if err := f.workers.RunDispatcher(context.Background()); err == nil {
				t.Fatal("nothing was refused, so this proves nothing")
			}

			return restore
		},
		"the acceptance is refused": func(t *testing.T, f *urgentDeliveryFixture) func() {
			t.Helper()

			restore := refuse(t, f.database, "notification_deliveries", "NEW.state = 'accepted'")
			if err := f.workers.RunDispatcher(context.Background()); err == nil {
				t.Fatal("nothing was refused, so this proves nothing")
			}

			return restore
		},
		"stopped after the attempt is saved": func(t *testing.T, f *urgentDeliveryFixture) func() {
			t.Helper()

			ctx, stop := context.WithCancel(context.Background())
			defer stop()

			f.cutWorkers(stop, func() {}).RunDispatcher(ctx) //nolint:errcheck // The next loops tell.

			return func() {}
		},
		"stopped after the acceptance is saved": func(t *testing.T, f *urgentDeliveryFixture) func() {
			t.Helper()

			ctx, stop := context.WithCancel(context.Background())
			defer stop()

			f.cutWorkers(func() {}, stop).RunDispatcher(ctx) //nolint:errcheck // The next loops tell.

			return func() {}
		},
	} {
		for _, urgency := range []model.Urgency{model.UrgencyRoutine, model.UrgencyEmergency} {
			t.Run(name+" "+string(urgency), func(t *testing.T) {
				t.Parallel()

				onEveryDatabase(t, func(t *testing.T, database *sqlx.DB) {
					t.Helper()

					f := newUrgentDeliveryFixture(t, database)
					notification := f.notify(t, "once", urgency, nil)
					f.sweep(t)

					restore := dispatch(t, f)
					if len(f.titles) != 1 {
						t.Fatalf("sent %d times before the cut, want 1", len(f.titles))
					}

					restore()
					f.runFor(t, 2*severalRepeats)

					if len(f.titles) != 1 {
						t.Errorf("Pushover got it %d times, want once", len(f.titles))
					}

					f.wantSentOnce(t, notification.ID)
				})
			})
		}
	}
}

func (f *urgentDeliveryFixture) cutWorkers(afterAttempt, beforeHealth func()) *service.Workers {
	repo := repository.NewAnchorRepository(f.database)
	cut := &cutRepository{AnchorRepository: repo, AnchorDeliveryRepository: repo, afterAttempt: afterAttempt, beforeHealth: beforeHealth}

	return f.workersWith(cut, cut)
}

func (f *urgentDeliveryFixture) wantSentOnce(t *testing.T, notificationID string) {
	t.Helper()

	if state := f.reload(t, notificationID).State; state != model.NotificationSent {
		t.Errorf("state = %s, want sent", state)
	}

	if events := mustCount(t, f.database, `SELECT COUNT(*) FROM notification_events WHERE notification_id=$1 AND event_type='sent'`, notificationID); events != 1 {
		t.Errorf("%d events say sent, want 1", events)
	}

	if open := mustCount(t, f.database, `SELECT COUNT(*) FROM notification_deliveries
		WHERE notification_id=$1 AND (state IN ('queued','claimed') OR accepted_at IS NULL AND state<>'canceled')`, notificationID); open != 0 {
		t.Errorf("%d deliveries are unfinished", open)
	}
}

// leaveHalfDone sends an inform notification and puts its rows as a build that saved
// the acceptance and the end apart left them when it was cut off between the two.
func (f *urgentDeliveryFixture) leaveHalfDone(t *testing.T, urgency model.Urgency, deadlineSeconds *int) *model.Notification {
	t.Helper()

	notification := f.notify(t, "half-done", urgency, deadlineSeconds)
	f.sweep(t)
	f.dispatch(t)
	mustExec(t, f.database, `UPDATE notification_deliveries SET state='accepted',canceled_at=NULL WHERE notification_id=$1`, notification.ID)
	mustExec(t, f.database, `UPDATE notifications SET state='active' WHERE id=$1`, notification.ID)
	mustExec(t, f.database, `DELETE FROM notification_events WHERE notification_id=$1 AND event_type='sent'`, notification.ID)

	return notification
}

// queueRepeat queues what such a build sent the second time.
func (f *urgentDeliveryFixture) queueRepeat(t *testing.T, notificationID string) {
	t.Helper()

	now := timestamp.From(f.clock.now)
	repo := repository.NewAnchorRepository(f.database)

	integration, err := repo.DefaultDeliveryIntegration(context.Background(), urgentOwner, "pushover")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := repo.QueueDeliveryAndAdvancePrompt(context.Background(), &model.NotificationDelivery{
		ID: "repeat", PublicID: "repeat-public", NotificationID: notificationID, UserID: urgentOwner, IntegrationID: integration.ID,
		Provider: "pushover", State: model.DeliveryQueued, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		ProviderState: model.ProviderState{Version: model.AnchorDocumentVersion},
	}, 1, model.UrgencyRoutine, now.Add(time.Minute), now); err != nil {
		t.Fatalf("queue the repeat: %v", err)
	}
}

// Hypothesis: a notification an older build left half done is sent again, is marked
// Missed, or stays open for good.
func TestHalfDoneInformIsFinishedWithoutASend(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct {
		urgency  model.Urgency
		deadline time.Duration
		then     func(t *testing.T, f *urgentDeliveryFixture, id string)
	}{
		"before its next prompt": {urgency: model.UrgencyRoutine, then: func(*testing.T, *urgentDeliveryFixture, string) {}},
		"its next prompt is due": {urgency: model.UrgencyRoutine, then: func(_ *testing.T, f *urgentDeliveryFixture, _ string) {
			f.clock.now = f.clock.now.Add(time.Hour)
		}},
		"its deadline has passed": {urgency: model.UrgencyRoutine, deadline: time.Hour, then: func(_ *testing.T, f *urgentDeliveryFixture, _ string) {
			f.clock.now = f.clock.now.Add(2 * time.Hour)
		}},
		"no next prompt": {urgency: model.UrgencyRoutine, then: func(t *testing.T, f *urgentDeliveryFixture, id string) {
			t.Helper()
			mustExec(t, f.database, `UPDATE notifications SET next_prompt_at=NULL WHERE id=$1`, id)
		}},
		"the repeat is queued, dispatcher first": {urgency: model.UrgencyRoutine, then: func(t *testing.T, f *urgentDeliveryFixture, id string) {
			t.Helper()
			f.queueRepeat(t, id)
			f.dispatch(t)
		}},
		"the repeat is queued, sweeper first": {urgency: model.UrgencyRoutine, then: func(t *testing.T, f *urgentDeliveryFixture, id string) {
			t.Helper()
			f.queueRepeat(t, id)
		}},
		"an emergency still rings": {urgency: model.UrgencyEmergency, then: func(*testing.T, *urgentDeliveryFixture, string) {}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			onEveryDatabase(t, func(t *testing.T, database *sqlx.DB) {
				t.Helper()

				f := newUrgentDeliveryFixture(t, database)

				var deadline *int
				if test.deadline > 0 {
					seconds := int(test.deadline.Seconds())
					deadline = &seconds
				}

				notification := f.leaveHalfDone(t, test.urgency, deadline)
				test.then(t, f, notification.ID)
				f.sweep(t)
				f.wantSentOnce(t, notification.ID)

				receipts := 0
				if test.urgency == model.UrgencyEmergency {
					receipts = 1 // It rings until it is acknowledged, as any inform Emergency.
				}

				if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_deliveries WHERE state='accepted' AND provider_receipt IS NOT NULL`); got != receipts {
					t.Errorf("%d receipts are kept, want %d", got, receipts)
				}

				f.runFor(t, severalRepeats)

				if len(f.titles) != 1 {
					t.Errorf("Pushover got it %d times, want once", len(f.titles))
				}
			})
		})
	}
}

// Hypothesis: a notification that waits for an answer is no longer repeated.
func TestPromptsStillRepeat(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct {
		urgency model.Urgency
		every   time.Duration
	}{
		"routine":   {model.UrgencyRoutine, 2 * time.Minute},
		"important": {model.UrgencyImportant, 2 * time.Minute},
		"emergency": {model.UrgencyEmergency, 30 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			onEveryDatabase(t, func(t *testing.T, database *sqlx.DB) {
				t.Helper()

				f := newUrgentDeliveryFixture(t, database)
				response, prompts, repeat := model.ResponseAcknowledge, 3, 120

				notification, _, err := f.anchor.CreateDirectNotification(context.Background(), urgentOwner, service.DirectNotificationInput{
					IdempotencyKey: name, Title: name, Message: "message", InitialUrgency: &test.urgency, ResponseRequirement: &response,
					MaximumPrompts: &prompts, RepeatSeconds: &repeat,
				})
				if err != nil {
					t.Fatal(err)
				}

				for want := 1; want <= prompts; want++ {
					f.runFor(t, test.every)

					if len(f.titles) != want {
						t.Fatalf("sent %d times after %s, want %d", len(f.titles), time.Duration(want)*test.every, want)
					}
				}

				f.runFor(t, 2*test.every)

				if state := f.reload(t, notification.ID).State; len(f.titles) != prompts || state != model.NotificationActive {
					t.Errorf("sent %d times and is %s, want %d and active", len(f.titles), state, prompts)
				}
			})
		})
	}
}
