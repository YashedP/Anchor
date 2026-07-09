//nolint:paralleltest,wsl_v5 // Migration-backed concurrency tests intentionally share serialized database state.
package repository_test

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	dbpkg "github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/repository"
)

func TestRateLimitRepositoryPersistsRollingWindowAcrossInstances(t *testing.T) {
	database := newRepositoryTestDB(t)
	first := repository.NewRateLimitRepository(database)
	second := repository.NewRateLimitRepository(database)
	now := repositoryTestNow()

	for attempt := 1; attempt <= 2; attempt++ {
		result, err := first.Reserve(context.Background(), []string{"ip-hash", "email-hash"}, 2, time.Minute, now)
		if err != nil {
			t.Fatalf("Reserve() attempt %d error = %v", attempt, err)
		}
		if !result.Allowed || result.Remaining != 2-attempt {
			t.Fatalf("Reserve() attempt %d = %#v", attempt, result)
		}
	}

	denied, err := second.Reserve(context.Background(), []string{"ip-hash", "email-hash"}, 2, time.Minute, now)
	if err != nil {
		t.Fatalf("second instance Reserve() error = %v", err)
	}
	if denied.Allowed || denied.Remaining != 0 || denied.ResetAfter <= 0 {
		t.Fatalf("second instance Reserve() = %#v, want denied persisted state", denied)
	}

	rolled, err := second.Reserve(context.Background(), []string{"ip-hash", "email-hash"}, 2, time.Minute, now.Add(time.Minute+time.Second))
	if err != nil {
		t.Fatalf("rolled Reserve() error = %v", err)
	}
	if !rolled.Allowed || rolled.Remaining != 1 {
		t.Fatalf("rolled Reserve() = %#v, want new rolling window", rolled)
	}
}

func TestRateLimitRepositoryConcurrentReservationsAreAtomic(t *testing.T) {
	database := newRepositoryTestDB(t)
	assertConcurrentRateLimit(t, database)
}

func TestRateLimitRepositoryPostgresConcurrency(t *testing.T) {
	dsn := os.Getenv("GOBOILERPLATE_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("GOBOILERPLATE_POSTGRES_TEST_DSN is not set")
	}

	database, err := sqlx.Connect("pgx", dsn)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := dbpkg.RunMigrations(database.DB, "pgx"); err != nil {
		t.Fatalf("RunMigrations(postgres) error = %v", err)
	}
	assertConcurrentRateLimit(t, database)
}

func assertConcurrentRateLimit(t *testing.T, database *sqlx.DB) {
	t.Helper()

	const (
		limit    = 5
		attempts = 20
	)
	key := "concurrent-" + uuid.NewString()
	now := repositoryTestNow()
	var (
		allowed   atomic.Int64
		waitGroup sync.WaitGroup
	)

	for range attempts {
		waitGroup.Go(func() {
			result, err := repository.NewRateLimitRepository(database).Reserve(context.Background(), []string{key}, limit, time.Minute, now)
			if err != nil {
				t.Errorf("Reserve() error = %v", err)

				return
			}
			if result.Allowed {
				allowed.Add(1)
			}
		})
	}
	waitGroup.Wait()

	if got := allowed.Load(); got != limit {
		t.Fatalf("allowed reservations = %d, want exactly %d", got, limit)
	}
}
