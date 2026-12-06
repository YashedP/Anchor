//nolint:wsl_v5,paralleltest // Contract tests group isolated HTTP setup, action, and assertions tightly.
package handler_test

import (
	"context"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/handler"
	"github.com/YashedP/go-boilerplate/internal/identity"
)

func TestRefreshHandlerContracts(t *testing.T) {
	t.Run("rotation sets both cookies and returns no content", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/refresh", "", "")
		request.AddCookie(&http.Cookie{Name: "refresh_token", Value: contractRefreshToken})
		response := serveAPI(request, authHandler.APIRefresh)

		assertStatus(t, response, http.StatusNoContent)
		assertEmptyBody(t, response)
		if authService.refreshToken != contractRefreshToken {
			t.Fatalf("Refresh() token = %q, want refresh cookie value", authService.refreshToken)
		}
		if setCookieValue(response, "access_token") != contractAccessToken || setCookieValue(response, "refresh_token") != contractRotatedRefreshToken {
			t.Fatalf("cookies = %#v, want new access and rotated refresh tokens", response.Result().Cookies())
		}
		if got := response.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Fatalf("Cache-Control = %q, want private, no-store", got)
		}
	})

	// Hypothesis: a grace-window refresh overwrites the browser's newer refresh
	// cookie with nothing or with the stale token.
	t.Run("grace window sets only the access cookie", func(t *testing.T) {
		authService := newContractAuthService()
		authService.refreshInGraceWindow = true
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/refresh", "", "")
		request.AddCookie(&http.Cookie{Name: "refresh_token", Value: contractRefreshToken})
		response := serveAPI(request, authHandler.APIRefresh)

		assertStatus(t, response, http.StatusNoContent)
		if setCookieValue(response, "access_token") != contractAccessToken {
			t.Fatal("grace-window refresh did not set an access token")
		}
		if countSetCookies(response, "refresh_token") != 0 {
			t.Fatalf("grace-window refresh set a refresh cookie: %#v", response.Result().Cookies())
		}
	})

	// Hypothesis: a rejected refresh token stays in the browser, so a later
	// session read keeps reporting refresh_required and the frontend loops.
	t.Run("rejected presented token is 401 and clears auth cookies", func(t *testing.T) {
		authService := newContractAuthService()
		authService.refreshErr = identity.ErrRefreshTokenInvalid
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/refresh", "", "")
		request.AddCookie(&http.Cookie{Name: "refresh_token", Value: contractRefreshToken})
		response := serveAPI(request, authHandler.APIRefresh)

		assertProblemResponse(t, response, http.StatusUnauthorized, "invalid_refresh_token")
		assertSessionCookiesCleared(t, response)
		assertBodyNotContains(t, response, contractRefreshToken)
	})

	// Hypothesis: a request without a refresh cookie reaches the service or
	// sets cookies although there is nothing to clear.
	t.Run("missing cookie is 401 and sets no cookies", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/refresh", "", "")
		response := serveAPI(request, authHandler.APIRefresh)

		assertProblemResponse(t, response, http.StatusUnauthorized, "invalid_refresh_token")
		if cookies := response.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("missing-cookie refresh set cookies: %#v", cookies)
		}
		if authService.refreshToken != "" {
			t.Fatal("Refresh() called without a refresh cookie")
		}
	})

	t.Run("operational failure is 500 and keeps cookies", func(t *testing.T) {
		authService := newContractAuthService()
		authService.refreshErr = errContractRepositoryDown
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/refresh", "", "")
		request.AddCookie(&http.Cookie{Name: "refresh_token", Value: contractRefreshToken})
		response := serveAPI(request, authHandler.APIRefresh)

		assertProblemResponse(t, response, http.StatusInternalServerError, "internal_error")
		if cookies := response.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("operational refresh failure changed cookies: %#v", cookies)
		}
	})
}

func TestRecentAuthPasswordReissuesAccessToken(t *testing.T) {
	t.Run("confirmation sets a reissued access cookie only", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/auth/recent/password", `{"password":"correct-password"}`, api.JSONContentType)
		response := serveAPI(request, authHandler.APIConfirmRecentAuthPassword)

		assertStatus(t, response, http.StatusNoContent)
		if setCookieValue(response, "access_token") != contractReissuedAccessToken || countSetCookies(response, "refresh_token") != 0 {
			t.Fatalf("cookies = %#v, want only the reissued access token", response.Result().Cookies())
		}
	})

	// Hypothesis: confirming recent auth on a deleted session is a 500.
	t.Run("deleted session is 401 and clears auth cookies", func(t *testing.T) {
		authService := newContractAuthService()
		authService.recentAuthPasswordErr = identity.ErrSessionNotActive
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/auth/recent/password", `{"password":"correct-password"}`, api.JSONContentType)
		response := serveAPI(request, authHandler.APIConfirmRecentAuthPassword)

		assertProblemResponse(t, response, http.StatusUnauthorized, "unauthorized")
		assertSessionCookiesCleared(t, response)
	})
}

func TestWellKnownDiscoveryContracts(t *testing.T) {
	key, err := authtoken.GenerateKey(authtoken.AlgorithmMLDSA44)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	keys, err := authtoken.NewKeySet(key)
	if err != nil {
		t.Fatalf("NewKeySet() error = %v", err)
	}

	tokens, err := authtoken.NewService(keys, "https://api.example.test", 5*time.Minute)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	wellKnown := handler.NewWellKnownHandler(tokens)

	t.Run("JWKS publishes the verification key and verifies issued tokens", func(t *testing.T) {
		response := serveAPI(newAPIRequest(context.Background(), http.MethodGet, "/.well-known/jwks.json", "", ""), wellKnown.JWKS)

		assertStatus(t, response, http.StatusOK)
		assertJSONContentType(t, response)
		if got := response.Header().Get("Cache-Control"); got != "public, max-age=300" {
			t.Fatalf("Cache-Control = %q, want public, max-age=300", got)
		}

		var set jose.JSONWebKeySet
		if err := json.Unmarshal(response.Body.Bytes(), &set); err != nil {
			t.Fatalf("decode JWKS: %v", err)
		}
		if len(set.Keys) != 1 || set.Keys[0].Algorithm != "ML-DSA-44" || !set.Keys[0].IsPublic() {
			t.Fatalf("JWKS keys = %#v, want one public ML-DSA-44 key", set.Keys)
		}

		thumbprint, err := set.Keys[0].Thumbprint(crypto.SHA256)
		if err != nil || set.Keys[0].KeyID != base64.RawURLEncoding.EncodeToString(thumbprint) {
			t.Fatalf("kid = %q, want RFC 7638 thumbprint (%v)", set.Keys[0].KeyID, err)
		}
		assertBodyNotContains(t, response, `"priv"`)
	})

	t.Run("authorization server metadata lists only what is true", func(t *testing.T) {
		response := serveAPI(newAPIRequest(context.Background(), http.MethodGet, "/.well-known/oauth-authorization-server", "", ""), wellKnown.AuthorizationServerMetadata)

		assertStatus(t, response, http.StatusOK)
		if got := response.Header().Get("Cache-Control"); got != "public, max-age=300" {
			t.Fatalf("Cache-Control = %q, want public, max-age=300", got)
		}

		var metadata map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &metadata); err != nil {
			t.Fatalf("decode metadata: %v", err)
		}
		if len(metadata) != 4 ||
			metadata["issuer"] != "https://api.example.test" ||
			metadata["jwks_uri"] != "https://api.example.test/.well-known/jwks.json" {
			t.Fatalf("metadata = %v", metadata)
		}
		for _, field := range []string{"response_types_supported", "grant_types_supported"} {
			values, ok := metadata[field].([]any)
			if !ok || len(values) != 0 {
				t.Fatalf("%s = %#v, want an empty array", field, metadata[field])
			}
		}
	})
}
