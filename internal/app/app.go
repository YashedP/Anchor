package app

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/clientip"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/ratelimit"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/service/payment"
	"github.com/YashedP/go-boilerplate/internal/storage"
)

var (
	ErrBillingStatePresent      = errors.New("billing cannot be disabled while provider state exists")
	ErrAccessTokenKeyMissing    = errors.New("ACCESS_TOKEN_SIGNING_KEY is required in production")
	ErrInvalidAccessTokenKeySet = errors.New("invalid access-token key configuration")
	// ErrAccessTokenCookieTooLarge reports an issuer and signing key whose
	// widest access token would not fit a browser cookie, which browsers drop
	// silently, signing every user out on each request.
	ErrAccessTokenCookieTooLarge = errors.New("access-token cookie would exceed the 4096-byte browser limit; shorten APP_URL or use a smaller signing key")
)

// maxCookieBytes is the browser limit on a cookie's name plus value (RFC 6265bis
// section 5.6; enforced by Chromium and Firefox).
const maxCookieBytes = 4096

type App struct {
	Cfg                 *config.Config
	DB                  *sqlx.DB
	ClientIPResolver    *clientip.Resolver
	AuthCookies         *httpcookie.AuthCookies
	AccessTokens        *authtoken.Service
	IdentityService     *identity.Service
	UserService         *service.UserService
	ProfileService      *service.ProfileService
	EmailService        email.EmailService
	FileService         *service.FileService
	SubscriptionService *service.SubscriptionService
	PaymentService      *payment.Registry
	GoalService         *service.GoalService
	APIKeyService       *service.APIKeyService
	APIKeyRateLimiters  middleware.APIKeyRateLimiters
	BlogService         *service.BlogService
	DocsService         *service.DocsService
	LegalService        *service.LegalService
	SitemapService      *service.SitemapService
}

func New(ctx context.Context, cfg *config.Config) (*App, error) {
	accessTokens, err := newAccessTokenService(ctx, cfg)
	if err != nil {
		return nil, err
	}

	clientIPResolver, err := clientip.NewResolver(clientip.Options{
		TrustedProxyCIDRs: cfg.TrustedProxyCIDRs,
		HeaderStrategy:    cfg.ClientIPStrategy,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize client IP resolver: %w", err)
	}

	// Initialize database
	database, err := db.Init(ctx, cfg.DBDriver, cfg.DBConnection)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize database: %w", err)
	}

	defer func() {
		if err != nil {
			_ = database.Close()
		}
	}()

	// Run database migrations
	err = db.RunMigrations(database.DB, cfg.DBDriver)
	if err != nil {
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}

	// Repositories
	userRepository := store.NewUserRepository(database)
	authRepository := store.NewAuthRepository(database)
	authIdentityRepository := store.NewAuthIdentityRepository(database)
	profileRepository := repository.NewProfileRepository(database)
	sessionRepository := store.NewSessionRepository(database)
	emailAuthChallengeRepository := store.NewEmailAuthChallengeRepository(database)
	fileRepository := repository.NewFileRepository(database, userRepository)
	objectCleanupRepository := repository.NewObjectCleanupRepository(database)
	subscriptionRepository := repository.NewSubscriptionRepository(database, userRepository)
	checkoutReservationRepository := repository.NewCheckoutReservationRepository(database, userRepository)
	goalRepository := repository.NewGoalRepository(database, userRepository)
	goalEntryRepository := repository.NewGoalEntryRepository(database)
	apiKeyRepository := repository.NewAPIKeyRepository(database)

	// Storage
	fileStorage, err := storage.NewS3Storage(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize storage: %w", err)
	}

	// Services
	var emailService email.EmailService
	if cfg.IsProduction() {
		emailService = email.NewEmailService(
			cfg.ResendAPIKey,
			cfg.EmailFrom,
			cfg.ResendAudienceID,
			cfg.AppName,
		)
	} else {
		emailService = email.NewDevEmailService(
			cfg.EmailFrom,
			cfg.ResendAudienceID,
			cfg.AppName,
		)
	}

	fileService := service.NewFileService(fileRepository, fileStorage)
	objectCleanupService := service.NewObjectCleanupService(objectCleanupRepository, fileStorage)
	subscriptionService := service.NewSubscriptionService(subscriptionRepository, checkoutReservationRepository)

	err = validateBillingState(ctx, cfg.BillingEnabled, subscriptionService)
	if err != nil {
		return nil, err
	}

	// Payment Provider
	var (
		paymentProvider        payment.Provider
		defaultPaymentProvider string
	)
	if cfg.BillingEnabled {
		paymentProvider = payment.NewStripeProvider(cfg, subscriptionService, subscriptionService)
		defaultPaymentProvider = string(model.ProviderStripe)
	} else {
		paymentProvider = payment.NewDisabledProvider()
		defaultPaymentProvider = paymentProvider.Name()
	}

	paymentRegistry, err := payment.NewRegistry(defaultPaymentProvider, paymentProvider)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize payment providers: %w", err)
	}

	goalService := service.NewGoalService(goalRepository, goalEntryRepository, subscriptionService)
	apiKeyService := service.NewAPIKeyService(apiKeyRepository, cfg.APIKeyHashPepper, cfg.APIKeyPrefix, cfg.APIKeyUsageMetadataUpdateInterval)
	apiKeyRateLimiters := middleware.APIKeyRateLimiters{
		PerKey:    ratelimit.NewMemoryLimiter(cfg.APIKeyPerKeyRateLimitRequests, cfg.APIKeyRateLimitWindow),
		PerUser:   ratelimit.NewMemoryLimiter(cfg.APIKeyPerUserRateLimitRequests, cfg.APIKeyRateLimitWindow),
		FailedIP:  ratelimit.NewMemoryLimiter(cfg.APIKeyFailedIPRateLimitRequests, cfg.APIKeyFailedRateLimitWindow),
		FailedKey: ratelimit.NewMemoryLimiter(cfg.APIKeyFailedKeyRateLimitRequests, cfg.APIKeyFailedRateLimitWindow),
	}
	authCookies := httpcookie.NewAuthCookies(cfg)
	identityService := identity.NewService(
		authRepository,
		userRepository,
		authIdentityRepository,
		sessionRepository,
		emailAuthChallengeRepository,
		service.NewAccountHooks(profileRepository),
		emailService,
		accessTokens,
		cfg.SessionExpiry,
		cfg.EmailTokenExpiry,
	)
	userService := service.NewUserService(identityService, profileRepository, objectCleanupService, emailService)
	profileService := service.NewProfileService(profileRepository)
	blogService := service.NewBlogService(cfg.ContentPath)
	docsService := service.NewDocsService(cfg.ContentPath)
	legalService := service.NewLegalService(cfg.ContentPath)
	sitemapService := service.NewSitemapService(cfg.AppURL)

	return &App{
		Cfg:                 cfg,
		DB:                  database,
		ClientIPResolver:    clientIPResolver,
		AuthCookies:         authCookies,
		AccessTokens:        accessTokens,
		IdentityService:     identityService,
		UserService:         userService,
		ProfileService:      profileService,
		EmailService:        emailService,
		FileService:         fileService,
		SubscriptionService: subscriptionService,
		PaymentService:      paymentRegistry,
		GoalService:         goalService,
		APIKeyService:       apiKeyService,
		APIKeyRateLimiters:  apiKeyRateLimiters,
		BlogService:         blogService,
		DocsService:         docsService,
		LegalService:        legalService,
		SitemapService:      sitemapService,
	}, nil
}

// newAccessTokenService loads the configured signing and retired verification
// keys. Production refuses to start without a signing key; development
// generates an ephemeral ML-DSA-44 key, so access tokens do not survive a
// restart and browsers refresh them. Key material is never logged.
func newAccessTokenService(ctx context.Context, cfg *config.Config) (*authtoken.Service, error) {
	var (
		signingKey crypto.Signer
		err        error
	)

	switch {
	case len(cfg.AccessTokenSigningKey) > 0:
		signingKey, err = authtoken.ParsePrivateKeyPEM(cfg.AccessTokenSigningKey)
		if err != nil {
			return nil, fmt.Errorf("%w: ACCESS_TOKEN_SIGNING_KEY: %w", ErrInvalidAccessTokenKeySet, err)
		}
	case cfg.IsProduction():
		return nil, ErrAccessTokenKeyMissing
	default:
		signingKey, err = authtoken.GenerateKey(authtoken.AlgorithmMLDSA44)
		if err != nil {
			return nil, fmt.Errorf("generate development access-token key: %w", err)
		}
	}

	retired, err := authtoken.ParsePublicKeysPEM(cfg.AccessTokenVerificationKeys)
	if err != nil {
		return nil, fmt.Errorf("%w: ACCESS_TOKEN_VERIFICATION_KEYS: %w", ErrInvalidAccessTokenKeySet, err)
	}

	keys, err := authtoken.NewKeySet(signingKey, retired...)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidAccessTokenKeySet, err)
	}

	if len(cfg.AccessTokenSigningKey) == 0 {
		slog.WarnContext(ctx, "ACCESS_TOKEN_SIGNING_KEY is not set; using an ephemeral development key, so access tokens will not survive a restart",
			"kid", keys.ActiveKeyID(), "alg", keys.ActiveAlgorithm())
	}

	accessTokens, err := authtoken.NewService(keys, cfg.AppURL, cfg.AccessTokenExpiry)
	if err != nil {
		return nil, fmt.Errorf("initialize access tokens: %w", err)
	}

	cookieName := httpcookie.NewAuthCookies(cfg).AccessTokenCookieName()
	if size := len(cookieName) + accessTokens.MaxTokenBytes(); size > maxCookieBytes {
		return nil, fmt.Errorf("%w: worst case is %d bytes (alg %s)", ErrAccessTokenCookieTooLarge, size, keys.ActiveAlgorithm())
	}

	return accessTokens, nil
}

type billingStateReader interface {
	HasBillingState(ctx context.Context) (bool, error)
}

func validateBillingState(ctx context.Context, billingEnabled bool, subscriptions billingStateReader) error {
	if billingEnabled {
		return nil
	}

	hasBillingState, err := subscriptions.HasBillingState(ctx)
	if err != nil {
		return fmt.Errorf("validate disabled billing state: %w", err)
	}

	if hasBillingState {
		return fmt.Errorf(
			"%w: clear provider-backed subscriptions and pending or completed checkout reservations before setting BILLING_ENABLED=false",
			ErrBillingStatePresent,
		)
	}

	return nil
}

func (a *App) Close() error {
	if a.DB != nil {
		if err := a.DB.Close(); err != nil {
			return fmt.Errorf("close database: %w", err)
		}
	}

	return nil
}
