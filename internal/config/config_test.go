package config_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/config"
)

//nolint:paralleltest // These tests intentionally use t.Setenv.
func TestLoadAnchorConfiguration(t *testing.T) {
	t.Run("loads production configuration", func(t *testing.T) {
		setRequiredProductionEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.AppName != "Anchor" || cfg.DBDriver != "pgx" {
			t.Fatalf("loaded config = %q/%q", cfg.AppName, cfg.DBDriver)
		}
		if len(cfg.AnchorDataEncryptionKey) != 32 || cfg.AnchorDataEncryptionKeyVersion != 2 {
			t.Fatal("Anchor data encryption configuration was not loaded")
		}
		if len(cfg.Sanitized().AnchorDataEncryptionKey) != 0 || cfg.Sanitized().ResendAPIKey != "" {
			t.Fatal("Sanitized() exposed credentials")
		}
	})

	t.Run("requires production email provider", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("RESEND_API_KEY", "")

		_, err := config.Load()
		if !errors.Is(err, config.ErrProductionConfig) || !strings.Contains(err.Error(), "RESEND_API_KEY") {
			t.Fatalf("Load() error = %v, want missing RESEND_API_KEY", err)
		}
	})

	t.Run("development needs no external provider", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.PushoverAPIURL != "https://api.pushover.net" {
			t.Fatalf("PushoverAPIURL = %q", cfg.PushoverAPIURL)
		}
	})
}

func setRequiredProductionEnv(t *testing.T) {
	t.Helper()
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("APP_NAME", "Anchor")
	t.Setenv("APP_ENV", "production")
	t.Setenv("APP_URL", "https://api.example.com")
	t.Setenv("FRONTEND_URL", "https://app.example.com")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://app.example.com")
	t.Setenv("OAUTH_STATE_ENCRYPTION_KEY", key)
	t.Setenv("API_KEY_PREFIX", "anchor")
	t.Setenv("API_KEY_HASH_PEPPER", key)
	t.Setenv("ANCHOR_DATA_ENCRYPTION_KEY", key)
	t.Setenv("ANCHOR_DATA_ENCRYPTION_KEY_VERSION", "2")
	t.Setenv("RESEND_API_KEY", "resend_test")
	t.Setenv("DB_DRIVER", "pgx")
	t.Setenv("DB_CONNECTION", "postgres://anchor:password@db/anchor")
	t.Setenv("ACCESS_TOKEN_SIGNING_KEY", "configured-signing-key-pem")
}

func setRequiredDevelopmentEnv(t *testing.T) {
	t.Helper()
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("APP_ENV", "development")
	t.Setenv("APP_URL", "http://localhost:8090")
	t.Setenv("FRONTEND_URL", "http://localhost:3000")
	t.Setenv("OAUTH_STATE_ENCRYPTION_KEY", key)
	t.Setenv("API_KEY_PREFIX", "anchor")
	t.Setenv("API_KEY_HASH_PEPPER", key)
	t.Setenv("ANCHOR_DATA_ENCRYPTION_KEY", key)
}

//nolint:paralleltest // These tests intentionally use t.Setenv for process-wide config loading.
func TestAccessTokenKeyConfiguration(t *testing.T) {
	t.Run("production refuses to start without a signing key", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("ACCESS_TOKEN_SIGNING_KEY", "")

		_, err := config.Load()
		if !errors.Is(err, config.ErrProductionConfig) || !strings.Contains(err.Error(), "ACCESS_TOKEN_SIGNING_KEY") {
			t.Fatalf("Load() error = %v, want missing ACCESS_TOKEN_SIGNING_KEY", err)
		}
	})

	t.Run("development may omit the signing key", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if len(cfg.AccessTokenSigningKey) != 0 || cfg.AccessTokenExpiry != 5*time.Minute {
			t.Fatalf("access token config = key %d bytes, ttl %s", len(cfg.AccessTokenSigningKey), cfg.AccessTokenExpiry)
		}
	})

	t.Run("reads keys from files and keeps them out of sanitized config", func(t *testing.T) {
		setRequiredProductionEnv(t)

		dir := t.TempDir()
		signingPath := filepath.Join(dir, "signing.pem")
		verificationPath := filepath.Join(dir, "verification.pem")

		if err := os.WriteFile(signingPath, []byte("signing-from-file"), 0o600); err != nil {
			t.Fatalf("write signing key: %v", err)
		}

		if err := os.WriteFile(verificationPath, []byte("verification-from-file"), 0o600); err != nil {
			t.Fatalf("write verification keys: %v", err)
		}

		t.Setenv("ACCESS_TOKEN_SIGNING_KEY", "")
		t.Setenv("ACCESS_TOKEN_SIGNING_KEY_FILE", signingPath)
		t.Setenv("ACCESS_TOKEN_VERIFICATION_KEYS_FILE", verificationPath)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if string(cfg.AccessTokenSigningKey) != "signing-from-file" || string(cfg.AccessTokenVerificationKeys) != "verification-from-file" {
			t.Fatalf("keys = %q / %q", cfg.AccessTokenSigningKey, cfg.AccessTokenVerificationKeys)
		}

		sanitized := cfg.Sanitized()
		if sanitized.AccessTokenSigningKey != nil || sanitized.AccessTokenVerificationKeys != nil {
			t.Fatal("Sanitized() exposed access-token keys")
		}
	})

	t.Run("rejects a value and a file for the same key", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("ACCESS_TOKEN_SIGNING_KEY_FILE", filepath.Join(t.TempDir(), "signing.pem"))

		if _, err := config.Load(); !errors.Is(err, config.ErrConflictingKeySource) {
			t.Fatalf("Load() error = %v, want ErrConflictingKeySource", err)
		}
	})

	t.Run("reports an unreadable key file without its contents", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("ACCESS_TOKEN_SIGNING_KEY", "")
		t.Setenv("ACCESS_TOKEN_SIGNING_KEY_FILE", filepath.Join(t.TempDir(), "missing.pem"))

		if _, err := config.Load(); !errors.Is(err, config.ErrAccessTokenKeyFile) {
			t.Fatalf("Load() error = %v, want ErrAccessTokenKeyFile", err)
		}
	})

	t.Run("rejects an access token that outlives its session", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)
		t.Setenv("SESSION_EXPIRY", "1m")
		t.Setenv("ACCESS_TOKEN_EXPIRY", "2m")

		if _, err := config.Load(); !errors.Is(err, config.ErrInvalidAccessTokenTTL) {
			t.Fatalf("Load() error = %v, want ErrInvalidAccessTokenTTL", err)
		}
	})
}

func TestAccessTokenLifetimeBounds(t *testing.T) {
	// Hypothesis: a lifetime outside [30s, 15m] starts the server, so tokens
	// outlive revocation for hours or expire inside the refresh grace window.
	for _, value := range []string{"0s", "-5m", "1s", "29s", "29999ms", "15m1s", "16m", "1h", "24h"} {
		t.Run("rejects an access-token lifetime of "+value, func(t *testing.T) {
			setRequiredDevelopmentEnv(t)
			t.Setenv("ACCESS_TOKEN_EXPIRY", value)

			if _, err := config.Load(); !errors.Is(err, config.ErrInvalidAccessTokenTTL) {
				t.Fatalf("Load(ACCESS_TOKEN_EXPIRY=%s) error = %v, want ErrInvalidAccessTokenTTL", value, err)
			}
		})
	}

	for value, want := range map[string]time.Duration{"30s": 30 * time.Second, "5m": 5 * time.Minute, "15m": 15 * time.Minute} {
		t.Run("accepts an access-token lifetime of "+value, func(t *testing.T) {
			setRequiredDevelopmentEnv(t)
			t.Setenv("ACCESS_TOKEN_EXPIRY", value)

			cfg, err := config.Load()
			if err != nil {
				t.Fatalf("Load(ACCESS_TOKEN_EXPIRY=%s) error = %v", value, err)
			}

			if cfg.AccessTokenExpiry != want {
				t.Fatalf("AccessTokenExpiry = %s, want %s", cfg.AccessTokenExpiry, want)
			}
		})
	}
}

//nolint:paralleltest // Replaces the process-wide slog default and uses t.Setenv.
func TestLoadLogsNothingBeforeLoggerSetup(t *testing.T) {
	setRequiredDevelopmentEnv(t)

	var output bytes.Buffer

	previous := slog.Default()

	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.EnvFileLoaded {
		t.Fatal("EnvFileLoaded = true, want false: the package directory has no .env file")
	}

	if output.Len() != 0 {
		t.Fatalf("Load() logged before logger.Init: %q", output.String())
	}
}

func TestMonitoringConfiguration(t *testing.T) {
	t.Run("defaults the service name from APP_NAME with export off", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)
		t.Setenv("APP_NAME", "Law of 100")
		t.Setenv("OTEL_SERVICE_NAME", "")
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.ServiceName != "law-of-100" || cfg.OTLPEndpoint != "" {
			t.Fatalf("ServiceName = %q, OTLPEndpoint = %q, want law-of-100 and empty", cfg.ServiceName, cfg.OTLPEndpoint)
		}
	})

	t.Run("reads the standard OpenTelemetry variables", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)
		t.Setenv("OTEL_SERVICE_NAME", "suzu-worker")
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://otelcol-agent:4318")

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.ServiceName != "suzu-worker" || cfg.OTLPEndpoint != "http://otelcol-agent:4318" {
			t.Fatalf("ServiceName = %q, OTLPEndpoint = %q", cfg.ServiceName, cfg.OTLPEndpoint)
		}

		if sanitized := cfg.Sanitized(); sanitized.OTLPEndpoint != "" {
			t.Fatal("Sanitized() exposed OTLPEndpoint")
		}
	})
}
