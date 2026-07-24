package config_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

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
