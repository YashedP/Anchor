package config_test

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"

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
		key := base64.StdEncoding.EncodeToString(make([]byte, 32))

		t.Setenv("APP_ENV", "development")
		t.Setenv("APP_URL", "http://localhost:8090")
		t.Setenv("OAUTH_STATE_ENCRYPTION_KEY", key)
		t.Setenv("API_KEY_PREFIX", "ak")
		t.Setenv("API_KEY_HASH_PEPPER", key)
		t.Setenv("S3_REGION", "us-east-1")
		t.Setenv("S3_BUCKET", "bucket")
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
	t.Setenv("STRIPE_SECRET_KEY", "sk_test_123")
	t.Setenv("STRIPE_WEBHOOK_SECRET", "whsec_test")
	t.Setenv("STRIPE_PRICE_ID_PRO_MONTHLY", "price_pro_monthly")
	t.Setenv("STRIPE_PRICE_ID_PRO_YEARLY", "price_pro_yearly")
	t.Setenv("STRIPE_PRICE_ID_ENTERPRISE_MONTHLY", "price_enterprise_monthly")
	t.Setenv("STRIPE_PRICE_ID_ENTERPRISE_YEARLY", "price_enterprise_yearly")
	t.Setenv("STRIPE_PORTAL_CONFIGURATION_ID", "bpc_test")
	t.Setenv("S3_REGION", "us-east-1")
	t.Setenv("S3_BUCKET", "bucket")
	t.Setenv("S3_ENDPOINT", "https://s3.example.com")
}
