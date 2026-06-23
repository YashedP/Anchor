//nolint:testpackage // Package-local tests exercise configuration validation directly.
package config

import (
	"strings"
	"testing"
)

func TestConfigValidateEnvironmentAndS3Credentials(t *testing.T) {
	t.Parallel()

	validDevelopment := Config{
		AppEnv: "development",
		AppURL: "http://localhost:8090",
	}
	if err := validDevelopment.Validate(); err != nil {
		t.Fatalf("validate development config: %v", err)
	}

	tests := []struct {
		name      string
		cfg       Config
		wantError string
	}{
		{
			name:      "missing environment",
			cfg:       Config{AppURL: "http://localhost:8090"},
			wantError: "APP_ENV",
		},
		{
			name:      "unsupported environment",
			cfg:       Config{AppEnv: "prod", AppURL: "https://example.com"},
			wantError: "APP_ENV",
		},
		{
			name:      "missing app url",
			cfg:       Config{AppEnv: "development"},
			wantError: "APP_URL",
		},
		{
			name: "partial static credentials",
			cfg: Config{
				AppEnv:      "development",
				AppURL:      "http://localhost:8090",
				S3AccessKey: "access",
			},
			wantError: "provided together",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := test.cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error = %v, want containing %q", err, test.wantError)
			}
		})
	}
}

func TestProductionAllowsWorkloadIdentity(t *testing.T) {
	t.Parallel()

	cfg := Config{
		AppEnv:                         "production",
		AppURL:                         "https://example.com",
		ResendAPIKey:                   "resend",
		StripeSecretKey:                "stripe",
		StripeWebhookSecret:            "webhook",
		StripePriceIDProMonthly:        "price",
		StripePriceIDProYearly:         "price",
		StripePriceIDEnterpriseMonthly: "price",
		StripePriceIDEnterpriseYearly:  "price",
		S3Region:                       "us-east-1",
		S3Bucket:                       "bucket",
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("production config without static S3 keys should be valid: %v", err)
	}
}
