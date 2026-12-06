//nolint:testpackage,wsl_v5 // These focused tests exercise private OAuth transaction helpers.
package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/YashedP/go-boilerplate/internal/authredirect"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/model"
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
		if err := r.ParseForm(); err != nil {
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
	handler.oauthCallback(response, request, string(model.OAuthProviderGitHub), oauthConfig, func(context.Context, *oauth2.Token, *http.Client, string) (identity.OAuthIdentityInput, error) {
		return identity.OAuthIdentityInput{}, ErrProviderIdentityUnavailable
	})

	if verifierReceived != envelope.PKCEVerifier {
		t.Fatalf("token exchange verifier = %q, want protected verifier", verifierReceived)
	}
	if location := response.Header().Get("Location"); !strings.Contains(location, string(authredirect.ErrorOAuthIdentityUnavailable)) {
		t.Fatalf("Location = %q, want identity-unavailable redirect", location)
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

// Hypothesis: relaxing the binding for an access token that expired during the
// provider round trip lets another signed-in user or session complete the flow,
// or lets a state without a bound session through.
func TestOAuthCallbackStateBindingForAuthenticatedModes(t *testing.T) {
	t.Parallel()

	envelope := oauthStateEnvelope{
		State:        "state-value",
		Provider:     string(model.OAuthProviderGitHub),
		Mode:         oauthModeConnect,
		CSRFToken:    "csrf-token",
		UserID:       "user-1",
		SessionID:    "session-1",
		PKCEVerifier: "verifier",
		ExpiresAt:    timestamp.From(time.Now().Add(time.Minute)),
	}

	tests := []struct {
		name      string
		mutate    func(*oauthCallbackStateValidation)
		wantValid bool
	}{
		{name: "matching signed-in session", wantValid: true},
		{name: "matching access token and refresh cookie", wantValid: true, mutate: func(v *oauthCallbackStateValidation) {
			v.RefreshOwner = &identity.RefreshTokenOwner{UserID: "user-1", SessionID: "session-1", Live: true}
		}},
		{name: "matching access token and an older refresh token of the session", wantValid: true, mutate: func(v *oauthCallbackStateValidation) {
			v.RefreshOwner = &identity.RefreshTokenOwner{UserID: "user-1", SessionID: "session-1"}
		}},
		{name: "access token expired in flight, current or previous refresh token", wantValid: true, mutate: func(v *oauthCallbackStateValidation) {
			v.UserID, v.SessionID = "", ""
			v.RefreshOwner = &identity.RefreshTokenOwner{UserID: "user-1", SessionID: "session-1", Live: true}
		}},
		{name: "no credential at all", mutate: func(v *oauthCallbackStateValidation) { v.UserID, v.SessionID = "", "" }},
		{name: "only a retired refresh token of the session", mutate: func(v *oauthCallbackStateValidation) {
			v.UserID, v.SessionID = "", ""
			v.RefreshOwner = &identity.RefreshTokenOwner{UserID: "user-1", SessionID: "session-1"}
		}},
		{name: "only another user's refresh cookie", mutate: func(v *oauthCallbackStateValidation) {
			v.UserID, v.SessionID = "", ""
			v.RefreshOwner = &identity.RefreshTokenOwner{UserID: "user-2", SessionID: "session-2", Live: true}
		}},
		{name: "only another session's refresh cookie of the same user", mutate: func(v *oauthCallbackStateValidation) {
			v.UserID, v.SessionID = "", ""
			v.RefreshOwner = &identity.RefreshTokenOwner{UserID: "user-1", SessionID: "session-2", Live: true}
		}},
		{name: "matching access token but another user's refresh cookie", mutate: func(v *oauthCallbackStateValidation) {
			v.RefreshOwner = &identity.RefreshTokenOwner{UserID: "user-2", SessionID: "session-2", Live: true}
		}},
		{name: "different signed-in user", mutate: func(v *oauthCallbackStateValidation) { v.UserID = "user-2" }},
		{name: "different session of the same user", mutate: func(v *oauthCallbackStateValidation) { v.SessionID = "session-2" }},
		{name: "missing csrf binding", mutate: func(v *oauthCallbackStateValidation) { v.CSRFToken = "" }},
		{name: "envelope without user", mutate: func(v *oauthCallbackStateValidation) {
			v.UserID, v.SessionID, v.Envelope.UserID = "", "", ""
		}},
		{name: "envelope without session", mutate: func(v *oauthCallbackStateValidation) {
			v.UserID, v.SessionID, v.Envelope.SessionID = "", "", ""
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			validation := oauthCallbackStateValidation{
				Callback:  oauthCallbackQueryRequest{State: "state-value"},
				Envelope:  envelope,
				Provider:  string(model.OAuthProviderGitHub),
				UserID:    "user-1",
				SessionID: "session-1",
				CSRFToken: "csrf-token",
				Now:       time.Now(),
			}
			if test.mutate != nil {
				test.mutate(&validation)
			}

			if err := validation.Validate(); (err == nil) != test.wantValid {
				t.Fatalf("Validate() error = %v, want valid = %t", err, test.wantValid)
			}
		})
	}
}
