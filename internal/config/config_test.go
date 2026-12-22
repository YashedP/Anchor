package config_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/config"
)

//nolint:paralleltest // These tests intentionally use t.Setenv for process-wide config loading.
func TestLoadStripePortalConfigurationID(t *testing.T) {
	t.Run("loads production portal configuration", func(t *testing.T) {
		setRequiredProductionEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.StripePortalConfigurationID != "bpc_test" {
			t.Fatalf("StripePortalConfigurationID = %q, want bpc_test", cfg.StripePortalConfigurationID)
		}

		if cfg.Sanitized().StripePortalConfigurationID != "" {
			t.Fatal("Sanitized() exposed StripePortalConfigurationID")
		}
	})

	t.Run("requires production portal configuration", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("STRIPE_PORTAL_CONFIGURATION_ID", "")

		_, err := config.Load()
		if !errors.Is(err, config.ErrProductionConfig) || !strings.Contains(err.Error(), "STRIPE_PORTAL_CONFIGURATION_ID") {
			t.Fatalf("Load() error = %v, want missing STRIPE_PORTAL_CONFIGURATION_ID", err)
		}
	})

	t.Run("allows production AWS S3 without custom endpoint", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("S3_ENDPOINT", "")
		t.Setenv("S3_ACCESS_KEY", "aws-access-key")
		t.Setenv("S3_SECRET_KEY", "aws-secret-key")

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.S3Endpoint != "" || cfg.S3Region != "us-east-1" || cfg.S3Bucket != "bucket" {
			t.Fatalf("S3 config = endpoint %q region %q bucket %q", cfg.S3Endpoint, cfg.S3Region, cfg.S3Bucket)
		}
	})
}

//nolint:paralleltest // These tests intentionally use t.Setenv for process-wide config loading.
func TestNewsletterAudienceConfiguration(t *testing.T) {
	t.Run("loads production audience", func(t *testing.T) {
		setRequiredProductionEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.ResendAudienceID != "audience_test" {
			t.Fatalf("ResendAudienceID = %q, want audience_test", cfg.ResendAudienceID)
		}
	})

	t.Run("requires production audience", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("RESEND_AUDIENCE_ID", "")

		_, err := config.Load()
		if !errors.Is(err, config.ErrProductionConfig) || !strings.Contains(err.Error(), "RESEND_AUDIENCE_ID") {
			t.Fatalf("Load() error = %v, want missing RESEND_AUDIENCE_ID", err)
		}
	})

	t.Run("allows empty development audience", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)
		t.Setenv("RESEND_AUDIENCE_ID", "")

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.ResendAudienceID != "" {
			t.Fatalf("ResendAudienceID = %q, want empty", cfg.ResendAudienceID)
		}
	})
}

//nolint:paralleltest // These tests intentionally use t.Setenv for process-wide config loading.
func TestBillingConfiguration(t *testing.T) {
	t.Run("loads enabled production billing", func(t *testing.T) {
		setRequiredProductionEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if !cfg.BillingEnabled {
			t.Fatal("BillingEnabled = false, want true")
		}

		if !cfg.Sanitized().BillingEnabled {
			t.Fatal("Sanitized().BillingEnabled = false, want true")
		}
	})

	t.Run("requires production billing choice", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("BILLING_ENABLED", "")

		_, err := config.Load()
		if !errors.Is(err, config.ErrProductionConfig) || !strings.Contains(err.Error(), "BILLING_ENABLED") {
			t.Fatalf("Load() error = %v, want missing BILLING_ENABLED", err)
		}
	})

	for _, value := range []string{"yes", "TRUE", " true "} {
		t.Run("rejects invalid production billing choice "+value, func(t *testing.T) {
			setRequiredProductionEnv(t)
			t.Setenv("BILLING_ENABLED", value)

			_, err := config.Load()
			if !errors.Is(err, config.ErrInvalidBillingEnabled) {
				t.Fatalf("Load() error = %v, want ErrInvalidBillingEnabled", err)
			}
		})
	}

	t.Run("loads disabled production without Stripe configuration", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("BILLING_ENABLED", "false")
		clearStripeEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.BillingEnabled {
			t.Fatal("BillingEnabled = true, want false")
		}
	})

	t.Run("development defaults to disabled", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)
		t.Setenv("BILLING_ENABLED", "")
		clearStripeEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.BillingEnabled {
			t.Fatal("BillingEnabled = true, want false")
		}
	})

	t.Run("enabled development requires Stripe configuration", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)
		t.Setenv("BILLING_ENABLED", "true")
		clearStripeEnv(t)

		_, err := config.Load()
		if !errors.Is(err, config.ErrProductionConfig) || !strings.Contains(err.Error(), "STRIPE_SECRET_KEY") {
			t.Fatalf("Load() error = %v, want missing Stripe configuration", err)
		}
	})

	t.Run("loads enabled development with Stripe configuration", func(t *testing.T) {
		setRequiredDevelopmentEnv(t)
		t.Setenv("BILLING_ENABLED", "true")
		setStripeEnv(t)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if !cfg.BillingEnabled {
			t.Fatal("BillingEnabled = false, want true")
		}
	})
}

//nolint:paralleltest // These tests intentionally use t.Setenv for process-wide config loading.
func TestStripePriceCatalogValidation(t *testing.T) {
	t.Run("rejects duplicate configured prices", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("STRIPE_PRICE_ID_ENTERPRISE_MONTHLY", "price_pro_monthly")

		_, err := config.Load()
		if !errors.Is(err, config.ErrDuplicateStripePrice) {
			t.Fatalf("Load() error = %v, want ErrDuplicateStripePrice", err)
		}
	})

	t.Run("loads trimmed historical price lists", func(t *testing.T) {
		setRequiredProductionEnv(t)
		t.Setenv("STRIPE_HISTORICAL_PRICE_IDS_PRO_MONTHLY", " price_pro_monthly_v1, ,price_pro_monthly_v2 ")
		t.Setenv("STRIPE_HISTORICAL_PRICE_IDS_ENTERPRISE_YEARLY", "price_enterprise_yearly_v1")

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if got := cfg.StripeHistoricalPriceIDsProMonthly; !slices.Equal(got, []string{"price_pro_monthly_v1", "price_pro_monthly_v2"}) {
			t.Fatalf("StripeHistoricalPriceIDsProMonthly = %#v", got)
		}

		if got := cfg.StripeHistoricalPriceIDsEnterpriseYearly; !slices.Equal(got, []string{"price_enterprise_yearly_v1"}) {
			t.Fatalf("StripeHistoricalPriceIDsEnterpriseYearly = %#v", got)
		}

		if len(cfg.Sanitized().StripeHistoricalPriceIDsProMonthly) != 0 {
			t.Fatal("Sanitized() exposed historical Stripe Price IDs")
		}
	})

	duplicateTests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "within a historical list",
			env: map[string]string{
				"STRIPE_HISTORICAL_PRICE_IDS_PRO_MONTHLY": "price_pro_monthly_v1,price_pro_monthly_v1",
			},
		},
		{
			name: "between current and historical prices",
			env: map[string]string{
				"STRIPE_HISTORICAL_PRICE_IDS_PRO_MONTHLY": "price_pro_monthly",
			},
		},
		{
			name: "across historical mappings",
			env: map[string]string{
				"STRIPE_HISTORICAL_PRICE_IDS_PRO_MONTHLY":        "price_shared",
				"STRIPE_HISTORICAL_PRICE_IDS_ENTERPRISE_MONTHLY": "price_shared",
			},
		},
	}

	for _, tt := range duplicateTests {
		t.Run("rejects duplicates "+tt.name, func(t *testing.T) {
			setRequiredProductionEnv(t)

			for key, value := range tt.env {
				t.Setenv(key, value)
			}

			_, err := config.Load()
			if !errors.Is(err, config.ErrDuplicateStripePrice) {
				t.Fatalf("Load() error = %v, want ErrDuplicateStripePrice", err)
			}
		})
	}

	t.Run("allows an empty development catalog", func(t *testing.T) {
		cfg := &config.Config{
			AppEnv:      "development",
			AppURL:      "http://localhost:8090",
			FrontendURL: "http://localhost:3000",
		}

		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() error = %v, want nil", err)
		}
	})
}

func setRequiredProductionEnv(t *testing.T) {
	t.Helper()

	key := base64.StdEncoding.EncodeToString(make([]byte, 32))

	t.Setenv("APP_ENV", "production")
	t.Setenv("APP_URL", "https://api.example.com")
	t.Setenv("FRONTEND_URL", "https://app.example.com")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://app.example.com")
	t.Setenv("OAUTH_STATE_ENCRYPTION_KEY", key)
	t.Setenv("API_KEY_PREFIX", "ak")
	t.Setenv("API_KEY_HASH_PEPPER", key)
	t.Setenv("RESEND_API_KEY", "resend_test")
	t.Setenv("RESEND_AUDIENCE_ID", "audience_test")
	t.Setenv("BILLING_ENABLED", "true")
	setStripeEnv(t)
	t.Setenv("S3_REGION", "us-east-1")
	t.Setenv("S3_BUCKET", "bucket")
	t.Setenv("S3_ENDPOINT", "https://s3.example.com")
	t.Setenv("ACCESS_TOKEN_SIGNING_KEY", "configured-signing-key-pem")
}

func setStripeEnv(t *testing.T) {
	t.Helper()

	t.Setenv("STRIPE_SECRET_KEY", "sk_test_123")
	t.Setenv("STRIPE_WEBHOOK_SECRET", "whsec_test")
	t.Setenv("STRIPE_PRICE_ID_PRO_MONTHLY", "price_pro_monthly")
	t.Setenv("STRIPE_PRICE_ID_PRO_YEARLY", "price_pro_yearly")
	t.Setenv("STRIPE_PRICE_ID_ENTERPRISE_MONTHLY", "price_enterprise_monthly")
	t.Setenv("STRIPE_PRICE_ID_ENTERPRISE_YEARLY", "price_enterprise_yearly")
	t.Setenv("STRIPE_PORTAL_CONFIGURATION_ID", "bpc_test")
}

func setRequiredDevelopmentEnv(t *testing.T) {
	t.Helper()

	key := base64.StdEncoding.EncodeToString(make([]byte, 32))

	t.Setenv("APP_ENV", "development")
	t.Setenv("APP_URL", "http://localhost:8090")
	t.Setenv("OAUTH_STATE_ENCRYPTION_KEY", key)
	t.Setenv("API_KEY_PREFIX", "ak")
	t.Setenv("API_KEY_HASH_PEPPER", key)
	t.Setenv("S3_REGION", "us-east-1")
	t.Setenv("S3_BUCKET", "bucket")
}

func clearStripeEnv(t *testing.T) {
	t.Helper()

	for _, key := range []string{
		"STRIPE_SECRET_KEY",
		"STRIPE_WEBHOOK_SECRET",
		"STRIPE_PRICE_ID_PRO_MONTHLY",
		"STRIPE_PRICE_ID_PRO_YEARLY",
		"STRIPE_PRICE_ID_ENTERPRISE_MONTHLY",
		"STRIPE_PRICE_ID_ENTERPRISE_YEARLY",
		"STRIPE_PORTAL_CONFIGURATION_ID",
	} {
		t.Setenv(key, "")
	}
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
