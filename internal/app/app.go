package app

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/authtoken"
	"github.com/YashedP/Anchor/internal/clientip"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/db"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/identity/store"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/ratelimit"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/service/email"
)

var (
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
	Cfg                       *config.Config
	DB                        *sqlx.DB
	ClientIPResolver          *clientip.Resolver
	AuthCookies               *httpcookie.AuthCookies
	AccessTokens              *authtoken.Service
	IdentityService           *identity.Service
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
	userService := service.NewUserService(identityService, profileRepository, emailService, anchorService)
	profileService := service.NewProfileService(profileRepository)

	return &App{
		Cfg:                       cfg,
		DB:                        database,
		ClientIPResolver:          clientIPResolver,
		AuthCookies:               authCookies,
		AccessTokens:              accessTokens,
		IdentityService:           identityService,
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
