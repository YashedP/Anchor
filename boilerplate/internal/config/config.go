package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

var (
	ErrInvalidAppEnvironment = errors.New("APP_ENV must be exactly development or production")
	ErrAppURLRequired        = errors.New("APP_URL is required")
	ErrS3CredentialPair      = errors.New("S3_ACCESS_KEY and S3_SECRET_KEY must be provided together")
	ErrProductionConfig      = errors.New("required production configuration is missing")
)

const (
	defaultSessionExpiry        = 7 * 24 * time.Hour
	defaultEmailTokenExpiry     = 10 * time.Minute
	defaultPublicPresignExpiry  = 7 * 24 * time.Hour
	defaultPrivatePresignExpiry = time.Hour
)

const (
	defaultFrontendAppPath        = "/app/dashboard"
	defaultFrontendOnboardingPath = "/auth/onboarding"
	defaultFrontendSettingsPath   = "/app/settings"
	defaultFrontendBillingPath    = "/app/billing"
	defaultFrontendAuthPath       = "/auth"
	defaultFrontendAuthErrorPath  = "/auth/error"
	defaultFrontendResetPath      = "/auth/reset-password"
	defaultFrontendHomePath       = "/"
)

type Config struct {
	// Application
	AppName      string
	AppEnv       string
	AppURL       string
	Port         string
	AppTagline   string
	SupportEmail string
	ContentPath  string

	// Frontend redirects
	FrontendAppPath        string
	FrontendOnboardingPath string
	FrontendSettingsPath   string
	FrontendBillingPath    string
	FrontendAuthPath       string
	FrontendAuthErrorPath  string
	FrontendResetPath      string
	FrontendHomePath       string

	// Database (optional driver switch via ENV, default: sqlite)
	DBDriver     string
	DBConnection string

	// Security
	SessionExpiry     time.Duration
	EmailTokenExpiry  time.Duration
	TrustedProxyCIDRs string

	// OAuth
	GoogleClientID     string
	GoogleClientSecret string
	GitHubClientID     string
	GitHubClientSecret string

	// Email
	EmailFrom        string
	ResendAPIKey     string
	ResendAudienceID string

	// Payment - Stripe
	StripeSecretKey                string
	StripeWebhookSecret            string
	StripePriceIDProMonthly        string
	StripePriceIDProYearly         string
	StripePriceIDEnterpriseMonthly string
	StripePriceIDEnterpriseYearly  string

	// Analytics (all optional, can be used simultaneously)
	UmamiWebsiteID    string
	UmamiHost         string // Default: cloud.umami.is, can be self-hosted
	PlausibleDomain   string
	PlausibleHost     string // Default: plausible.io, can be self-hosted
	GoogleAnalyticsID string

	// Observability (optional)
	SentryDSN string

	// Storage (S3-compatible: Cloudflare R2, AWS S3, DigitalOcean Spaces, Backblaze B2, etc.)
	S3Region               string
	S3Bucket               string
	S3AccessKey            string
	S3SecretKey            string
	S3Endpoint             string        // Optional: for non-AWS providers (R2, DO Spaces, B2, etc.)
	S3PresignExpiryPublic  time.Duration // Expiry for public files (avatars, profile pics) - default: 7 days
	S3PresignExpiryPrivate time.Duration // Expiry for private files (documents, uploads) - default: 1 hour
}

func Load() (*Config, error) {
	// Load .env file if it exists
	err := godotenv.Load()
	if err != nil {
		slog.Info("no .env file found, using environment variables")
	}

	cfg := &Config{
		// Application
		AppName:      envString("APP_NAME", "Acme"),
		AppEnv:       envString("APP_ENV", ""),
		AppURL:       strings.TrimRight(envString("APP_URL", ""), "/"),
		Port:         envString("PORT", "8090"),
		AppTagline:   envString("APP_TAGLINE", "Build better products faster"),
		SupportEmail: envString("SUPPORT_EMAIL", "hello@example.com"),
		ContentPath:  envString("CONTENT_PATH", "content"),

		FrontendAppPath:        envPath("FRONTEND_APP_PATH", defaultFrontendAppPath),
		FrontendOnboardingPath: envPath("FRONTEND_ONBOARDING_PATH", defaultFrontendOnboardingPath),
		FrontendSettingsPath:   envPath("FRONTEND_SETTINGS_PATH", defaultFrontendSettingsPath),
		FrontendBillingPath:    envPath("FRONTEND_BILLING_PATH", defaultFrontendBillingPath),
		FrontendAuthPath:       envPath("FRONTEND_AUTH_PATH", defaultFrontendAuthPath),
		FrontendAuthErrorPath:  envPath("FRONTEND_AUTH_ERROR_PATH", defaultFrontendAuthErrorPath),
		FrontendResetPath:      envPath("FRONTEND_RESET_PASSWORD_PATH", defaultFrontendResetPath),
		FrontendHomePath:       envPath("FRONTEND_HOME_PATH", defaultFrontendHomePath),

		// Database
		DBDriver:     envString("DB_DRIVER", "sqlite"),
		DBConnection: envString("DB_CONNECTION", "./data/acme.db?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"),

		// Security
		SessionExpiry:     envDuration("SESSION_EXPIRY", defaultSessionExpiry),
		EmailTokenExpiry:  envDuration("EMAIL_TOKEN_EXPIRY", defaultEmailTokenExpiry),
		TrustedProxyCIDRs: envString("TRUSTED_PROXY_CIDRS", ""),

		// OAuth
		GoogleClientID:     envString("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret: envString("GOOGLE_CLIENT_SECRET", ""),
		GitHubClientID:     envString("GITHUB_CLIENT_ID", ""),
		GitHubClientSecret: envString("GITHUB_CLIENT_SECRET", ""),

		// Email
		EmailFrom:        envString("EMAIL_FROM", "noreply@example.com"),
		ResendAPIKey:     envString("RESEND_API_KEY", ""),
		ResendAudienceID: envString("RESEND_AUDIENCE_ID", ""),

		// Payment
		StripeSecretKey:                envString("STRIPE_SECRET_KEY", ""),
		StripeWebhookSecret:            envString("STRIPE_WEBHOOK_SECRET", ""),
		StripePriceIDProMonthly:        envString("STRIPE_PRICE_ID_PRO_MONTHLY", ""),
		StripePriceIDProYearly:         envString("STRIPE_PRICE_ID_PRO_YEARLY", ""),
		StripePriceIDEnterpriseMonthly: envString("STRIPE_PRICE_ID_ENTERPRISE_MONTHLY", ""),
		StripePriceIDEnterpriseYearly:  envString("STRIPE_PRICE_ID_ENTERPRISE_YEARLY", ""),

		// Analytics
		UmamiWebsiteID:    envString("UMAMI_WEBSITE_ID", ""),
		UmamiHost:         envString("UMAMI_HOST", "cloud.umami.is"),
		PlausibleDomain:   envString("PLAUSIBLE_DOMAIN", ""),
		PlausibleHost:     envString("PLAUSIBLE_HOST", "plausible.io"),
		GoogleAnalyticsID: envString("GOOGLE_ANALYTICS_ID", ""),

		// Observability
		SentryDSN: envString("SENTRY_DSN", ""),

		// Storage
		S3Region:               envString("S3_REGION", ""),
		S3Bucket:               envString("S3_BUCKET", ""),
		S3AccessKey:            envString("S3_ACCESS_KEY", ""),
		S3SecretKey:            envString("S3_SECRET_KEY", ""),
		S3Endpoint:             envString("S3_ENDPOINT", ""), // Optional: for non-AWS providers
		S3PresignExpiryPublic:  envDuration("S3_PRESIGN_EXPIRY_PUBLIC", defaultPublicPresignExpiry),
		S3PresignExpiryPrivate: envDuration("S3_PRESIGN_EXPIRY_PRIVATE", defaultPrivatePresignExpiry),
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func envString(key, def string) string {
	value := os.Getenv(key)
	if value == "" {
		value = def
	}

	return value
}

func envPath(key string, def string) string {
	value := strings.Trim(envString(key, def), "/")
	if value == "" {
		return "/"
	}

	return "/" + value
}

func envDuration(key string, def time.Duration) time.Duration {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}

	d, err := time.ParseDuration(v)
	if err != nil {
		slog.Warn("config invalid duration, using default", "key", key, "value", v, "default", def)

		return def
	}

	return d
}

func (c *Config) IsDevelopment() bool {
	return c.AppEnv == "development"
}

func (c *Config) Validate() error {
	switch c.AppEnv {
	case "development", "production":
	default:
		return ErrInvalidAppEnvironment
	}

	if c.AppURL == "" {
		return ErrAppURLRequired
	}

	if (c.S3AccessKey == "") != (c.S3SecretKey == "") {
		return ErrS3CredentialPair
	}

	if !c.IsProduction() {
		return nil
	}

	required := map[string]string{
		"RESEND_API_KEY":                     c.ResendAPIKey,
		"STRIPE_SECRET_KEY":                  c.StripeSecretKey,
		"STRIPE_WEBHOOK_SECRET":              c.StripeWebhookSecret,
		"STRIPE_PRICE_ID_PRO_MONTHLY":        c.StripePriceIDProMonthly,
		"STRIPE_PRICE_ID_PRO_YEARLY":         c.StripePriceIDProYearly,
		"STRIPE_PRICE_ID_ENTERPRISE_MONTHLY": c.StripePriceIDEnterpriseMonthly,
		"STRIPE_PRICE_ID_ENTERPRISE_YEARLY":  c.StripePriceIDEnterpriseYearly,
		"S3_REGION":                          c.S3Region,
		"S3_BUCKET":                          c.S3Bucket,
	}

	for key, value := range required {
		if value == "" {
			return fmt.Errorf("%w: %s", ErrProductionConfig, key)
		}
	}

	return nil
}

func (c *Config) IsProduction() bool {
	return c.AppEnv == "production"
}

// Sanitized returns a copy of the config with only public/safe fields.
// All secrets, credentials, and sensitive data are excluded.
// Safe to expose in ctx, templates and client-facing contexts.
func (c *Config) Sanitized() *Config {
	return &Config{
		AppName:      c.AppName,
		AppEnv:       c.AppEnv,
		AppURL:       c.AppURL,
		Port:         c.Port,
		AppTagline:   c.AppTagline,
		SupportEmail: c.SupportEmail,
		ContentPath:  c.ContentPath,

		FrontendAppPath:        c.FrontendAppPath,
		FrontendOnboardingPath: c.FrontendOnboardingPath,
		FrontendSettingsPath:   c.FrontendSettingsPath,
		FrontendBillingPath:    c.FrontendBillingPath,
		FrontendAuthPath:       c.FrontendAuthPath,
		FrontendAuthErrorPath:  c.FrontendAuthErrorPath,
		FrontendResetPath:      c.FrontendResetPath,
		FrontendHomePath:       c.FrontendHomePath,

		EmailFrom: c.EmailFrom,

		GoogleClientID: c.GoogleClientID,
		GitHubClientID: c.GitHubClientID,

		UmamiWebsiteID:    c.UmamiWebsiteID,
		UmamiHost:         c.UmamiHost,
		PlausibleDomain:   c.PlausibleDomain,
		PlausibleHost:     c.PlausibleHost,
		GoogleAnalyticsID: c.GoogleAnalyticsID,

		S3Endpoint: c.S3Endpoint, // Needed for CSP policies
	}
}
