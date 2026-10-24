package app

import (
	"context"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/clientip"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/db"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/ratelimit"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/service/email"
)

type App struct {
	Cfg                       *config.Config
	DB                        *sqlx.DB
	ClientIPResolver          *clientip.Resolver
	AuthCookies               *httpcookie.AuthCookies
	AuthService               *service.AuthService
	UserService               *service.UserService
	ProfileService            *service.ProfileService
	EmailService              email.EmailService
	APIKeyService             *service.APIKeyService
	APIKeyRateLimiters        middleware.APIKeyRateLimiters
	AnchorService             *service.AnchorService
	ResponseTokenService      *service.ResponseTokenService
	PushoverConnectionService *service.PushoverConnectionService
	Workers                   *service.Workers
	DocsService               *service.DocsService
	LegalService              *service.LegalService
	workersStarted            bool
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
	authRepository := repository.NewAuthRepository(database)
	authIdentityRepository := repository.NewAuthIdentityRepository(database)
	profileRepository := repository.NewProfileRepository(database)
	sessionRepository := repository.NewSessionRepository(database)
	emailAuthChallengeRepository := repository.NewEmailAuthChallengeRepository(database)
	apiKeyRepository := repository.NewAPIKeyRepository(database)
	anchorRepository := repository.NewAnchorRepository(database)

	// Services
	var emailService email.EmailService
	if cfg.IsProduction() {
		emailService = email.NewEmailService(
			cfg.ResendAPIKey,
			cfg.EmailFrom,
			cfg.AppName,
		)
	} else {
		emailService = email.NewDevEmailService(
			cfg.EmailFrom,
			cfg.AppName,
		)
	}

	apiKeyService := service.NewAPIKeyService(apiKeyRepository, cfg.APIKeyHashPepper, cfg.APIKeyPrefix, cfg.APIKeyUsageMetadataUpdateInterval)
	credentialCipher, err := service.NewCredentialCipher(cfg.AnchorDataEncryptionKey, cfg.AnchorDataEncryptionKeyVersion)
	if err != nil {
		return nil, fmt.Errorf("initialize Anchor credential encryption: %w", err)
	}
	anchorService := service.NewAnchorService(anchorRepository, credentialCipher, service.SystemClock{})
	responseTokenService := service.NewResponseTokenService(anchorRepository, anchorService, service.SystemClock{})
	pushoverClient := pushover.NewClient(cfg.PushoverAPIURL, nil)
	anchorService.SetPushoverProvider(pushoverClient)
	pushoverConnectionService := service.NewPushoverConnectionService(
		anchorRepository,
		anchorService,
		pushoverClient,
		service.SystemClock{},
	)
	workers := service.NewWorkers(
		anchorRepository,
		anchorService,
		responseTokenService,
		pushoverClient,
		service.SystemClock{},
		cfg.FrontendURL,
		cfg.AppURL,
	)
	docsService := service.NewDocsService("content")
	legalService := service.NewLegalService("content")
	apiKeyRateLimiters := middleware.APIKeyRateLimiters{
		PerKey:    ratelimit.NewMemoryLimiter(cfg.APIKeyPerKeyRateLimitRequests, cfg.APIKeyRateLimitWindow),
		PerUser:   ratelimit.NewMemoryLimiter(cfg.APIKeyPerUserRateLimitRequests, cfg.APIKeyRateLimitWindow),
		FailedIP:  ratelimit.NewMemoryLimiter(cfg.APIKeyFailedIPRateLimitRequests, cfg.APIKeyFailedRateLimitWindow),
		FailedKey: ratelimit.NewMemoryLimiter(cfg.APIKeyFailedKeyRateLimitRequests, cfg.APIKeyFailedRateLimitWindow),
	}
	authCookies := httpcookie.NewAuthCookies(cfg)
	authService := service.NewAuthService(
		authRepository,
		userRepository,
		authIdentityRepository,
		profileRepository,
		sessionRepository,
		emailAuthChallengeRepository,
		emailService,
		cfg.SessionExpiry,
		cfg.EmailTokenExpiry,
	)
	userService := service.NewUserService(authRepository, userRepository, profileRepository, emailService, anchorService)
	profileService := service.NewProfileService(profileRepository)

	return &App{
		Cfg:                       cfg,
		DB:                        database,
		ClientIPResolver:          clientIPResolver,
		AuthCookies:               authCookies,
		AuthService:               authService,
		UserService:               userService,
		ProfileService:            profileService,
		EmailService:              emailService,
		APIKeyService:             apiKeyService,
		APIKeyRateLimiters:        apiKeyRateLimiters,
		AnchorService:             anchorService,
		ResponseTokenService:      responseTokenService,
		PushoverConnectionService: pushoverConnectionService,
		Workers:                   workers,
		DocsService:               docsService,
		LegalService:              legalService,
	}, nil
}

func (a *App) StartBackground(ctx context.Context) {
	if a.Workers == nil || a.workersStarted {
		return
	}

	a.workersStarted = true
	a.Workers.Start(ctx)
}

func (a *App) Close() error {
	if a.workersStarted {
		a.Workers.Wait()
	}
	if a.DB != nil {
		if err := a.DB.Close(); err != nil {
			return fmt.Errorf("close database: %w", err)
		}
	}

	return nil
}
