package repository_test

// These tests replace the process-wide tracer provider and logger, so none of
// them runs in parallel.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	dbpkg "github.com/YashedP/Anchor/internal/db"
	"github.com/YashedP/Anchor/internal/logger/logtest"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

const (
	tracedOwner = "owner-traced"
	levelError  = "ERROR"
)

// Values that may reach no span and no line.
const (
	markerTitle   = "MARK-TITLE"
	markerMessage = "MARK-MESSAGE"
	markerName    = "MARK-PERSON"
	markerReceipt = "MARK-RECEIPT"
)

// fakePushover is a local server that answers like Pushover. No test here talks
// to the real one.
type fakePushover struct {
	mu      sync.Mutex
	status  int
	body    string
	receipt string
	onSend  func()
	// retryAfter is the Retry-After header, in seconds.
	retryAfter string
	paths      []string
}

func (f *fakePushover) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.paths = append(f.paths, r.Method+" "+r.URL.Path)

	if strings.Contains(r.URL.Path, "/receipts/") && r.Method == http.MethodGet {
		_, _ = io.WriteString(w, f.receipt)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/messages.json") && f.onSend != nil {
		f.onSend()
	}
	if f.retryAfter != "" {
		w.Header().Set("Retry-After", f.retryAfter)
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
	}
	_, _ = io.WriteString(w, f.body)
}

func (f *fakePushover) answer(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.status, f.body = status, body
}

const pushoverAccepts = `{"status":1,"request":"request-1","receipt":"` + markerReceipt + `"}`

const pushoverAcknowledged = `{"status":1,"acknowledged":1}`

type tracedWorkers struct {
	t        *testing.T
	database *sqlx.DB
	repo     repository.AnchorRepository
	clock    *mutableClock
	anchor   *service.AnchorService
	workers  *service.Workers
	pushover *fakePushover
	spans    *tracetest.InMemoryExporter
	lines    *logtest.Lines
}

func newTracedWorkers(t *testing.T) *tracedWorkers {
	t.Helper()
	vocabulary.Configure()

	database, err := dbpkg.Init(context.Background(), "sqlite", filepath.Join(t.TempDir(), "traced.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("db.Init() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	repositoryMigrationMu.Lock()
	err = dbpkg.RunMigrations(database.DB, "sqlite")
	repositoryMigrationMu.Unlock()
	if err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}
	seedUser(t, database, tracedOwner)

	fake := &fakePushover{body: pushoverAccepts, receipt: `{"status":1}`}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{6}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := pushover.NewClient(server.URL, server.Client())
	anchor.SetPushoverProvider(provider)
	workers := service.NewWorkers(repo, anchor, service.NewResponseTokenService(repo, anchor, clock), provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, tracedOwner)

	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	return &tracedWorkers{
		t: t, database: database, repo: repo, clock: clock, anchor: anchor, workers: workers, pushover: fake,
		spans: spans, lines: logtest.Capture(t),
	}
}

// create makes one API notification with text that may reach no span or line.
func (w *tracedWorkers) create(key string, urgency model.Urgency) *model.Notification {
	w.t.Helper()

	response := model.ResponseAcknowledge
	notification, _, err := w.anchor.CreateDirectNotification(context.Background(), tracedOwner, service.DirectNotificationInput{
		IdempotencyKey: key, Title: markerTitle, Message: markerMessage, InitialUrgency: &urgency, ResponseRequirement: &response,
	})
	if err != nil {
		w.t.Fatalf("CreateDirectNotification() error = %v", err)
	}

	return notification
}

// run runs a loop once and returns the traces it left: those of idle runs are
// left out, as telemetry.Setup's processor leaves them out (see
// TestIdleLoopsExportNothing).
func (w *tracedWorkers) run(loop func(context.Context) error) (tracetest.SpanStubs, error) {
	w.t.Helper()
	w.spans.Reset()

	err := loop(context.Background())
	recorded := recordedSpans(w.spans.GetSpans())
	assertNoSecrets(w.t, recorded, w.lines.String())

	return recorded, err
}

func (w *tracedWorkers) mustRun(loop func(context.Context) error) tracetest.SpanStubs {
	w.t.Helper()

	spans, err := w.run(loop)
	if err != nil {
		w.t.Fatalf("loop error = %v", err)
	}

	return spans
}

func recordedSpans(spans tracetest.SpanStubs) tracetest.SpanStubs {
	idle := map[string]bool{}
	for _, span := range spans {
		if spanAttribute(span, "job.outcome") == "idle" {
			idle[span.SpanContext.TraceID().String()] = true
		}
	}

	var recorded tracetest.SpanStubs
	for _, span := range spans {
		if !idle[span.SpanContext.TraceID().String()] {
			recorded = append(recorded, span)
		}
	}

	return recorded
}

func assertNoSecrets(t *testing.T, spans tracetest.SpanStubs, logs string) {
	t.Helper()

	var text strings.Builder
	for _, span := range spans {
		fmt.Fprintln(&text, span.Name, span.Status, span.Events)
		for _, attr := range span.Attributes {
			fmt.Fprintln(&text, attr.Key, attr.Value.String())
		}
	}
	for _, secret := range []string{
		markerTitle, markerMessage, markerName, markerReceipt, strings.Repeat("a", 30), strings.Repeat("b", 30), "#token=",
	} {
		if strings.Contains(text.String(), secret) {
			t.Errorf("a span holds %q", secret)
		}
		if strings.Contains(logs, secret) {
			t.Errorf("a line holds %q:\n%s", secret, logs)
		}
	}
}

func wantAttributes(t *testing.T, span tracetest.SpanStub, want map[string]string) {
	t.Helper()

	for key, value := range want {
		if got := spanAttribute(span, key); got != value {
			t.Errorf("%s: %s = %q, want %q", span.Name, key, got, value)
		}
	}
}

func names(spans tracetest.SpanStubs) []string {
	var all []string
	for _, span := range spans {
		if !span.Parent.IsValid() {
			all = append(all, span.Name)
		}
	}

	return all
}

// Hypothesis: the loops, which tick 100,000 times a day, fill the trace store
// while there is nothing to do. This goes through the real export pipeline.
func TestIdleLoopsExportNothing(t *testing.T) {
	traced := newTracedWorkers(t)

	var (
		mu     sync.Mutex
		traces bytes.Buffer
	)
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/v1/traces") {
			mu.Lock()
			defer mu.Unlock()
			traces.Write(body)
		}
	}))
	defer collector.Close()

	export := func(work func()) string {
		shutdown := telemetry.Setup(context.Background(), telemetry.Config{ServiceName: "test", Environment: "development", Endpoint: collector.URL})
		work()
		shutdown()
		mu.Lock()
		defer mu.Unlock()

		return traces.String()
	}
	ticks := func() {
		for _, loop := range []func(context.Context) error{
			traced.workers.RunScheduler, traced.workers.RunDispatcher, traced.workers.RunSweeper, traced.workers.RunReceiptReconciler,
		} {
			if err := loop(context.Background()); err != nil {
				t.Errorf("idle loop error = %v", err)
			}
		}
	}

	if sent := export(ticks); sent != "" {
		t.Errorf("idle loops exported traces: %q", sent)
	}

	traced.create("busy", model.UrgencyRoutine)
	if sent := export(ticks); !strings.Contains(sent, "anchor.sweeper.notification") {
		t.Errorf("a busy loop exported no trace, so the check above proves nothing")
	}
}

// Hypothesis: nobody can tell from the traces why a scheduled rule fired late,
// did not fire, or what it created.
func TestSchedulerTracesEachRule(t *testing.T) {
	traced := newTracedWorkers(t)
	title, message := markerTitle, markerMessage
	create := func(name string) *model.Automation {
		automation, err := traced.anchor.CreateAutomation(context.Background(), tracedOwner, &model.Automation{
			Name: name, State: model.AutomationStateActive, ResponseRequirement: model.ResponseAcknowledge,
			InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine, RepeatSeconds: 60,
			CompletionGraceSeconds: 60, MaximumPrompts: 3, Title: &title, Message: &message,
			Schedule: model.ScheduleSpec{Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01", Times: []string{"13:00"}},
		})
		if err != nil {
			t.Fatalf("CreateAutomation() error = %v", err)
		}

		return automation
	}
	automation := create(markerName)

	if spans := traced.mustRun(traced.workers.RunScheduler); len(spans) != 0 {
		t.Errorf("nothing due left %v", names(spans))
	}

	traced.clock.now = traced.clock.now.Add(time.Hour + 30*time.Second)
	spans := traced.mustRun(traced.workers.RunScheduler)
	rule := spanNamed(t, spans, "anchor.scheduler.rule")
	id := spanAttribute(rule, "anchor.notification_id")
	wantAttributes(t, rule, map[string]string{
		"anchor.rule_id": automation.ID, "anchor.rule_kind": "automation", "user.id": tracedOwner, "outcome": "created",
		"anchor.lag_seconds": "30", "anchor.due_at": "2026-07-04T13:00:00Z", "anchor.next_due_at": "2026-07-05T13:00:00Z",
	})
	wantAttributes(t, spanNamed(t, spans, "anchor.scheduler"), map[string]string{"anchor.due_automations": "1", "anchor.due_reminders": "0"})
	traced.lines.Expect("Anchor notification created", map[string]any{
		"level": "INFO", "notification_id": id, "user_id": tracedOwner, "origin": "automation", "rule_id": automation.ID,
		"state": "queued", "trace_id": rule.SpanContext.TraceID().String(),
	})

	// Past the five-minute catch-up grace: created and at once Missed.
	traced.clock.now = traced.clock.now.Add(24*time.Hour + 10*time.Minute)
	wantAttributes(t, spanNamed(t, traced.mustRun(traced.workers.RunScheduler), "anchor.scheduler.rule"), map[string]string{
		"outcome": "missed_late", "anchor.reason": "past_catch_up_grace", "anchor.notification.state": "missed",
	})
}

// Hypothesis: a birthday that was passed over leaves no record at all, which was
// the case, or its trace names the person.
func TestSchedulerTracesReminders(t *testing.T) {
	traced := newTracedWorkers(t)
	if _, _, err := traced.anchor.CreateReminder(context.Background(), tracedOwner, service.ReminderInput{
		IdempotencyKey: "one", Kind: model.ReminderKindBirthday, Name: markerName, Birthday: &model.BirthdayDate{Month: 7, Day: 5},
	}); err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}

	// Two days after the birthday, long past its cutoff.
	traced.clock.now = time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	rule := spanNamed(t, traced.mustRun(traced.workers.RunScheduler), "anchor.scheduler.rule")
	wantAttributes(t, rule, map[string]string{
		"anchor.rule_kind": "birthday", "outcome": "occurrence_passed", "anchor.reason": "cutoff_passed", "anchor.notification_id": "",
	})
	if !strings.HasPrefix(spanAttribute(rule, "anchor.next_due_at"), "2027-") {
		t.Errorf("anchor.next_due_at = %q, want next year", spanAttribute(rule, "anchor.next_due_at"))
	}
}

// Hypothesis: one rule that always fails logs a line at every tick without its
// id, or the change to its logging lets the tick go on past it.
func TestFailingRuleIsNamedOnceAnHour(t *testing.T) {
	traced := newTracedWorkers(t)
	automation := createScheduledAutomationFor(t, traced.anchor)
	mustExec(t, traced.database, "UPDATE anchor_settings SET home_timezone='Not/AZone' WHERE user_id=$1", tracedOwner)
	mustExec(t, traced.database, "UPDATE notification_rules SET next_due_at=$1 WHERE id=$2", "2026-07-04T11:59:00Z", automation.ID)

	for tick := range 121 { // An hour of ticks.
		spans, err := traced.run(traced.workers.RunScheduler)
		if err == nil {
			t.Fatal("RunScheduler() hid the failure")
		}
		if !service.FailureLogged(err) {
			t.Fatal("the loop would log the failure a second time")
		}
		rule := spanNamed(t, spans, "anchor.scheduler.rule")
		if rule.Status.Code != codes.Error || rule.Status.Description != "" || spanAttribute(rule, "error.type") == "" {
			t.Fatalf("tick %d: status %v, error.type %q", tick, rule.Status, spanAttribute(rule, "error.type"))
		}
		traced.clock.now = traced.clock.now.Add(30 * time.Second)
	}

	lines := traced.lines.With("Anchor worker item failed")
	if len(lines) != 2 {
		t.Fatalf("%d lines in an hour, want the first and the hourly one", len(lines))
	}
	if lines[0]["level"] != levelError || lines[0]["rule_id"] != automation.ID || lines[0]["user_id"] != tracedOwner ||
		lines[0]["worker"] != "scheduler" || lines[1]["repeats"] != 119.0 {
		t.Errorf("lines = %v", lines)
	}
	if len(traced.lines.With("Anchor worker iteration failed")) != 0 {
		t.Error("one failure has two lines")
	}
}

func createScheduledAutomationFor(t *testing.T, anchor *service.AnchorService) *model.Automation {
	t.Helper()
	title, message := markerTitle, markerMessage
	automation, err := anchor.CreateAutomation(context.Background(), tracedOwner, &model.Automation{
		Name: markerName, State: model.AutomationStateActive, ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine, RepeatSeconds: 60,
		CompletionGraceSeconds: 60, MaximumPrompts: 3, Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01", Times: []string{"09:00"}},
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}

	return automation
}

// Hypothesis: "why was it late" has no answer when quiet hours moved the prompt.
func TestSweeperSaysWhyAPromptWaits(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("quiet", model.UrgencyRoutine)
	mustExec(t, traced.database, "UPDATE anchor_settings SET quiet_enabled=TRUE, quiet_start='11:00', quiet_end='15:00' WHERE user_id=$1", tracedOwner)

	item := spanNamed(t, traced.mustRun(traced.workers.RunSweeper), "anchor.sweeper.notification")
	wantAttributes(t, item, map[string]string{
		"anchor.notification_id": notification.ID, "user.id": tracedOwner, "outcome": "deferred", "anchor.reason": "quiet_hours",
		"anchor.next_prompt_at": "2026-07-04T15:00:00Z", "anchor.prompt.number": "1", "urgency": "routine",
	})

	traced.clock.now = traced.clock.now.Add(3 * time.Hour)
	item = spanNamed(t, traced.mustRun(traced.workers.RunSweeper), "anchor.sweeper.notification")
	wantAttributes(t, item, map[string]string{"outcome": "queued", "anchor.prompt.kind": "escalation"})
	traced.lines.Expect("Anchor delivery queued", map[string]any{
		"notification_id": notification.ID, "delivery_id": spanAttribute(item, "anchor.delivery_id"),
		"user_id": tracedOwner, "origin": "api", "automation_id": nil,
	})
}

// Hypothesis: when every notification fails, the tick writes one line for each,
// or joins them all into one where no id can be found.
func TestSweeperBoundsItsFailureLines(t *testing.T) {
	traced := newTracedWorkers(t)
	const failing = 14
	for i := range failing {
		traced.create(fmt.Sprint("failing-", i), model.UrgencyRoutine)
	}
	mustExec(t, traced.database, "UPDATE notifications SET configured_timezone='Not/AZone'")

	spans, err := traced.run(traced.workers.RunSweeper)
	if err == nil || strings.Count(err.Error(), "sweep notification ") != failing || !service.FailureLogged(err) {
		t.Fatalf("RunSweeper() error = %v, want all %d failures, marked as logged", err, failing)
	}
	if items := len(names(spans)); items != failing+1 {
		t.Errorf("%d traces, want one for each notification and the tick", items)
	}

	lines := traced.lines.With("Anchor worker item failed")
	if len(lines) != 10 || lines[0]["notification_id"] == nil || lines[0]["user_id"] != tracedOwner {
		t.Errorf("%d lines, the first %v", len(lines), lines[0])
	}
	traced.lines.Expect("Anchor sweeper failed for many notifications", map[string]any{"failed_count": 14.0, "unlogged_count": 4.0})

	// The ones left out get their line at the next tick, the others stay quiet.
	if _, err := traced.run(traced.workers.RunSweeper); err == nil {
		t.Error("second RunSweeper() hid the failures")
	}
	if lines := traced.lines.With("Anchor worker item failed"); len(lines) != failing {
		t.Errorf("%d lines after two ticks, want one for each notification", len(lines))
	}

	// They all start to fail for another reason, which is news, but no more lines
	// a tick than before.
	mustExec(t, traced.database, "DELETE FROM anchor_settings")
	for _, want := range []int{failing + 10, 2 * failing, 2 * failing} {
		if _, err := traced.run(traced.workers.RunSweeper); err == nil {
			t.Error("RunSweeper() hid the new failures")
		}
		lines := traced.lines.With("Anchor worker item failed")
		if len(lines) != want || lines[len(lines)-1]["error_kind"] != "settings_not_found" {
			t.Fatalf("%d lines, the last %v, want %d with the new reason", len(lines), lines[len(lines)-1], want)
		}
	}
}

// Hypothesis: a delivery held on a broken connection leaves a trace every minute
// for ever, or none that says why; or keeping it quiet changes when it is tried.
func TestHeldDeliveryIsQuietAndExplained(t *testing.T) {
	for name, test := range map[string]struct {
		hold, release string
		reason, line  string
		level         string
	}{
		"unhealthy connection": {
			"UPDATE delivery_integrations SET connection_health='unhealthy'", "UPDATE delivery_integrations SET connection_health='healthy'",
			"connection_unhealthy", "Anchor queued delivery held because the Pushover connection is unhealthy", "WARN",
		},
		"unreadable credentials": {
			"UPDATE delivery_integrations SET encryption_key_version=2", "UPDATE delivery_integrations SET encryption_key_version=1",
			"credentials_unreadable", "Anchor queued delivery held because its Pushover credentials cannot be read", levelError,
		},
	} {
		t.Run(name, func(t *testing.T) {
			traced := newTracedWorkers(t)
			notification := traced.create("held", model.UrgencyRoutine)
			traced.mustRun(traced.workers.RunSweeper)
			mustExec(t, traced.database, test.hold)

			traces := 0
			for minute := range 61 {
				spans := traced.mustRun(traced.workers.RunDispatcher)
				if len(spans) > 0 {
					traces++
					wantAttributes(t, spanNamed(t, spans, "anchor.delivery"), map[string]string{
						"outcome": "not_sent", "anchor.reason": test.reason, "anchor.notification_id": notification.ID, "user.id": tracedOwner,
					})
				}
				if got := mustCount(t, traced.database, "SELECT COUNT(*) FROM notification_deliveries WHERE state='queued' AND lease_owner IS NULL AND next_attempt_at=$1",
					traced.clock.now.Add(time.Minute).Format("2006-01-02T15:04:05Z")); got != 1 {
					t.Fatalf("minute %d: the delivery is not queued for the next minute", minute)
				}
				traced.clock.now = traced.clock.now.Add(time.Minute)
			}
			if traces != 2 {
				t.Errorf("%d traces in an hour, want the first and the hourly one", traces)
			}
			lines := traced.lines.With(test.line)
			if len(lines) != 2 || lines[0]["level"] != test.level || lines[0]["user_id"] != tracedOwner || lines[0]["reason"] != test.reason ||
				lines[0]["notification_id"] != notification.ID || lines[1]["repeats"] != 59.0 {
				t.Errorf("lines = %v", lines)
			}

			mustExec(t, traced.database, test.release)
			wantAttributes(t, spanNamed(t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery"), map[string]string{"outcome": "accepted"})
			traced.lines.Expect("Anchor held delivery resumed", map[string]any{"held_seconds": 3660.0, "notification_id": notification.ID})
		})
	}
}

// Hypothesis: Pushover has the message, saving that fails, and the only record is
// "notification conflict" with no id; or the failure is logged twice.
func TestSentButNotRecordedIsNamed(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("answered-in-flight", model.UrgencyEmergency)
	traced.mustRun(traced.workers.RunSweeper)
	traced.pushover.onSend = func() {
		// The owner answers while the send is in flight.
		if _, err := traced.anchor.Respond(context.Background(), tracedOwner, notification.ID, "acknowledge", nil, nil); err != nil {
			t.Errorf("Respond() error = %v", err)
		}
	}

	spans, err := traced.run(traced.workers.RunDispatcher)
	if !errors.Is(err, repository.ErrNotificationConflict) || !service.FailureLogged(err) {
		t.Fatalf("RunDispatcher() error = %v, want the conflict, marked as logged", err)
	}
	root := spanNamed(t, spans, "anchor.delivery")
	wantAttributes(t, root, map[string]string{"outcome": "accepted", "error.type": "notification_conflict", "job.outcome": "error"})
	traced.lines.Expect("Anchor delivery sent but not recorded", map[string]any{
		"level": levelError, "notification_id": notification.ID, "user_id": tracedOwner, "receipt_lost": true,
		"error_kind": "notification_conflict", "trace_id": root.SpanContext.TraceID().String(),
	})
	if len(traced.lines.With("Anchor worker item failed")) != 0 {
		t.Error("one failure has two lines")
	}
}

// Hypothesis: a delivery that fails does not say what Pushover did, what set the
// retry, or that it was lost, at a level someone sees.
func TestDeliveryFailuresAreNamed(t *testing.T) {
	traced := newTracedWorkers(t)
	traced.create("failures", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)

	traced.pushover.answer(http.StatusInternalServerError, "{}")
	spans := traced.mustRun(traced.workers.RunDispatcher)
	root := spanNamed(t, spans, "anchor.delivery")
	wantAttributes(t, root, map[string]string{
		"outcome": "retry_scheduled", "anchor.delivery.retry_rule": "backoff", "anchor.delivery.next_attempt_at": "2026-07-04T12:00:05Z",
		"anchor.delivery.claim_order": "most_urgent_first",
	})
	wantAttributes(t, spanNamed(t, spans, "pushover.send"), map[string]string{"http.response.status_code": "500"})
	for _, phase := range []string{"prepare", "store result"} {
		if spanNamed(t, spans, phase).Parent.SpanID() != root.SpanContext.SpanID() {
			t.Errorf("%s is not a step of the delivery", phase)
		}
	}
	traced.lines.Expect("Anchor delivery retry scheduled", map[string]any{"level": "WARN", "user_id": tracedOwner, "retry_rule": "backoff", "clipped": false})

	traced.clock.now = traced.clock.now.Add(5 * time.Second)
	traced.pushover.retryAfter = "90"
	traced.pushover.answer(http.StatusTooManyRequests, "{}")
	wantAttributes(t, spanNamed(t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery"), map[string]string{
		"error.type": "provider_rate_limited", "anchor.delivery.retry_rule": "retry_after", "anchor.delivery.next_attempt_at": "2026-07-04T12:01:35Z",
	})

	traced.clock.now = traced.clock.now.Add(90 * time.Second)
	traced.pushover.answer(http.StatusBadRequest, `{"status":0,"errors":["message is `+markerMessage+`"]}`)
	root = spanNamed(t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery")
	wantAttributes(t, root, map[string]string{"outcome": "failed", "error.type": "invalid_content", "anchor.delivery.attempt": "3"})
	if root.Status.Code != codes.Error || root.Status.Description != "" {
		t.Errorf("status = %v, want an error with no text", root.Status)
	}
	traced.lines.Expect("Anchor delivery failed", map[string]any{"level": levelError, "user_id": tracedOwner, "safe_error": "invalid_content"})
}

// Hypothesis: a recovered lease, the likely cause of a message that came twice,
// does not name its notification.
func TestRecoveredLeaseNamesItsNotification(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("lease", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)
	mustExec(t, traced.database, "UPDATE notification_deliveries SET state='claimed', lease_owner='gone', lease_expires_at=$1", "2026-07-04T11:59:00Z")

	wantAttributes(t, spanNamed(t, traced.mustRun(traced.workers.RunDispatcher), "anchor.delivery"), map[string]string{"anchor.delivery.lease_recovered": "true"})
	traced.lines.Expect("Anchor delivery lease recovered", map[string]any{"level": "WARN", "notification_id": notification.ID, "user_id": tracedOwner})
}

// Hypothesis: each active receipt, asked about every 30 seconds, leaves a trace
// each time; or a changed one does not say what happened and who asked.
func TestReconcilerTracesOnlyChangedReceipts(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("receipt", model.UrgencyEmergency)
	traced.mustRun(traced.workers.RunSweeper)
	traced.mustRun(traced.workers.RunDispatcher)

	if spans := traced.mustRun(traced.workers.RunReceiptReconciler); len(spans) != 0 {
		t.Errorf("an unchanged receipt left %v", names(spans))
	}

	var publicID, deliveryID string
	row := traced.database.QueryRowxContext(context.Background(), "SELECT public_id, id FROM notification_deliveries")
	if err := row.Scan(&publicID, &deliveryID); err != nil {
		t.Fatal(err)
	}

	traced.pushover.receipt = pushoverAcknowledged
	requestTrace := ""
	spans := traced.mustRun(func(ctx context.Context) error {
		ctx, span := telemetry.Tracer().Start(ctx, "POST callback")
		defer span.End()
		requestTrace = span.SpanContext().TraceID().String()

		return traced.workers.ReconcileCallback(ctx, publicID)
	})
	item := spanNamed(t, spans, "anchor.reconciler.receipt")
	wantAttributes(t, item, map[string]string{
		"anchor.notification_id": notification.ID, "anchor.delivery_id": deliveryID, "user.id": tracedOwner, "outcome": "acknowledged",
		"anchor.trigger": "callback", "anchor.request_trace_id": requestTrace, "anchor.notification.state": "acknowledged",
	})
	wantAttributes(t, spanNamed(t, spans, "POST callback"), map[string]string{
		"anchor.delivery_id": deliveryID, "anchor.notification_id": notification.ID,
	})
	check := spanNamed(t, spans, "pushover.receipt")
	if check.SpanContext.TraceID() != item.SpanContext.TraceID() {
		t.Error("the call to Pushover is not in the receipt's trace")
	}
	wantAttributes(t, check, map[string]string{"pushover.acknowledged": "true", "http.response.status_code": "200", "url.path": "", "url.full": ""})
	traced.lines.Expect("Anchor emergency receipt acknowledged", map[string]any{"user_id": tracedOwner, "state": "acknowledged"})
	if text := traced.lines.String() + fmt.Sprint(spans); strings.Contains(text, publicID) {
		t.Error("the callback's credential was recorded")
	}
}

// Hypothesis: an owner's refused token ends the pass with an error nobody can
// attribute, at the level of a fault of Anchor's own.
func TestReconcilerFailureNamesTheReceipt(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("refused", model.UrgencyEmergency)
	traced.mustRun(traced.workers.RunSweeper)
	traced.mustRun(traced.workers.RunDispatcher)
	traced.pushover.receipt = `{"status":0}`

	for range 3 {
		spans, err := traced.run(traced.workers.RunReceiptReconciler)
		if !errors.Is(err, pushover.ErrInvalidContent) || !service.FailureLogged(err) {
			t.Fatalf("RunReceiptReconciler() error = %v, want the refusal, marked as logged", err)
		}
		wantAttributes(t, spanNamed(t, spans, "anchor.reconciler.receipt"), map[string]string{"error.type": "invalid_content"})
	}
	traced.lines.Expect("Anchor worker item failed", map[string]any{
		"level": "WARN", "notification_id": notification.ID, "user_id": tracedOwner, "worker": "receipt_reconciler", "step": "check",
	})
}

// Hypothesis: a receipt that could not be canceled, or was, is reported at every
// pass, or twice.
func TestCanceledReceiptHasOneLine(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("cancel", model.UrgencyEmergency)
	traced.mustRun(traced.workers.RunSweeper)
	traced.mustRun(traced.workers.RunDispatcher)
	if _, err := traced.anchor.Respond(context.Background(), tracedOwner, notification.ID, "acknowledge", nil, nil); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	traced.lines.Expect("Anchor notification answered", map[string]any{
		"notification_id": notification.ID, "user_id": tracedOwner, "action": "acknowledge", "state": "acknowledged", "already_ended": false,
	})

	traced.pushover.answer(http.StatusBadGateway, "")
	wantAttributes(t, spanNamed(t, traced.mustRun(traced.workers.RunReceiptReconciler), "anchor.reconciler.receipt"),
		map[string]string{"outcome": "held", "anchor.reason": "provider_temporary", "anchor.receipt.step": "cancel"})
	if spans := traced.mustRun(traced.workers.RunReceiptReconciler); len(spans) != 0 {
		t.Errorf("a receipt held again left %v", names(spans))
	}
	traced.lines.Expect("Anchor emergency receipt left for the next pass", map[string]any{"level": "WARN", "step": "cancel", "user_id": tracedOwner})

	traced.pushover.answer(http.StatusOK, `{"status":1}`)
	wantAttributes(t, spanNamed(t, traced.mustRun(traced.workers.RunReceiptReconciler), "anchor.reconciler.receipt"), map[string]string{"outcome": "canceled"})
	traced.lines.Expect("Anchor emergency receipt canceled", map[string]any{"notification_id": notification.ID, "user_id": tracedOwner})
}

// Hypothesis: a stop in the middle of work raises errors, or says nothing about
// what was cut off.
func TestInterruptedWorkIsNoError(t *testing.T) {
	traced := newTracedWorkers(t)
	notification := traced.create("stopped", model.UrgencyRoutine)
	traced.mustRun(traced.workers.RunSweeper)

	ctx, stop := context.WithCancel(context.Background())
	traced.pushover.onSend = stop
	traced.pushover.answer(http.StatusInternalServerError, "{}")
	if err := traced.workers.RunDispatcher(ctx); err == nil {
		t.Fatal("RunDispatcher() error = nil after a stop")
	}

	traced.lines.Expect("Anchor worker item interrupted", map[string]any{"level": "INFO", "notification_id": notification.ID})
	for line := range strings.Lines(traced.lines.String()) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatal(err)
		}
		if fields["level"] == levelError {
			t.Errorf("a stop logged an error: %s", line)
		}
	}
}

// Hypothesis: an Automation that a bulk action could not change for an unexpected
// reason is logged nowhere, or a hundred of them write a hundred lines.
func TestBulkActionNamesUnexpectedFailures(t *testing.T) {
	traced := newTracedWorkers(t)
	automation := createScheduledAutomationFor(t, traced.anchor)
	ids := append([]string{"not an id\n"}, slices.Repeat([]string{automation.ID}, 14)...)
	_ = traced.database.Close()

	response := traced.anchor.BulkAutomationAction(context.Background(), tracedOwner, service.BulkAutomationInput{
		Action: service.BulkAutomationPause, AutomationIDs: ids,
	})
	if response.FailedCount != len(ids) {
		t.Fatalf("FailedCount = %d, want %d", response.FailedCount, len(ids))
	}

	lines := traced.lines.With("Anchor automation bulk action failed for one")
	if len(lines) != 10 || lines[0]["level"] != levelError || lines[0]["automation_id"] != "invalid" || lines[1]["automation_id"] != automation.ID {
		t.Errorf("%d lines, the first %v", len(lines), lines[0])
	}
	traced.lines.Expect("Anchor automation bulk action completed", map[string]any{"failed_count": float64(len(ids))})
}

// Hypothesis: a failed connection test, which suspends every delivery of its
// owner, leaves no line and no trace of the call.
func TestConnectionTestIsRecorded(t *testing.T) {
	traced := newTracedWorkers(t)
	server := httptest.NewServer(traced.pushover)
	defer server.Close()
	connection := service.NewPushoverConnectionService(traced.repo, traced.anchor, pushover.NewClient(server.URL, nil), traced.clock)

	traced.pushover.answer(http.StatusBadRequest, `{"status":0,"errors":["application token is invalid"]}`)
	spans, err := traced.run(func(ctx context.Context) error { return connection.Test(ctx, tracedOwner) })
	if !errors.Is(err, pushover.ErrInvalidCredentials) {
		t.Fatalf("Test() error = %v", err)
	}
	wantAttributes(t, spanNamed(t, spans, "pushover.send"), map[string]string{"http.response.status_code": "400", "pushover.accepted": "false"})
	traced.lines.Expect("Pushover connection test failed", map[string]any{"level": "WARN", "user_id": tracedOwner, "safe_error": "invalid_credentials"})

	traced.pushover.answer(http.StatusOK, pushoverAccepts)
	traced.mustRun(func(ctx context.Context) error { return connection.Test(ctx, tracedOwner) })
	traced.lines.Expect("Pushover connection test passed", map[string]any{"level": "INFO", "user_id": tracedOwner})
}
