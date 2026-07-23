//nolint:testpackage,wsl_v5 // These focused tests exercise private OAuth transaction helpers.
package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"google.golang.org/api/idtoken"

	"github.com/YashedP/go-boilerplate/internal/authredirect"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestStartOAuthBindsPKCEAndGoogleNonce(t *testing.T) {
	t.Parallel()

	handler := oauthStateTestHandler()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/auth/google", nil)
	response := httptest.NewRecorder()

	authorizationURL, err := handler.startOAuth(response, request, model.OAuthProviderGoogle, oauthModeSignIn, "", "")
	if err != nil {
		t.Fatalf("startOAuth() error = %v", err)
	}

	parsed, err := url.Parse(authorizationURL)
	if err != nil {
		t.Fatalf("parse authorization URL: %v", err)
	}
	if parsed.Query().Get("code_challenge") == "" || parsed.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("PKCE query = %q/%q, want S256 challenge", parsed.Query().Get("code_challenge"), parsed.Query().Get("code_challenge_method"))
	}

	cookie := response.Result().Cookies()[0]
	envelope, err := handler.decodeOAuthState(cookie.Value)
	if err != nil {
		t.Fatalf("decodeOAuthState() error = %v", err)
	}
	if envelope.PKCEVerifier == "" || envelope.OIDCNonce == "" {
		t.Fatalf("OAuth envelope = %#v, want verifier and nonce", envelope)
	}
	if parsed.Query().Get("nonce") != envelope.OIDCNonce {
		t.Fatalf("authorization nonce = %q, want envelope nonce %q", parsed.Query().Get("nonce"), envelope.OIDCNonce)
	}
}

func TestOAuthCallbackSendsProtectedPKCEVerifier(t *testing.T) {
	t.Parallel()

	verifierReceived := ""

	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil { //nolint:gosec // Test server receives a fixed empty callback body.
			t.Errorf("ParseForm() error = %v", err)
		}
		verifierReceived = r.Form.Get("code_verifier")

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"token","token_type":"Bearer"}`)
	}))
	defer tokenServer.Close()

	handler := oauthStateTestHandler()
	oauthConfig := &oauth2.Config{
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		RedirectURL:  "https://api.example.test/auth/github/callback",
		Endpoint: oauth2.Endpoint{
			AuthURL:  "https://github.example/authorize",
			TokenURL: tokenServer.URL,
		},
	}
	envelope := oauthStateEnvelope{
		State:        "state-value",
		Provider:     string(model.OAuthProviderGitHub),
		Mode:         oauthModeSignIn,
		PKCEVerifier: oauth2.GenerateVerifier(),
		ExpiresAt:    timestamp.From(time.Now().Add(time.Minute)),
	}
	cookieValue, err := handler.encodeOAuthState(envelope)
	if err != nil {
		t.Fatalf("encodeOAuthState() error = %v", err)
	}

	ctx := ctxkeys.Set(context.Background(), ctxkeys.Config, &config.Config{FrontendURL: "https://app.example.test"})
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/auth/github/callback?state=state-value&code=code-value", nil)
	request.AddCookie(&http.Cookie{Name: handler.authCookies.OAuthStateCookieName(), Value: cookieValue})
	response := httptest.NewRecorder()
	handler.oauthCallback(response, request, string(model.OAuthProviderGitHub), oauthConfig, func(context.Context, *oauth2.Token, *http.Client, string) (service.OAuthIdentityInput, error) {
		return service.OAuthIdentityInput{}, ErrProviderIdentityUnavailable
	})

	if verifierReceived != envelope.PKCEVerifier {
		t.Fatalf("token exchange verifier = %q, want protected verifier", verifierReceived)
	}
	if location := response.Header().Get("Location"); !strings.Contains(location, string(authredirect.ErrorOAuthIdentityUnavailable)) {
		t.Fatalf("Location = %q, want identity-unavailable redirect", location)
	}
}

func TestValidateGoogleOIDCNonce(t *testing.T) {
	t.Parallel()

	payload := &idtoken.Payload{Claims: map[string]any{"nonce": "expected"}}
	if err := validateGoogleOIDCNonce(payload, "expected"); err != nil {
		t.Fatalf("validateGoogleOIDCNonce() error = %v", err)
	}

	for _, value := range []string{"", "wrong"} {
		if err := validateGoogleOIDCNonce(payload, value); !errors.Is(err, ErrProviderIdentityUnavailable) {
			t.Fatalf("validateGoogleOIDCNonce(%q) error = %v, want identity unavailable", value, err)
		}
	}
}

func oauthStateTestHandler() *authHandler {
	cfg := &config.Config{
		AppEnv:                  "development",
		AppURL:                  "https://api.example.test",
		FrontendURL:             "https://app.example.test",
		OAuthStateEncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
	}

	return &authHandler{
		oauthStateEncryptionKey: append([]byte(nil), cfg.OAuthStateEncryptionKey...),
		authCookies:             httpcookie.NewAuthCookies(cfg),
		googleOAuthConfig: &oauth2.Config{
			ClientID:    "google-client-id",
			RedirectURL: "https://api.example.test/auth/google/callback",
			Endpoint: oauth2.Endpoint{ //nolint:gosec // Static test-only OAuth endpoints are not credentials.
				AuthURL:  "https://accounts.google.example/authorize",
				TokenURL: "https://accounts.google.example/token",
			},
		},
	}
}
