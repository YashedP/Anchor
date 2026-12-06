package routes_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/authtoken"
	"github.com/YashedP/Anchor/internal/clientip"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/db"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/identity/store"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/ratelimit"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/routes"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/service/email"
	"github.com/YashedP/Anchor/internal/timestamp"
)

// authenticatedSecurityRouteFixture serves Anchor's real routes over a
// migrated SQLite database with one signed-in, onboarded user, for the
// session, refresh, and logout route tests synced from the boilerplate.
type authenticatedSecurityRouteFixture struct {
	handler     http.Handler
	authCookies *httpcookie.AuthCookies
	sessionRepo interface {
		UpdateRecentAuthVerifiedAt(ctx context.Context, sessionID, userID string, verifiedAt timestamp.Time) (*model.Session, error)
		ByID(ctx context.Context, id string) (*model.Session, error)
	}
	sessionStart *identity.SessionStart
	userRepo     store.UserRepository
	authService  *identity.Service
	accessTokens *authtoken.Service
	database     *sqlx.DB
	userID       string
}

func newAuthenticatedSecurityRouteFixture(t *testing.T) *authenticatedSecurityRouteFixture {
	t.Helper()

	return newAuthenticatedSecurityRouteFixtureWithSQLiteOptions(t, "")
}

// newAuthenticatedSecurityRouteFixtureWithSQLiteOptions appends SQLite DSN
// options, such as a journal mode, to the fixture's database file.
func newAuthenticatedSecurityRouteFixtureWithSQLiteOptions(tb testing.TB, sqliteOptions string) *authenticatedSecurityRouteFixture {
	tb.Helper()

	ctx := context.Background()
	cfg := &config.Config{
		AppName:          "Anchor",
		AppEnv:           "development",
		AppURL:           "https://api.example.com",
		FrontendURL:      "https://app.example.com",
		SupportEmail:     "support@example.com",
		APIKeyPrefix:     "anchor",
		EmailFrom:        "noreply@example.com",
		SessionExpiry:    time.Hour,
		EmailTokenExpiry: time.Hour,
	}

	database, err := db.Init(ctx, "sqlite", filepath.Join(tb.TempDir(), "app.db")+sqliteOptions)
	if err != nil {
		tb.Fatalf("db.Init() error = %v", err)
	}

	tb.Cleanup(func() {
		_ = database.Close()
	})

	if err := db.RunMigrations(database.DB, "sqlite"); err != nil {
		tb.Fatalf("RunMigrations() error = %v", err)
	}

	authRepo := store.NewAuthRepository(database)
	userRepo := store.NewUserRepository(database)
	sessionRepo := store.NewSessionRepository(database)
	profileRepo := repository.NewProfileRepository(database)
	emailService := email.NewDevEmailService(cfg.EmailFrom, cfg.AppName)
	accessTokens := newRouteAccessTokens(tb, cfg.AppURL)
	authService := identity.NewService(
		authRepo,
		userRepo,
		store.NewAuthIdentityRepository(database),
		sessionRepo,
		store.NewEmailAuthChallengeRepository(database),
		service.NewAccountHooks(profileRepo),
		emailService,
		accessTokens,
		cfg.SessionExpiry,
		cfg.EmailTokenExpiry,
	)
	authCookies := httpcookie.NewAuthCookies(cfg)

	resolver, err := clientip.NewResolver(clientip.Options{})
	if err != nil {
		tb.Fatalf("NewResolver() error = %v", err)
	}

	now := timestamp.Now()
	user := &model.User{ID: "route-user", Email: "route@example.com", CreatedAt: now}
	profile := &model.Profile{
		ID:          "route-profile",
		UserID:      user.ID,
		Name:        "Route User",
		OnboardedAt: &now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	authIdentity := &model.AuthIdentity{
		ID:              "route-identity",
		UserID:          user.ID,
		Provider:        model.OAuthProviderGoogle,
		ProviderSubject: "route-subject",
		ProviderEmail:   user.Email,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := authRepo.ProvisionOAuthAccount(ctx, user, authIdentity, &repository.AccountProvisioning{Profile: profile}); err != nil {
		tb.Fatalf("provision route user: %v", err)
	}

	sessionStart, err := authService.CreateSession(ctx, user.ID, identity.SessionRequestInfo{
		UserAgent: "route-test",
		IPAddress: "127.0.0.1",
	})
	if err != nil {
		tb.Fatalf("CreateSession() error = %v", err)
	}

	application := &app.App{
		Cfg:              cfg,
		DB:               database,
		ClientIPResolver: resolver,
		AuthCookies:      authCookies,
		AccessTokens:     accessTokens,
		IdentityService:  authService,
		UserService:      service.NewUserService(authService, profileRepo, emailService, nil),
		ProfileService:   service.NewProfileService(profileRepo),
		EmailService:     emailService,
		APIKeyService: service.NewAPIKeyService(
			repository.NewAPIKeyRepository(database),
			bytes.Repeat([]byte{1}, 32),
			cfg.APIKeyPrefix,
			time.Hour,
		),
		APIKeyRateLimiters: middleware.APIKeyRateLimiters{
			PerKey:    routeAllowLimiter{},
			PerUser:   routeAllowLimiter{},
			FailedIP:  routeAllowLimiter{},
			FailedKey: routeAllowLimiter{},
		},
		DocsService:  service.NewDocsService(tb.TempDir()),
		LegalService: service.NewLegalService(tb.TempDir()),
	}

	return &authenticatedSecurityRouteFixture{
		handler:      routes.SetupRoutes(application),
		authCookies:  authCookies,
		sessionRepo:  sessionRepo,
		sessionStart: sessionStart,
		userRepo:     userRepo,
		authService:  authService,
		accessTokens: accessTokens,
		database:     database,
		userID:       user.ID,
	}
}

func newRouteAccessTokens(tb testing.TB, issuer string) *authtoken.Service {
	tb.Helper()

	key, err := authtoken.GenerateKey(authtoken.AlgorithmMLDSA44)
	if err != nil {
		tb.Fatalf("GenerateKey() error = %v", err)
	}

	keys, err := authtoken.NewKeySet(key)
	if err != nil {
		tb.Fatalf("NewKeySet() error = %v", err)
	}

	accessTokens, err := authtoken.NewService(keys, issuer, 5*time.Minute)
	if err != nil {
		tb.Fatalf("NewService() error = %v", err)
	}

	return accessTokens
}

func (f *authenticatedSecurityRouteFixture) authenticatedJSONRequest(method, path, body string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	csrfToken := strings.Repeat("A", 43)

	request.Header.Set("Content-Type", api.JSONContentType)
	request.Header.Set("X-Csrf-Token", csrfToken)
	request.AddCookie(&http.Cookie{Name: f.authCookies.CSRFCookieName(), Value: csrfToken})
	request.AddCookie(&http.Cookie{Name: f.authCookies.AccessTokenCookieName(), Value: f.sessionStart.AccessToken.Value})

	return request
}

type routeAllowLimiter struct{}

func (routeAllowLimiter) Allow(context.Context, string) ratelimit.Result {
	return ratelimit.Result{
		Allowed:    true,
		Limit:      10,
		Remaining:  9,
		ResetAfter: time.Minute,
	}
}

func setRouteUserPassword(t *testing.T, fixture *authenticatedSecurityRouteFixture, password string) {
	t.Helper()

	hash, err := fixture.authService.HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword() error = %v", err)
	}

	user, err := fixture.userRepo.ByID(context.Background(), fixture.userID)
	if err != nil {
		t.Fatalf("ByID() error = %v", err)
	}

	user.PasswordHash = &hash
	if err := fixture.userRepo.Update(context.Background(), user); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
}
