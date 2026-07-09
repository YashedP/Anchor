package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/clientip"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/ratelimit"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/service/payment"
	"github.com/YashedP/go-boilerplate/internal/storage"
)

type App struct {
	Cfg                 *config.Config
	DB                  *sqlx.DB
	ClientIPResolver    *clientip.Resolver
	AuthCookies         *httpcookie.AuthCookies
	AuthRateLimiter     *middleware.AuthRateLimiter
	AuthService         *service.AuthService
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
	userRepository := repository.NewUserRepository(database)
	userEmailRepository := repository.NewUserEmailRepository(database)
	authRepository := repository.NewAuthRepository(database)
	authIdentityRepository := repository.NewAuthIdentityRepository(database)
	profileRepository := repository.NewProfileRepository(database)
	tokenRepository := repository.NewTokenRepository(database)
	sessionRepository := repository.NewSessionRepository(database)
	loginAttemptRepository := repository.NewLoginAttemptRepository(database)
	fileRepository := repository.NewFileRepository(database)
	subscriptionRepository := repository.NewSubscriptionRepository(database)
	goalRepository := repository.NewGoalRepository(database)
	goalEntryRepository := repository.NewGoalEntryRepository(database)
	apiKeyRepository := repository.NewAPIKeyRepository(database)
	rateLimitRepository := repository.NewRateLimitRepository(database)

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
			cfg.AppURL,
			cfg.AppName,
		)
	} else {
		emailService = email.NewDevEmailService(
			cfg.EmailFrom,
			cfg.ResendAudienceID,
			cfg.AppURL,
			cfg.AppName,
		)
	}

	fileService := service.NewFileService(fileRepository, fileStorage)
	subscriptionService := service.NewSubscriptionService(subscriptionRepository)

	// Payment Provider
	var (
		paymentProvider        payment.Provider
		defaultPaymentProvider string
	)
	if cfg.IsProduction() {
		paymentProvider = payment.NewStripeProvider(cfg, subscriptionService)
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
	authCookies := httpcookie.NewAuthCookies(cfg)
	authRateLimiter := middleware.NewPersistentAuthRateLimiter(clientIPResolver, authCookies, rateLimitRepository)
	apiKeyRateLimiters := middleware.APIKeyRateLimiters{
		PerKey:    ratelimit.NewPersistentLimiter(rateLimitRepository, cfg.APIKeyPerKeyRateLimitRequests, cfg.APIKeyRateLimitWindow),
		PerUser:   ratelimit.NewPersistentLimiter(rateLimitRepository, cfg.APIKeyPerUserRateLimitRequests, cfg.APIKeyRateLimitWindow),
		FailedIP:  ratelimit.NewPersistentLimiter(rateLimitRepository, cfg.APIKeyFailedIPRateLimitRequests, cfg.APIKeyFailedRateLimitWindow),
		FailedKey: ratelimit.NewPersistentLimiter(rateLimitRepository, cfg.APIKeyFailedKeyRateLimitRequests, cfg.APIKeyFailedRateLimitWindow),
	}
	startRateLimitCleanup(ctx, rateLimitRepository)

	authService := service.NewAuthService(
		authRepository,
		userRepository,
		userEmailRepository,
		authIdentityRepository,
		profileRepository,
		tokenRepository,
		sessionRepository,
		loginAttemptRepository,
		emailService,
		cfg.SessionExpiry,
		cfg.EmailTokenExpiry,
	)
	userService := service.NewUserService(authRepository, userRepository, profileRepository, fileService, emailService, subscriptionService)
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
		AuthRateLimiter:     authRateLimiter,
		AuthService:         authService,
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

func startRateLimitCleanup(ctx context.Context, repository repository.RateLimitRepository) {
	const (
		cleanupEvery     = time.Hour
		cleanupRetention = 24 * time.Hour
	)

	go func() {
		ticker := time.NewTicker(cleanupEvery)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if err := repository.Cleanup(context.WithoutCancel(ctx), now.Add(-cleanupRetention)); err != nil {
					slog.ErrorContext(ctx, "rate limit cleanup failed", "error", err)
				}
			}
		}
	}()
}

func (a *App) Close() error {
	if a.DB != nil {
		if err := a.DB.Close(); err != nil {
			return fmt.Errorf("close database: %w", err)
		}
	}

	return nil
}
