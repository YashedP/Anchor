package routes_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	"github.com/YashedP/Anchor/internal/pushover"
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
	app         *app.App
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
	apiKeys      *service.APIKeyService
	anchor       *service.AnchorService
	database     *sqlx.DB
	userID       string
}

func newAuthenticatedSecurityRouteFixture(t *testing.T) *authenticatedSecurityRouteFixture {
	t.Helper()

	return newAuthenticatedSecurityRouteFixtureWithSQLiteOptions(t, "")
}

// newSecurityRouteTestApp is the fixture's app, for a test that sets up its routes
// itself, after it replaced a provider or a service.
func newSecurityRouteTestApp(t *testing.T) *app.App {
	t.Helper()

	return newAuthenticatedSecurityRouteFixture(t).app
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
	emailService := routeEmailService{email.NewDevEmailService(cfg.EmailFrom, cfg.AppName)}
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

	apiKeys := service.NewAPIKeyService(
		repository.NewAPIKeyRepository(database),
		bytes.Repeat([]byte{1}, 32),
		cfg.APIKeyPrefix,
		time.Hour,
	)

	credentialCipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{2}, 32), 1)
	if err != nil {
		tb.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchorRepo := repository.NewAnchorRepository(database)
	anchor := service.NewAnchorService(anchorRepo, credentialCipher, service.SystemClock{})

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
		AnchorService:    anchor,
		PushoverConnectionService: service.NewPushoverConnectionService(
			anchorRepo, anchor, routeAcceptingPushover{}, service.SystemClock{},
		),
		ResponseTokenService: service.NewResponseTokenService(anchorRepo, anchor, service.SystemClock{}),
		// Never started, and no route here sends: only the receipt callback uses it.
		Workers: service.NewWorkers(
			anchorRepo, anchor, nil, nil, service.SystemClock{}, cfg.FrontendURL, cfg.AppURL,
		),
		APIKeyService: apiKeys,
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
		app:          application,
		handler:      routes.SetupRoutes(application),
		authCookies:  authCookies,
		sessionRepo:  sessionRepo,
		sessionStart: sessionStart,
		userRepo:     userRepo,
		authService:  authService,
		accessTokens: accessTokens,
		apiKeys:      apiKeys,
		anchor:       anchor,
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

// routeAcceptingPushover accepts every message without contacting Pushover.
type routeAcceptingPushover struct{}

func (routeAcceptingPushover) Send(context.Context, pushover.SendRequest) (pushover.SendResult, error) {
	return pushover.SendResult{RequestID: "route-request", HTTPStatus: http.StatusOK}, nil
}

func (routeAcceptingPushover) Receipt(context.Context, string, string) (pushover.ReceiptResult, error) {
	return pushover.ReceiptResult{}, nil
}

func (routeAcceptingPushover) Cancel(context.Context, string, string) error {
	return nil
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

// undeliverableAddress has an account in no test but the one that gives it one, and
// no reset code reaches it.
const undeliverableAddress = "undeliverable@example.com"

var errUndeliverable = errors.New("mailbox unavailable")

type routeEmailService struct{ *email.DevEmailService }

func (s routeEmailService) SendPasswordResetCodeEmail(ctx context.Context, address, code string, expiry time.Duration) error {
	if address == undeliverableAddress {
		return errUndeliverable
	}

	return s.DevEmailService.SendPasswordResetCodeEmail(ctx, address, code, expiry) //nolint:wrapcheck // The template's own error.
}

func validRouteRawAPIKeyForTest() string {
	return routeRawAPIKey("ak000000000000000001")
}

// routeRawAPIKey is a well-formed key with a secret nobody was given.
func routeRawAPIKey(keyID string) string {
	const prefix = "anchor"

	secret := strings.Repeat("A", 52)
	hash := sha256.Sum256([]byte(strings.Join([]string{prefix, keyID, secret}, "_")))

	return strings.Join([]string{prefix, keyID, secret, hex.EncodeToString(hash[:4])}, "_")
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
