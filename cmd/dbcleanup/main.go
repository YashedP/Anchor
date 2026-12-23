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
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/logger"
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
)

func main() {
	if err := runMain(); err != nil {
		slog.Error("database cleanup failed", "error", err)
		os.Exit(1)
	}
}

func runMain() error {
	batchSize := flag.Int("batch-size", defaultBatchSize, "maximum rows deleted per resource batch")
	maxBatches := flag.Int("max-batches", defaultMaxBatches, "maximum batches processed per resource")

	flag.Parse()

	if *batchSize <= 0 || *maxBatches <= 0 {
		return service.ErrInvalidDatabaseCleanupLimit
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	logger.Init(cfg.IsDevelopment(), cfg.SentryDSN, cfg.ServiceName, cfg.AppEnv)

	if !cfg.EnvFileLoaded {
		slog.Info("no .env file found, using environment variables")
	}

	// The deferred flush runs last, so the run's trace and metrics are sent.
	shutdownTelemetry := telemetry.Setup(ctx, telemetry.Config{
		ServiceName: cfg.ServiceName,
		Environment: cfg.AppEnv,
		Endpoint:    cfg.OTLPEndpoint,
	})
	defer shutdownTelemetry()

	database, err := db.Init(ctx, cfg.DBDriver, cfg.DBConnection)
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}

	objectStorage, err := storage.NewS3Storage(ctx, cfg)
	if err != nil {
		closeErr := database.Close()
		if closeErr != nil {
			return errors.Join(fmt.Errorf("initialize object storage: %w", err), fmt.Errorf("close database: %w", closeErr))
		}

		return fmt.Errorf("initialize object storage: %w", err)
	}

	objectCleanupService := service.NewObjectCleanupService(
		repository.NewObjectCleanupRepository(database),
		objectStorage,
	)
	cleanupService := service.NewDatabaseCleanupService(
		identity.NewCleanup(store.NewDatabaseCleanupRepository(database)),
		objectCleanupService,
	)
	startedAt := time.Now()

	var result service.DatabaseCleanupResult

	cleanupErr := telemetry.RunJob(ctx, cleanupJobName, func(ctx context.Context, job *telemetry.Job) error {
		var err error

		result, err = cleanupService.Run(ctx, timestamp.Now(), *batchSize, *maxBatches)
		describeCleanup(job, result)

		return err //nolint:wrapcheck // Wrapped below, with the pool's close error.
	}, telemetry.WithJobSpanBudget(cleanupSpanBudget))
	closeErr := database.Close()

	slog.Info(
		"database cleanup run finished",
		"duration_ms", time.Since(startedAt).Milliseconds(),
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
	)

	if cleanupErr != nil && closeErr != nil {
		return errors.Join(cleanupErr, fmt.Errorf("close database: %w", closeErr))
	}

	if cleanupErr != nil {
		return fmt.Errorf("run database cleanup: %w", cleanupErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close database: %w", closeErr)
	}

	return nil
}

// describeCleanup puts what was cleaned on the run's span. A run that found
// nothing expired is idle and leaves no trace.
func describeCleanup(job *telemetry.Job, result service.DatabaseCleanupResult) {
	job.SetAttributes(
		attribute.Int64("cleanup.auth_grants_deleted", result.AuthGrants.Deleted),
		attribute.Int64("cleanup.email_auth_challenges_deleted", result.EmailAuthChallenges.Deleted),
		attribute.Int64("cleanup.sessions_deleted", result.Sessions.Deleted),
		attribute.Int64("cleanup.objects_attempted", result.Objects.Attempted),
		attribute.Int64("cleanup.objects_failed", result.Objects.Failed),
	)

	if result.AuthGrants.Deleted+result.EmailAuthChallenges.Deleted+result.Sessions.Deleted+result.Objects.Attempted == 0 {
		job.Idle()
	}
}
