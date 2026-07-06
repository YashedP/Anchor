package routes_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/app"
	"github.com/YashedP/go-boilerplate/internal/clientip"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/ratelimit"
	"github.com/YashedP/go-boilerplate/internal/routes"
	"github.com/YashedP/go-boilerplate/internal/service"
)

func TestSetupRoutesRejectsBearerBeforeCSRFOnSessionOnlyMutation(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/account/password", nil)
	request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest("ak000000000000000001"))

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}

	if got := response.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("WWW-Authenticate = %q, want none for api_key_not_allowed", got)
	}

	if body := response.Body.String(); !strings.Contains(body, `"code":"api_key_not_allowed"`) {
		t.Fatalf("body = %s, want api_key_not_allowed problem", body)
	}
}

func TestSetupRoutesRejectsBearerOnRecentAuthRoutes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "password", method: http.MethodPost, path: "/api/v1/auth/recent/password"},
		{name: "magic link", method: http.MethodPost, path: "/api/v1/auth/recent/magic-link"},
		{name: "login attempt status", method: http.MethodGet, path: "/api/v1/auth/recent/login-attempts/00000000-0000-4000-8000-000000000001"},
		{name: "login attempt complete", method: http.MethodPost, path: "/api/v1/auth/recent/login-attempts/00000000-0000-4000-8000-000000000001/complete"},
		{name: "oauth", method: http.MethodPost, path: "/api/v1/auth/recent/oauth/google"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
			request := httptest.NewRequestWithContext(context.Background(), test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest("ak000000000000000001"))

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
			}
			if body := response.Body.String(); !strings.Contains(body, `"code":"api_key_not_allowed"`) {
				t.Fatalf("body = %s, want api_key_not_allowed problem", body)
			}
		})
	}
}

func TestSetupRoutesRejectsBearerOnKnownPublicRoute(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/docs/api/", nil)
	request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest("ak000000000000000001"))

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}

	if body := response.Body.String(); !strings.Contains(body, `"code":"api_key_not_allowed"`) {
		t.Fatalf("body = %s, want api_key_not_allowed problem", body)
	}
}

func TestSetupRoutesUnknownBearerRouteReturnsNotFound(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/does-not-exist", nil)
	request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest("ak000000000000000001"))

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestSetupRoutesBrowserMutationWithoutCSRFReturnsForbidden(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/account/password", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}

	if got := response.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want problem json", got)
	}
}

func TestSetupRoutesCORSPreflightRunsBeforeAuthAndCSRF(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodOptions, "/api/v1/account/password", nil)
	request.Header.Set("Origin", "https://app.example.com")

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want allowed origin", got)
	}

	if got := response.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "X-CSRF-Token") {
		t.Fatalf("Access-Control-Allow-Headers = %q, want X-CSRF-Token", got)
	}
}

func TestSetupRoutesAddsRequestAndSecurityHeaders(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/session", nil))

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}

	if response.Header().Get("X-Request-ID") == "" {
		t.Fatal("missing X-Request-ID header")
	}

	if got := response.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}

	if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	if csp := response.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self' 'nonce-") {
		t.Fatalf("Content-Security-Policy = %q, want nonce script policy", csp)
	}

	if len(response.Result().Cookies()) == 0 {
		t.Fatal("missing CSRF cookie from safe session request")
	}
}

func newSecurityRouteTestApp(t *testing.T) *app.App {
	t.Helper()

	cfg := &config.Config{
		AppName:            "Test App",
		AppEnv:             "development",
		AppURL:             "https://api.example.com",
		FrontendURL:        "https://app.example.com",
		SupportEmail:       "support@example.com",
		APIKeyPrefix:       "gbp",
		CORSAllowedOrigins: []string{"https://app.example.com"},
	}

	resolver, err := clientip.NewResolver(clientip.Options{})
	if err != nil {
		t.Fatalf("NewResolver() error = %v", err)
	}

	return &app.App{
		Cfg:              cfg,
		ClientIPResolver: resolver,
		AuthCookies:      httpcookie.NewAuthCookies(cfg),
		BlogService:      service.NewBlogService(t.TempDir()),
		DocsService:      service.NewDocsService(t.TempDir()),
		LegalService:     service.NewLegalService(t.TempDir()),
		SitemapService:   service.NewSitemapService(cfg.AppURL),
		APIKeyRateLimiters: middleware.APIKeyRateLimiters{
			PerKey:    routeAllowLimiter{},
			PerUser:   routeAllowLimiter{},
			FailedIP:  routeAllowLimiter{},
			FailedKey: routeAllowLimiter{},
		},
	}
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

func validRouteRawAPIKeyForTest(keyID string) string {
	secret := strings.Repeat("A", 52)
	checksumInput := strings.Join([]string{"gbp", keyID, secret}, "_")
	hash := sha256.Sum256([]byte(checksumInput))
	checksum := hex.EncodeToString(hash[:4])

	return strings.Join([]string{"gbp", keyID, secret, checksum}, "_")
}
