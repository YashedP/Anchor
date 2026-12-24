//nolint:paralleltest,wsl_v5 // Uses real goose migrations (package-level state); worker steps are grouped tightly.
package repository_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	dbpkg "github.com/YashedP/Anchor/internal/db"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const (
	urgentOwner      = "owner-urgent"
	emergencyTitle   = "emergency"
	routineTitle     = "routine"
	pushoverAccepted = `{"status":1,"request":"request-id","receipt":"receipt-id"}`
)

// urgentDeliveryFixture runs the real workers and Pushover client against a
// local server.
type urgentDeliveryFixture struct {
	database   *sqlx.DB
	repo       repository.AnchorRepository
	anchor     *service.AnchorService
	workers    *service.Workers
	connection *service.PushoverConnectionService
	client     *pushover.Client
	clock      *mutableClock
	// respond answers the next requests; nil accepts them.
	respond http.HandlerFunc
	titles  []string
}

func newUrgentDeliveryFixture(t *testing.T, database *sqlx.DB) *urgentDeliveryFixture {
	t.Helper()

	f := &urgentDeliveryFixture{database: database, clock: &mutableClock{now: repositoryTestNow()}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		f.titles = append(f.titles, r.PostFormValue("title"))
		if f.respond != nil {
			f.respond(w, r)

			return
		}
		_, _ = w.Write([]byte(pushoverAccepted))
	}))
	t.Cleanup(server.Close)

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{7}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	repo := repository.NewAnchorRepository(database)
	client := pushover.NewClient(server.URL, server.Client())
	f.repo = repo
	f.anchor = service.NewAnchorService(repo, cipher, f.clock)
	f.anchor.SetPushoverProvider(client)
	f.connection = service.NewPushoverConnectionService(repo, f.anchor, client, f.clock)
	f.client = client
	f.workers = f.workersWith(repo, repo)
	mustExec(t, database, `INSERT INTO users (id,email,password_hash,created_at) VALUES ($1,$2,$3,$4)`,
		urgentOwner, "urgent@example.com", "password-hash", timestamp.From(f.clock.now))
	configureAnchorOwner(t, f.anchor, urgentOwner)

	return f
}

func (f *urgentDeliveryFixture) notify(t *testing.T, title string, urgency model.Urgency, deadlineSeconds *int) *model.Notification {
	t.Helper()

	notification, _, err := f.anchor.CreateDirectNotification(context.Background(), urgentOwner, service.DirectNotificationInput{
		IdempotencyKey: title, Title: title, Message: "message", InitialUrgency: &urgency, DeadlineSeconds: deadlineSeconds,
	})
	if err != nil {
		t.Fatalf("CreateDirectNotification(%s) error = %v", title, err)
	}

	return notification
}

// workersWith returns workers that reach the database through the given repositories.
func (f *urgentDeliveryFixture) workersWith(
	anchor repository.AnchorRepository, deliveries repository.AnchorDeliveryRepository,
) *service.Workers {
	repo := struct {
		repository.AnchorRepository
		repository.AnchorDeliveryRepository
	}{anchor, deliveries}

	return service.NewWorkers(repo, f.anchor, service.NewResponseTokenService(repo, f.anchor, f.clock),
		f.client, f.clock, "https://anchor.example", "https://anchor-api.example")
}

func (f *urgentDeliveryFixture) sweep(t *testing.T) {
	t.Helper()
	if err := f.workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
}

func (f *urgentDeliveryFixture) dispatch(t *testing.T) {
	t.Helper()
	if err := f.workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher() error = %v", err)
	}
}

func (f *urgentDeliveryFixture) reload(t *testing.T, id string) *model.Notification {
	t.Helper()
	notification, err := f.repo.Notification(context.Background(), urgentOwner, id)
	if err != nil {
		t.Fatalf("Notification() error = %v", err)
	}

	return notification
}

func newPostgresRepositoryTestDB(t *testing.T) *sqlx.DB {
	t.Helper()

	dsn := os.Getenv("GOBOILERPLATE_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("GOBOILERPLATE_POSTGRES_TEST_DSN is not set")
	}
	administrator, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open PostgreSQL: %v", err)
	}
	t.Cleanup(func() { _ = administrator.Close() })
	schema := fmt.Sprintf("anchor_repository_%d", time.Now().UnixNano())
	if _, err := administrator.ExecContext(context.Background(), `CREATE SCHEMA "`+schema+`"`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = administrator.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS "`+schema+`" CASCADE`)
	})
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	database, err := sqlx.Open("pgx", dsn+separator+"search_path="+url.QueryEscape(schema))
	if err != nil {
		t.Fatalf("open PostgreSQL schema: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	repositoryMigrationMu.Lock()
	defer repositoryMigrationMu.Unlock()
	if err := dbpkg.RunMigrations(database.DB, "pgx"); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	return database
}

func deliveryErrorCode(notification *model.Notification) string {
	if notification.LastDeliveryErrorCode == nil {
		return ""
	}

	return *notification.LastDeliveryErrorCode
}

// Hypothesis: an emergency accepted after a routine backlog waits its turn,
// either to be queued by the sweep or to be sent by the dispatcher.
func TestEmergencyGoesBeforeRoutineBacklog(t *testing.T) {
	databases := map[string]func(*testing.T) *sqlx.DB{
		"sqlite":   newRepositoryTestDB,
		"postgres": newPostgresRepositoryTestDB,
	}
	for driver, openDatabase := range databases {
		for _, sweepBeforeEmergency := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s backlog already queued %t", driver, sweepBeforeEmergency), func(t *testing.T) {
				f := newUrgentDeliveryFixture(t, openDatabase(t))
				for index := range 100 {
					f.notify(t, "routine-"+strconv.Itoa(index), model.UrgencyRoutine, nil)
				}
				if sweepBeforeEmergency {
					f.sweep(t)
				}
				f.clock.now = f.clock.now.Add(time.Second)
				f.notify(t, "important", model.UrgencyImportant, nil)
				f.notify(t, emergencyTitle, model.UrgencyEmergency, nil)
				f.sweep(t)

				for range 3 {
					f.dispatch(t)
				}
				if f.titles[0] != emergencyTitle || f.titles[1] != "important" || !strings.HasPrefix(f.titles[2], "routine-") {
					t.Fatalf("send order = %v, want emergency, important, routine", f.titles)
				}
			})
		}
	}
}

// Hypothesis: strict urgency order starves routine work while urgent work
// keeps arriving.
func TestRoutineStillGoesOutDuringEmergencyBacklog(t *testing.T) {
	f := newUrgentDeliveryFixture(t, newRepositoryTestDB(t))
	f.notify(t, routineTitle, model.UrgencyRoutine, nil)
	f.clock.now = f.clock.now.Add(time.Second)
	for index := range 120 {
		f.notify(t, "emergency-"+strconv.Itoa(index), model.UrgencyEmergency, nil)
	}
	f.sweep(t)

	for range 11 {
		f.dispatch(t)
	}
	if f.titles[0] == routineTitle || f.titles[10] != routineTitle {
		t.Fatalf("send order = %v, want ten emergencies and then the routine one", f.titles)
	}
}

// Hypothesis: a 429 loses the alert, or retrying it sends the alert twice.
func TestLimitedDeliveryIsRetriedAndSentOnce(t *testing.T) {
	quota := func(reset time.Duration) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Limit-App-Limit", "10000")
			w.Header().Set("X-Limit-App-Remaining", "0")
			w.Header().Set("X-Limit-App-Reset", strconv.FormatInt(time.Now().Add(reset).Unix(), 10))
			http.Error(w, `{"status":0,"errors":["over quota"]}`, http.StatusTooManyRequests)
		}
	}
	tests := []struct {
		name             string
		respond          http.HandlerFunc
		wantCode         string
		minimum, maximum time.Duration
	}{
		{
			name: "short-term limit",
			respond: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "<html>slow down</html>", http.StatusTooManyRequests)
			},
			wantCode: "provider_rate_limited", minimum: 5 * time.Second, maximum: 5 * time.Second,
		},
		{
			name: "short-term limit with Retry-After",
			respond: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Limit-App-Remaining", "7496")
				w.Header().Set("Retry-After", "90")
				http.Error(w, `{"status":0}`, http.StatusTooManyRequests)
			},
			wantCode: "provider_rate_limited", minimum: 90 * time.Second, maximum: 90 * time.Second,
		},
		{
			name: "exhausted quota", respond: quota(10 * 24 * time.Hour),
			wantCode: "provider_quota_exhausted", minimum: time.Hour, maximum: 66 * time.Minute,
		},
		{
			name: "exhausted quota that resets soon", respond: quota(10 * time.Minute),
			wantCode: "provider_quota_exhausted", minimum: 9 * time.Minute, maximum: 10 * time.Minute,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newUrgentDeliveryFixture(t, newRepositoryTestDB(t))
			f.respond = test.respond
			notification := f.notify(t, emergencyTitle, model.UrgencyEmergency, nil)
			f.sweep(t)
			f.dispatch(t)

			waiting := f.reload(t, notification.ID)
			if waiting.State != model.NotificationActive || waiting.NextDeliveryAttemptAt == nil ||
				deliveryErrorCode(waiting) != test.wantCode {
				t.Fatalf("after 429: state %s, next attempt %v, code %s; want active, scheduled, %s",
					waiting.State, waiting.NextDeliveryAttemptAt, deliveryErrorCode(waiting), test.wantCode)
			}
			if delay := waiting.NextDeliveryAttemptAt.Sub(f.clock.now); delay < test.minimum || delay > test.maximum {
				t.Fatalf("retry delay = %s, want [%s,%s]", delay, test.minimum, test.maximum)
			}

			f.respond = nil
			f.dispatch(t)
			if len(f.titles) != 1 {
				t.Fatalf("requests before the retry is due = %d, want 1", len(f.titles))
			}
			f.clock.now = waiting.NextDeliveryAttemptAt.Time
			for range 3 {
				f.sweep(t)
				f.dispatch(t)
				f.clock.now = f.clock.now.Add(time.Minute)
			}
			if got := f.reload(t, notification.ID).State; got != model.NotificationSent || len(f.titles) != 2 {
				t.Fatalf("after retry: state %s, requests %d; want sent after exactly 2", got, len(f.titles))
			}
		})
	}
}

// Hypothesis: retrying a limited delivery outlives the notification's deadline.
func TestLimitedDeliveryStopsAtDeadline(t *testing.T) {
	f := newUrgentDeliveryFixture(t, newRepositoryTestDB(t))
	f.respond = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}
	deadline := 60
	notification := f.notify(t, emergencyTitle, model.UrgencyEmergency, &deadline)
	f.sweep(t)
	for range deadline {
		f.dispatch(t)
		f.clock.now = f.clock.now.Add(time.Second)
	}
	requests := len(f.titles)
	if requests < 2 {
		t.Fatalf("requests before the deadline = %d, want retries", requests)
	}

	f.respond = nil
	f.dispatch(t)
	f.sweep(t)
	f.dispatch(t)
	if got := f.reload(t, notification.ID).State; got != model.NotificationMissed || len(f.titles) != requests {
		t.Fatalf("after the deadline: state %s, requests %d; want missed, %d", got, len(f.titles), requests)
	}
}

// Hypothesis: one notification the sweep cannot process blocks every later one.
func TestSweepContinuesPastFailingNotification(t *testing.T) {
	f := newUrgentDeliveryFixture(t, newRepositoryTestDB(t))
	poisoned := f.notify(t, "poisoned", model.UrgencyRoutine, nil)
	mustExec(t, f.database, `UPDATE notifications SET configured_timezone='Not/AZone' WHERE id=$1`, poisoned.ID)
	f.clock.now = f.clock.now.Add(time.Second)
	f.notify(t, "healthy", model.UrgencyRoutine, nil)

	sweepErr := f.workers.RunSweeper(context.Background())
	f.dispatch(t)
	if len(f.titles) != 1 || f.titles[0] != "healthy" {
		t.Fatalf("sent = %v, want only the healthy notification", f.titles)
	}
	if sweepErr == nil || !strings.Contains(sweepErr.Error(), poisoned.ID) {
		t.Fatalf("RunSweeper() error = %v, want a failure naming %s", sweepErr, poisoned.ID)
	}
}

// Hypothesis: a failed connection test suspends deliveries even though the
// credentials were never refused.
func TestConnectionTestSuspendsDeliveriesOnlyOnCredentialRefusal(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantErr     error
		wantDeliver bool
	}{
		{name: "server error", status: http.StatusServiceUnavailable, body: `{"status":0}`, wantErr: pushover.ErrTemporary, wantDeliver: true},
		{name: "limited", status: http.StatusTooManyRequests, body: `{"status":0}`, wantErr: pushover.ErrTemporary, wantDeliver: true},
		{name: "refused", status: http.StatusBadRequest, body: `{"status":0,"errors":["application token is invalid"]}`, wantErr: pushover.ErrInvalidCredentials},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newUrgentDeliveryFixture(t, newRepositoryTestDB(t))
			f.respond = func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, test.body, test.status)
			}
			if err := f.connection.Test(context.Background(), urgentOwner); !errors.Is(err, test.wantErr) {
				t.Fatalf("Test() error = %v, want %v", err, test.wantErr)
			}

			f.respond = nil
			f.notify(t, emergencyTitle, model.UrgencyEmergency, nil)
			f.sweep(t)
			f.dispatch(t)
			if delivered := len(f.titles) == 2; delivered != test.wantDeliver {
				t.Fatalf("emergency sent after the test = %t, want %t", delivered, test.wantDeliver)
			}
		})
	}
}
