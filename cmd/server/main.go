package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/logger"
	"github.com/YashedP/Anchor/internal/logger/logtext"
	"github.com/YashedP/Anchor/internal/routes"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

const (
	// Bound request phases so slow or stalled clients cannot hold connections indefinitely.
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 15 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 60 * time.Second
	shutdownTimeout   = 10 * time.Second
)

//	@title						Anchor API
//	@version					1.0.0
//	@description				Private notification orchestration and accountability API.
//	@servers.url				http://localhost:8090/
//	@servers.description		Local development server
//	@securityDefinitions.apikey	SessionCookie
//	@in							cookie
//	@name						access_token
//	@securityDefinitions.apikey	CSRFToken
//	@in							header
//	@name						X-CSRF-Token
//	@securityDefinitions.apikey	BearerAPIKey
//	@in							header
//	@name						Authorization

func main() {
	err := runMain()
	if err != nil {
		slog.Error("server stopped with error", "error_kind", telemetry.ErrorKind(err), "error", logtext.Clean(err))
	}

	logger.Flush()

	if err != nil {
		os.Exit(1)
	}
}

func runMain() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	logger.Init(cfg.IsDevelopment(), cfg.SentryDSN, cfg.ServiceName, cfg.AppEnv)
	vocabulary.Configure()

	if !cfg.EnvFileLoaded {
		slog.InfoContext(ctx, "no .env file found, using environment variables")
	}

	// The deferred flush runs after the server and database have stopped, so
	// spans from the final requests are sent.
	shutdownTelemetry := telemetry.Setup(ctx, telemetry.Config{
		ServiceName: cfg.ServiceName,
		Environment: cfg.AppEnv,
		Endpoint:    cfg.OTLPEndpoint,
	})
	defer shutdownTelemetry()

	application, err := app.New(ctx, cfg)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}

		return fmt.Errorf("initialize app: %w", err)
	}

	handler := routes.SetupRoutes(application)
	application.StartBackground(ctx)

	slog.InfoContext(ctx, "server starting", "version", telemetry.Version(), "port", cfg.Port, "url", cfg.AppURL)

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		// What net/http itself complains about, such as a broken TLS handshake.
		ErrorLog: logger.StdLogger("http server complaint", slog.LevelWarn),
	}

	serveErr := serve(ctx, server, shutdownTimeout)
	closeErr := application.Close()

	switch {
	case serveErr != nil && closeErr != nil:
		return errors.Join(serveErr, fmt.Errorf("close app: %w", closeErr))
	case serveErr != nil:
		return serveErr
	case closeErr != nil:
		return fmt.Errorf("close app: %w", closeErr)
	default:
		slog.InfoContext(ctx, "server stopped", "version", telemetry.Version())

		return nil
	}
}

func serve(ctx context.Context, server *http.Server, timeout time.Duration) error {
	errCh := make(chan error, 1)

	go func() {
		errCh <- server.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}

		return fmt.Errorf("listen and serve: %w", err)
	case <-ctx.Done():
		// Create a fresh new context with a new timeout to finish outstanding requests within that timeout
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()

		// Shutdown intentionally uses a non-canceled child so in-flight requests get the grace period.
		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown server: %w", err)
		}

		err := <-errCh
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("listen and serve after shutdown: %w", err)
		}

		return nil
	}
}
