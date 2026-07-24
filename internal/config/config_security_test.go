package config_test

import (
	"errors"
	"testing"

	"github.com/YashedP/Anchor/internal/config"
)

func TestConfigValidatesAuthenticationBaseURLs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		appEnv      string
		appURL      string
		frontendURL string
		wantErr     error
	}{
		{name: "development HTTP", appEnv: "development", appURL: "http://localhost:8090/", frontendURL: "http://localhost:3000/"},
		{name: "production HTTPS", appEnv: "production", appURL: "https://api.example.com/", frontendURL: "https://app.example.com/"},
		{name: "production backend HTTP", appEnv: "production", appURL: "http://api.example.com", frontendURL: "https://app.example.com", wantErr: config.ErrInvalidAppURL},
		{name: "production frontend HTTP", appEnv: "production", appURL: "https://api.example.com", frontendURL: "http://app.example.com", wantErr: config.ErrInvalidFrontendURL},
		{name: "backend path", appEnv: "development", appURL: "https://api.example.com/base", frontendURL: "https://app.example.com", wantErr: config.ErrInvalidAppURL},
		{name: "frontend query", appEnv: "development", appURL: "https://api.example.com", frontendURL: "https://app.example.com?next=/", wantErr: config.ErrInvalidFrontendURL},
		{name: "backend credentials", appEnv: "development", appURL: "https://user:pass@api.example.com", frontendURL: "https://app.example.com", wantErr: config.ErrInvalidAppURL}, //nolint:gosec // Deliberately invalid credential-bearing URL fixture.
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg := &config.Config{AppEnv: test.appEnv, AppURL: test.appURL, FrontendURL: test.frontendURL}

			err := cfg.Validate()
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("Validate() error = %v, want %v", err, test.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("Validate() error = %v", err)
			}

			if cfg.AppURL[len(cfg.AppURL)-1] == '/' || cfg.FrontendURL[len(cfg.FrontendURL)-1] == '/' {
				t.Fatalf("normalized URLs = %q/%q, want no trailing slash", cfg.AppURL, cfg.FrontendURL)
			}
		})
	}
}

func TestConfigRequiresProductionPushoverTLS(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		AppEnv:         "production",
		AppURL:         "https://api.example.com",
		FrontendURL:    "https://app.example.com",
		PushoverAPIURL: "http://api.pushover.example",
	}
	if err := cfg.Validate(); !errors.Is(err, config.ErrInvalidPushoverURL) {
		t.Fatalf("Validate() error = %v, want ErrInvalidPushoverURL", err)
	}
}
