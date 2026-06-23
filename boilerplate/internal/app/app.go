package app

import (
	"fmt"
	"path/filepath"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/clientip"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/service/payment"
	"github.com/YashedP/go-boilerplate/internal/storage"
)

type App struct {
	Cfg                 *config.Config
	DB                  *sqlx.DB
	StaticFileMounts    []StaticFileMount
	ClientIPResolver    *clientip.Resolver
	AuthService         *service.AuthService
	UserService         *service.UserService
	ProfileService      *service.ProfileService
	EmailService        email.EmailService
	FileService         *service.FileService
	SubscriptionService *service.SubscriptionService
	PaymentService      *payment.Registry
	GoalService         *service.GoalService
	BlogService         *service.BlogService
	DocsService         *service.DocsService
	LegalService        *service.LegalService
	SitemapService      *service.SitemapService
}

type StaticFileMount struct {
	URLPrefix string
	Dir       string
}

func New(cfg *config.Config) (*App, error) {
	clientIPResolver, err := clientip.NewResolver(cfg.TrustedProxyCIDRs)
	if err != nil {
		return nil, fmt.Errorf("initialize client IP resolver: %w", err)
	}

	// Initialize database
	database, err := db.Init(cfg.DBDriver, cfg.DBConnection)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize database: %w", err)
	}

	// Run database migrations
	err = db.RunMigrations(database.DB, cfg.DBDriver)
	if err != nil {
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}

	// Repositories
	userRepository := repository.NewUserRepository(database)
	authRepository := repository.NewAuthRepository(database)
	profileRepository := repository.NewProfileRepository(database)
	tokenRepository := repository.NewTokenRepository(database)
	sessionRepository := repository.NewSessionRepository(database)
	loginAttemptRepository := repository.NewLoginAttemptRepository(database)
	fileRepository := repository.NewFileRepository(database)
	subscriptionRepository := repository.NewSubscriptionRepository(database)
	goalRepository := repository.NewGoalRepository(database)
	goalEntryRepository := repository.NewGoalEntryRepository(database)

	// Storage
	var (
		fileStorage      storage.Storage
		staticFileMounts []StaticFileMount
	)

	if cfg.IsProduction() {
		fileStorage, err = storage.NewS3Storage(cfg)
	} else {
		fileStorage, err = storage.NewLocalStorage(storage.LocalRoot)
		staticFileMounts = append(staticFileMounts, StaticFileMount{
			URLPrefix: storage.LocalURLPrefix,
			Dir:       filepath.Join(storage.LocalRoot, "public"),
		})
	}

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
		defaultPaymentProvider = model.ProviderStripe
	} else {
		paymentProvider = payment.NewDisabledProvider()
		defaultPaymentProvider = paymentProvider.Name()
	}

	paymentRegistry, err := payment.NewRegistry(defaultPaymentProvider, paymentProvider)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize payment providers: %w", err)
	}

	goalService := service.NewGoalService(goalRepository, goalEntryRepository, subscriptionService)
	authService := service.NewAuthService(
		authRepository,
		userRepository,
		profileRepository,
		tokenRepository,
		sessionRepository,
		loginAttemptRepository,
		emailService,
		clientIPResolver,
		cfg.IsProduction(),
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
		StaticFileMounts:    staticFileMounts,
		ClientIPResolver:    clientIPResolver,
		AuthService:         authService,
		UserService:         userService,
		ProfileService:      profileService,
		EmailService:        emailService,
		FileService:         fileService,
		SubscriptionService: subscriptionService,
		PaymentService:      paymentRegistry,
		GoalService:         goalService,
		BlogService:         blogService,
		DocsService:         docsService,
		LegalService:        legalService,
		SitemapService:      sitemapService,
	}, nil
}

func (a *App) Close() error {
	if a.DB != nil {
		if err := a.DB.Close(); err != nil {
			return fmt.Errorf("close database: %w", err)
		}
	}

	return nil
}
