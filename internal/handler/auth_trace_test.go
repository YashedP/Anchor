//nolint:testpackage,paralleltest // Runs the private callback flow; replaces the process-wide tracer, propagator and transport.
package handler

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/telemetry/telemetrytest"
	"github.com/YashedP/Anchor/internal/timestamp"
)

// Hypothesis: Google or GitHub receives Anchor's trace ids during a sign-in,
// because the providers' client was given the transport for our own services.
func TestSignInProvidersReceiveNoTraceHeader(t *testing.T) {
	for provider, want := range map[model.OAuthProvider][]string{
		model.OAuthProviderGoogle: {
			"POST oauth2.googleapis.com/token",
			"GET accounts.google.com/.well-known/openid-configuration",
		},
		model.OAuthProviderGitHub: {
			"POST github.com/login/oauth/access_token",
			"GET api.github.com/user",
			"GET api.github.com/user/emails",
		},
	} {
		t.Run(string(provider), func(t *testing.T) {
			requests := telemetrytest.SentUntraced(t, func(ctx context.Context, record func(*http.Request)) {
				useLocalProviders(t, record)
				finishSignIn(ctx, t, provider)
			})

			got := make([]string, 0, len(requests))
			for _, request := range requests {
				got = append(got, request.Method+" "+request.Host+request.Path)
			}

			if !slices.Equal(got, want) {
				t.Errorf("requests = %v, want %v", got, want)
			}
		})
	}
}

// useLocalProviders sends every connection a new client makes to a local server
// without TLS, so the handler's own clients and addresses are tested and nothing
// leaves the machine.
func useLocalProviders(t *testing.T, record func(*http.Request)) {
	t.Helper()

	answers := map[string]string{
		"/token":                            `{"access_token":"provider-token","token_type":"Bearer","id_token":"not-a-token"}`,
		"/login/oauth/access_token":         `{"access_token":"provider-token","token_type":"Bearer"}`,
		"/.well-known/openid-configuration": `{"issuer":"https://accounts.google.com","jwks_uri":"https://www.googleapis.com/certs"}`,
		"/user":                             `{"id":12345}`,
		"/user/emails":                      `[{"email":"user@example.com","primary":true,"verified":true}]`,
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answers[r.URL.Path])
	}))
	t.Cleanup(server.Close)

	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	local := &http.Transport{DialContext: dial, DialTLSContext: dial}
	previous := http.DefaultTransport

	http.DefaultTransport = local

	t.Cleanup(func() {
		http.DefaultTransport = previous

		local.CloseIdleConnections()
	})
}

// finishSignIn runs the provider's callback on a handler made as the app makes it.
func finishSignIn(ctx context.Context, t *testing.T, provider model.OAuthProvider) {
	t.Helper()

	cfg := &config.Config{
		AppURL:                  "https://api.example.test",
		FrontendURL:             "https://app.example.test",
		OAuthStateEncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
		GoogleClientID:          "google-client",
		GoogleClientSecret:      "google-secret",
		GitHubClientID:          "github-client",
		GitHubClientSecret:      "github-secret",
	}
	h := NewAuthHandler(&callbackAuthService{}, nil, nil, cfg, callbackIPResolver{}, httpcookie.NewAuthCookies(cfg), nil)

	state, err := h.encodeOAuthState(oauthStateEnvelope{
		State: callbackStateValue, Provider: string(provider), Mode: oauthModeSignIn, OIDCNonce: "nonce",
		PKCEVerifier: oauth2.GenerateVerifier(), ExpiresAt: timestamp.From(time.Now().Add(5 * time.Minute)),
	})
	if err != nil {
		t.Fatalf("encodeOAuthState() error = %v", err)
	}

	request := httptest.NewRequestWithContext(ctxkeys.Set(ctx, ctxkeys.Config, cfg), http.MethodGet,
		"/auth/callback?state="+callbackStateValue+"&code=provider-code", nil)
	request.AddCookie(&http.Cookie{Name: h.authCookies.OAuthStateCookieName(), Value: state})

	if provider == model.OAuthProviderGoogle {
		h.GoogleCallback(httptest.NewRecorder(), request)
	} else {
		h.GitHubCallback(httptest.NewRecorder(), request)
	}
}
