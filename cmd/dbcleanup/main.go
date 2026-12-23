package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/logger"
	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	defaultBatchSize  = 500
	defaultMaxBatches = 10

	cleanupJobName = "database cleanup"
	// cleanupSpanBudget keeps the trace readable: object cleanup runs
	// statements for each object.
	cleanupSpanBudget = 200
	// One run can delete 5,000 objects. A hundred show the pace, and the last
	// twenty wait for a deletion that failed or was slow.
	cleanupClientSpanBudget  = 100
	cleanupClientSpanReserve = 20

	// How a run ended, on its last line: the words of the metric job.runs.
	outcomeOK          = "ok"
	outcomeIdle        = "idle"
	outcomeError       = "error"
	outcomeInterrupted = "interrupted"
)

func main() {
	err := runMain()

	logger.Flush()

	if err != nil {
		// Logged with its trace, inside the run.
		os.Exit(1)
	}
}

func runMain() error {
	batchSize := flag.Int("batch-size", defaultBatchSize, "maximum rows deleted per resource batch")
	maxBatches := flag.Int("max-batches", defaultMaxBatches, "maximum batches processed per resource")

	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, cfgErr := config.Load()

	monitoring := cfg
	if cfgErr != nil {
		monitoring = config.Monitoring()
	}

	logger.Init(monitoring.IsDevelopment(), monitoring.SentryDSN, monitoring.ServiceName, monitoring.AppEnv)

	if cfgErr == nil && !cfg.EnvFileLoaded {
		slog.InfoContext(ctx, "no .env file found, using environment variables")
	}

	// The deferred flush runs last, so the run's trace and metrics are sent.
	shutdownTelemetry := telemetry.Setup(ctx, telemetry.Config{
		ServiceName: monitoring.ServiceName,
		Environment: monitoring.AppEnv,
		Endpoint:    monitoring.OTLPEndpoint,
	})
	defer shutdownTelemetry()

	return runJob(ctx, *batchSize, *maxBatches, func(ctx context.Context) (cleaner, func() error, error) {
		if cfgErr != nil {
			return nil, nil, fmt.Errorf("load configuration: %w", cfgErr)
		}

		return openCleanup(ctx, cfg)
	})
}

// cleaner is the work itself, apart from what it needs to start.
type cleaner interface {
	Run(ctx context.Context, expiredAt timestamp.Time, batchSize, maxBatches int) (service.DatabaseCleanupResult, error)
}

var _ cleaner = (*service.DatabaseCleanupService)(nil)

// runJob is the whole command as one job: a configuration, database or storage
// that is not there fails the run like the cleanup itself does, and is logged
// inside its trace.
func runJob(ctx context.Context, batchSize, maxBatches int, open func(context.Context) (cleaner, func() error, error)) error {
	return telemetry.RunJob(ctx, cleanupJobName, func(ctx context.Context, job *telemetry.Job) error { //nolint:wrapcheck // The run's own error.
		job.SetAttributes(
			attribute.Int("cleanup.batch_size", batchSize),
			attribute.Int("cleanup.max_batches", maxBatches),
		)

		startedAt := time.Now()

		if batchSize <= 0 || maxBatches <= 0 {
			logNotRun(ctx, service.ErrInvalidDatabaseCleanupLimit)

			return service.ErrInvalidDatabaseCleanupLimit
		}

		cleanup, closePool, err := open(ctx)
		if err != nil {
			logNotRun(ctx, err)

			return err
		}

		result, err := cleanup.Run(ctx, timestamp.Now(), batchSize, maxBatches)

		describeCleanup(job, result)
		recordCleanup(ctx, result)
		logCleanup(ctx, result, time.Since(startedAt), err)

		return finish(ctx, err, closePool())
	},
		telemetry.WithJobSpanBudget(cleanupSpanBudget),
		telemetry.WithJobClientSpanBudget(cleanupClientSpanBudget, cleanupClientSpanReserve),
		decision.PerJob("job"),
	)
}

// openCleanup builds the cleanup from the configuration, and returns with it the
// function that closes its database.
func openCleanup(ctx context.Context, cfg *config.Config) (*service.DatabaseCleanupService, func() error, error) {
	database, err := db.Init(ctx, cfg.DBDriver, cfg.DBConnection)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize database: %w", err)
	}

	objectStorage, err := storage.NewS3Storage(ctx, cfg)
	if err != nil {
		if closeErr := database.Close(); closeErr != nil {
			return nil, nil, errors.Join(fmt.Errorf("initialize object storage: %w", err), fmt.Errorf("close database: %w", closeErr))
		}

		return nil, nil, fmt.Errorf("initialize object storage: %w", err)
	}

	objectCleanupService := service.NewObjectCleanupService(
		repository.NewObjectCleanupRepository(database),
		objectStorage,
	)

	return service.NewDatabaseCleanupService(
		identity.NewCleanup(store.NewDatabaseCleanupRepository(database)),
		objectCleanupService,
	), database.Close, nil
}

// logNotRun logs why the cleanup could not start.
func logNotRun(ctx context.Context, err error) {
	if errors.Is(ctx.Err(), context.Canceled) {
		slog.InfoContext(ctx, "database cleanup interrupted", "outcome", outcomeInterrupted, "error", logtext.Error(err))

		return
	}

	slog.ErrorContext(ctx, "database cleanup did not run", "outcome", outcomeError, "error_kind", telemetry.ErrorKind(err), "error", logtext.Clean(err))
}

// finish is the run's error once the pool was closed. The cleanup's own was
// logged already; a close that failed is logged here.
func finish(ctx context.Context, cleanupErr, closeErr error) error {
	if closeErr == nil {
		return cleanupErr
	}

	slog.ErrorContext(ctx, "database pool not closed after a cleanup", "outcome", outcomeError, "error_kind", telemetry.ErrorKind(closeErr), "error", logtext.Clean(closeErr))

	return errors.Join(cleanupErr, fmt.Errorf("close database: %w", closeErr))
}

// describeCleanup puts what was cleaned on the run's span. A run that found
// nothing expired is idle and leaves no trace.
func describeCleanup(job *telemetry.Job, result service.DatabaseCleanupResult) {
	job.SetAttributes(
		attribute.Int64("cleanup.auth_grants_deleted", result.AuthGrants.Deleted),
		attribute.Int64("cleanup.email_auth_challenges_deleted", result.EmailAuthChallenges.Deleted),
		attribute.Int64("cleanup.sessions_deleted", result.Sessions.Deleted),
		attribute.Int64("cleanup.objects_attempted", result.Objects.Attempted),
		attribute.Int64("cleanup.objects_deleted", result.Objects.Deleted),
		attribute.Int64("cleanup.objects_failed", result.Objects.Failed),
		attribute.Bool("cleanup.auth_grants_limit_reached", result.AuthGrants.BatchLimitReached),
		attribute.Bool("cleanup.email_auth_challenges_limit_reached", result.EmailAuthChallenges.BatchLimitReached),
		attribute.Bool("cleanup.sessions_limit_reached", result.Sessions.BatchLimitReached),
		attribute.Bool("cleanup.objects_limit_reached", result.Objects.BatchLimitReached),
	)

	if foundNothing(result) {
		job.Idle()
	}
}

func foundNothing(result service.DatabaseCleanupResult) bool {
	return result.AuthGrants.Deleted+result.EmailAuthChallenges.Deleted+result.Sessions.Deleted+result.Objects.Attempted == 0
}

// recordCleanup notes what the run left for the next one. The run's own line has
// the same facts, so the notes write none.
func recordCleanup(ctx context.Context, result service.DatabaseCleanupResult) {
	for _, resource := range []struct {
		name    string
		limited bool
	}{
		{"auth_grants", result.AuthGrants.BatchLimitReached},
		{"email_auth_challenges", result.EmailAuthChallenges.BatchLimitReached},
		{"sessions", result.Sessions.BatchLimitReached},
		{"objects", result.Objects.BatchLimitReached},
	} {
		if resource.limited {
			decision.Record(ctx, decision.New(decision.FollowupSkipped, "cleanup_limit_reached",
				decision.Name("resource", resource.name)).LoggedElsewhere())
		}
	}

	if result.Objects.Failed > 0 {
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "object_deletion_put_off",
			decision.Int("count", int(result.Objects.Failed))).LoggedElsewhere())
	}
}

// logCleanup logs the run's one line, inside its trace: how the run ended, what
// was deleted, and for a run that failed or was stopped, which may have deleted
// something first, why it ended.
func logCleanup(ctx context.Context, result service.DatabaseCleanupResult, elapsed time.Duration, err error) {
	attrs := []any{
		"duration_ms", elapsed.Milliseconds(),
		"auth_grants_deleted", result.AuthGrants.Deleted,
		"auth_grants_limit_reached", result.AuthGrants.BatchLimitReached,
		"email_auth_challenges_deleted", result.EmailAuthChallenges.Deleted,
		"email_auth_challenges_limit_reached", result.EmailAuthChallenges.BatchLimitReached,
		"sessions_deleted", result.Sessions.Deleted,
		"sessions_limit_reached", result.Sessions.BatchLimitReached,
		"objects_attempted", result.Objects.Attempted,
		"objects_deleted", result.Objects.Deleted,
		"objects_failed", result.Objects.Failed,
		"objects_limit_reached", result.Objects.BatchLimitReached,
	}

	switch {
	case err == nil && foundNothing(result):
		slog.InfoContext(ctx, "database cleanup run finished", append(attrs, "outcome", outcomeIdle)...)
	case err == nil:
		slog.InfoContext(ctx, "database cleanup run finished", append(attrs, "outcome", outcomeOK)...)
	case errors.Is(ctx.Err(), context.Canceled):
		// The next run does the rest.
		slog.InfoContext(ctx, "database cleanup interrupted", append(attrs, "outcome", outcomeInterrupted, "error", logtext.Error(err))...)
	default:
		slog.ErrorContext(ctx, "database cleanup failed", append(attrs, "outcome", outcomeError, "error_kind", telemetry.ErrorKind(err), "error", logtext.Clean(err))...)
	}
}
