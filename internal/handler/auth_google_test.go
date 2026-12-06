//nolint:testpackage,wsl_v5 // This file tests private Google OAuth helpers without exporting them.
package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/YashedP/go-boilerplate/internal/authredirect"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/oidcverify"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type stubIDTokenVerifier struct {
	claims        oidcverify.Claims
	err           error
	gotRawIDToken string
	gotNonce      string
}

func (s *stubIDTokenVerifier) Verify(_ context.Context, rawIDToken, expectedNonce string) (oidcverify.Claims, error) {
	s.gotRawIDToken, s.gotNonce = rawIDToken, expectedNonce

	return s.claims, s.err
}

func TestFetchGoogleIdentityRejectsMissingIDToken(t *testing.T) {
	t.Parallel()

	verifier := &stubIDTokenVerifier{}
	handler := &authHandler{googleIDTokens: verifier}

	_, err := handler.fetchGoogleIdentity(context.Background(), &oauth2.Token{}, nil, "nonce")
	if !errors.Is(err, ErrProviderIdentityUnavailable) {
		t.Fatalf("fetchGoogleIdentity() error = %v, want ErrProviderIdentityUnavailable", err)
	}
	if verifier.gotRawIDToken != "" {
		t.Fatal("fetchGoogleIdentity() verified a missing ID token")
	}
}

// Hypothesis: the handler drops the state-bound nonce before verification, or
// lets a verification failure through as an identity.
func TestFetchGoogleIdentityPassesNonceAndRejectsVerificationFailure(t *testing.T) {
	t.Parallel()

	token := (&oauth2.Token{}).WithExtra(map[string]any{"id_token": "raw-id-token"}) //nolint:gosec // G101: static test value, not a credential.
	verifier := &stubIDTokenVerifier{err: oidcverify.ErrInvalidIDToken}
	handler := &authHandler{googleIDTokens: verifier}

	_, err := handler.fetchGoogleIdentity(context.Background(), token, nil, "state-nonce")
	if !errors.Is(err, ErrProviderIdentityUnavailable) || !errors.Is(err, oidcverify.ErrInvalidIDToken) {
		t.Fatalf("fetchGoogleIdentity() error = %v, want identity unavailable wrapping invalid token", err)
	}
	if verifier.gotRawIDToken != "raw-id-token" || verifier.gotNonce != "state-nonce" {
		t.Fatalf("Verify() got token %q nonce %q, want raw-id-token/state-nonce", verifier.gotRawIDToken, verifier.gotNonce)
	}
}

func TestOIDCIdentityInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		claims  oidcverify.Claims
		want    identity.OAuthIdentityInput
		wantErr bool
	}{
		{
			name:   "verified email",
			claims: oidcverify.Claims{Subject: "subject", Email: "User@Gmail.COM", EmailVerified: true},
			want: identity.OAuthIdentityInput{
				Provider:              model.OAuthProviderGoogle,
				ProviderSubject:       "subject",
				ProviderEmail:         "user@gmail.com",
				ProviderEmailVerified: true,
			},
		},
		{
			name:   "unverified email returns subject only for service policy",
			claims: oidcverify.Claims{Subject: "subject", Email: "user@gmail.com"},
			want: identity.OAuthIdentityInput{
				Provider:        model.OAuthProviderGoogle,
				ProviderSubject: "subject",
			},
		},
		{
			name:    "invalid verified email",
			claims:  oidcverify.Claims{Subject: "subject", Email: "not an email", EmailVerified: true},
			wantErr: true,
		},
		{
			name:    "verified flag without email",
			claims:  oidcverify.Claims{Subject: "subject", EmailVerified: true},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := oidcIdentityInput(model.OAuthProviderGoogle, tt.claims)
			if tt.wantErr {
				if err == nil {
					t.Fatal("oidcIdentityInput() error = nil, want error")
				}

				return
			}

			if err != nil {
				t.Fatalf("oidcIdentityInput() error = %v", err)
			}

			if got != tt.want {
				t.Fatalf("oidcIdentityInput() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// Hypothesis: when the issuer's discovery endpoint is unreachable, the Google
// callback hangs or answers 500 instead of handing off a typed error to the
// frontend route that started the flow.
func TestGoogleCallbackHandsOffWhenDiscoveryUnreachable(t *testing.T) {
	t.Parallel()

	unreachable := httptest.NewServer(http.NotFoundHandler())
	unreachable.Close()

	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"token","token_type":"Bearer","id_token":"header.payload.signature"}`)
	}))
	t.Cleanup(tokenServer.Close)

	for mode, wantPath := range map[string]string{
		oauthModeSignIn:     "/auth/complete",
		oauthModeRecentAuth: "/auth/recent/complete",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			handler := oauthStateTestHandler()
			handler.googleOAuthConfig.Endpoint.TokenURL = tokenServer.URL
			handler.googleIDTokens = oidcverify.New(unreachable.URL, handler.googleOAuthConfig.ClientID)

			envelope := oauthStateEnvelope{
				State:        "state-value",
				Provider:     string(model.OAuthProviderGoogle),
				Mode:         mode,
				PKCEVerifier: oauth2.GenerateVerifier(),
				OIDCNonce:    "nonce",
				ExpiresAt:    timestamp.From(time.Now().Add(time.Minute)),
			}
			if mode == oauthModeRecentAuth {
				envelope.UserID, envelope.SessionID, envelope.CSRFToken = "user-1", "session-1", "csrf-token"
			}

			cookieValue, err := handler.encodeOAuthState(envelope)
			if err != nil {
				t.Fatalf("encodeOAuthState() error = %v", err)
			}

			ctx := ctxkeys.Set(context.Background(), ctxkeys.Config, &config.Config{FrontendURL: "https://app.example.test"})
			ctx = ctxkeys.Set(ctx, ctxkeys.CSRFToken, "csrf-token")
			if mode == oauthModeRecentAuth {
				ctx = ctxkeys.Set(ctx, ctxkeys.Principal, model.Principal{Subject: "user-1", Kind: model.CredentialKindSession, SessionID: "session-1"})
			}
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/auth/google/callback?state=state-value&code=code-value", nil)
			request.AddCookie(&http.Cookie{Name: handler.authCookies.OAuthStateCookieName(), Value: cookieValue})
			response := httptest.NewRecorder()

			handler.GoogleCallback(response, request)

			if response.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", response.Code)
			}
			location, err := url.Parse(response.Header().Get("Location"))
			if err != nil {
				t.Fatalf("parse Location: %v", err)
			}
			if location.Path != wantPath {
				t.Fatalf("Location path = %q, want %q", location.Path, wantPath)
			}
			if code := location.Query().Get("auth_error") + location.Query().Get("recent_auth_error"); code != string(authredirect.ErrorOAuthIdentityUnavailable) {
				t.Fatalf("handoff error = %q, want %q", code, authredirect.ErrorOAuthIdentityUnavailable)
			}
		})
	}
}
