//nolint:testpackage,wsl_v5 // These focused tests exercise the private OAuth callback flow.
package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/YashedP/go-boilerplate/internal/authredirect"
	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	callbackStateValue = "state-value"
	callbackCSRFToken  = "csrf-browser" //nolint:gosec // Fake CSRF value for a test request.
	ownerUserID        = "user-A"
	ownerSessionID     = "session-A"
	otherUserID        = "user-B"
	otherSessionID     = "session-B"
)

var errCallbackRepositoryDown = errors.New("session repository unavailable")

// callbackAuthService records which session a callback completed, and answers
// refresh-cookie lookups from a fixed table keyed by the raw cookie value.
type callbackAuthService struct {
	authAuthService

	owners   map[string]identity.RefreshTokenOwner
	ownerErr error

	connectUser, connectSession string
	recentUser, recentSession   string
	signIns                     int
}

func (s *callbackAuthService) RefreshTokenOwner(_ context.Context, refreshToken string) (identity.RefreshTokenOwner, error) {
	if s.ownerErr != nil {
		return identity.RefreshTokenOwner{}, s.ownerErr
	}

	owner, ok := s.owners[refreshToken]
	if !ok {
		return identity.RefreshTokenOwner{}, identity.ErrRefreshTokenInvalid
	}

	return owner, nil
}

func (s *callbackAuthService) ConnectOAuthIdentity(_ context.Context, userID, sessionID string, _ identity.OAuthIdentityInput) error {
	s.connectUser, s.connectSession = userID, sessionID

	return nil
}

func (s *callbackAuthService) CompleteRecentAuthOAuth(_ context.Context, userID, sessionID string, _ identity.OAuthIdentityInput) (authtoken.Token, error) {
	s.recentUser, s.recentSession = userID, sessionID

	return authtoken.Token{Value: "access-token", ExpiresAt: time.Now().Add(5 * time.Minute)}, nil
}

func (s *callbackAuthService) AuthenticateOAuth(context.Context, identity.OAuthIdentityInput) (*model.User, error) {
	s.signIns++

	return &model.User{ID: ownerUserID}, nil
}

func (s *callbackAuthService) CreateSession(context.Context, string, identity.SessionRequestInfo) (*identity.SessionStart, error) {
	return &identity.SessionStart{
		Session:      &model.Session{ID: ownerSessionID, UserID: ownerUserID, ExpiresAt: timestamp.From(time.Now().Add(time.Hour))},
		AccessToken:  authtoken.Token{Value: "access-token", ExpiresAt: time.Now().Add(5 * time.Minute)},
		RefreshToken: "refresh-token",
	}, nil
}

type callbackIPResolver struct{}

func (callbackIPResolver) Resolve(*http.Request) string { return "203.0.113.10" }

type callbackFixture struct {
	handler      *authHandler
	service      *callbackAuthService
	oauthConfig  *oauth2.Config
	exchanges    atomic.Int32
	identityCtxs []context.Context
}

func newCallbackFixture(t *testing.T) *callbackFixture {
	t.Helper()

	fixture := &callbackFixture{
		handler: oauthStateTestHandler(),
		service: &callbackAuthService{owners: map[string]identity.RefreshTokenOwner{
			"refresh-A-current":  {UserID: ownerUserID, SessionID: ownerSessionID, Live: true},
			"refresh-A-retired":  {UserID: ownerUserID, SessionID: ownerSessionID},
			"refresh-B-current":  {UserID: otherUserID, SessionID: otherSessionID, Live: true},
			"refresh-A2-current": {UserID: ownerUserID, SessionID: "session-A2", Live: true},
		}},
	}
	fixture.handler.authService = fixture.service
	fixture.handler.clientIPResolver = callbackIPResolver{}

	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fixture.exchanges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"provider-token","token_type":"Bearer"}`)
	}))
	t.Cleanup(tokenServer.Close)

	fixture.oauthConfig = &oauth2.Config{
		ClientID: "client-id", ClientSecret: "client-secret",
		Endpoint: oauth2.Endpoint{AuthURL: "https://github.example/authorize", TokenURL: tokenServer.URL},
	}

	return fixture
}

func (f *callbackFixture) stateCookie(t *testing.T, mode string) string {
	t.Helper()

	envelope := oauthStateEnvelope{
		State: callbackStateValue, Provider: string(model.OAuthProviderGitHub), Mode: mode,
		PKCEVerifier: oauth2.GenerateVerifier(), ExpiresAt: timestamp.From(time.Now().Add(5 * time.Minute)),
	}
	if mode != oauthModeSignIn {
		envelope.UserID, envelope.SessionID, envelope.CSRFToken = ownerUserID, ownerSessionID, callbackCSRFToken
	}

	value, err := f.handler.encodeOAuthState(envelope)
	if err != nil {
		t.Fatalf("encodeOAuthState() error = %v", err)
	}

	return value
}

type browser struct {
	accessSession *model.Principal
	refreshCookie string
	stateCookie   string
	query         string
}

func (f *callbackFixture) callback(t *testing.T, b browser) *httptest.ResponseRecorder {
	t.Helper()

	ctx := ctxkeys.Set(context.Background(), ctxkeys.Config, &config.Config{FrontendURL: "https://app.example.test"})
	ctx = ctxkeys.Set(ctx, ctxkeys.CSRFToken, callbackCSRFToken) // the browser-wide CSRF cookie survives sign-ins
	if b.accessSession != nil {
		ctx = ctxkeys.Set(ctx, ctxkeys.Principal, *b.accessSession)
	}

	query := b.query
	if query == "" {
		query = "state=" + callbackStateValue + "&code=provider-code"
	}

	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/auth/github/callback?"+query, nil)
	if b.stateCookie != "" {
		request.AddCookie(&http.Cookie{Name: f.handler.authCookies.OAuthStateCookieName(), Value: b.stateCookie})
	}
	if b.refreshCookie != "" {
		request.AddCookie(&http.Cookie{Name: f.handler.authCookies.RefreshTokenCookieName(), Value: b.refreshCookie})
	}

	response := httptest.NewRecorder()
	f.handler.oauthCallback(response, request, string(model.OAuthProviderGitHub), f.oauthConfig,
		func(ctx context.Context, _ *oauth2.Token, _ *http.Client, _ string) (identity.OAuthIdentityInput, error) {
			f.identityCtxs = append(f.identityCtxs, ctx)

			return identity.OAuthIdentityInput{Provider: model.OAuthProviderGitHub, ProviderSubject: "provider-subject", ProviderEmail: "b@example.com", ProviderEmailVerified: true}, nil
		})

	return response
}

func sessionPrincipal(userID, sessionID string) *model.Principal {
	return &model.Principal{Subject: userID, Kind: model.CredentialKindSession, SessionID: sessionID}
}

func redirectError(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", response.Code)
	}

	location, err := url.Parse(response.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}

	return location.Query().Get("auth_error") + location.Query().Get("recent_auth_error")
}

func assertStateCookieCleared(t *testing.T, fixture *callbackFixture, response *httptest.ResponseRecorder) {
	t.Helper()

	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == fixture.handler.authCookies.OAuthStateCookieName() && cookie.MaxAge < 0 && cookie.Value == "" {
			return
		}
	}

	t.Fatalf("Set-Cookie = %q, want the OAuth state cookie cleared", response.Header().Values("Set-Cookie"))
}

// Hypothesis (audit, shared browser): person A starts connecting a provider
// and walks away; person B signs in on the same browser, so the browser now
// holds B's refresh cookie and, once B's access token expires, no access
// token. B finishing A's abandoned provider page links B's provider identity
// to A's account because the callback treats the browser as anonymous.
func TestOAuthCallbackRequiresACredentialForTheBoundSession(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{oauthModeConnect, oauthModeRecentAuth} {
		assertCallbacksRejected(t, mode)
		assertCallbacksAccepted(t, mode)
	}

	t.Run("a failed refresh-cookie lookup fails closed", func(t *testing.T) {
		t.Parallel()

		fixture := newCallbackFixture(t)
		fixture.service.ownerErr = errCallbackRepositoryDown
		response := fixture.callback(t, browser{refreshCookie: "refresh-A-current", stateCookie: fixture.stateCookie(t, oauthModeConnect)})

		if code := redirectError(t, response); code != string(authredirect.ErrorOAuthStateInvalid) || fixture.service.connectUser != "" {
			t.Fatalf("handoff error = %q connect = %q, want rejected", code, fixture.service.connectUser)
		}
	})

	t.Run("sign-in ignores the refresh cookie", func(t *testing.T) {
		t.Parallel()

		fixture := newCallbackFixture(t)
		fixture.service.ownerErr = errCallbackRepositoryDown
		response := fixture.callback(t, browser{refreshCookie: "refresh-B-current", stateCookie: fixture.stateCookie(t, oauthModeSignIn)})

		if code := redirectError(t, response); code != "" || fixture.service.signIns != 1 {
			t.Fatalf("handoff error = %q sign-ins = %d, want one successful sign-in", code, fixture.service.signIns)
		}
	})
}

// Hypothesis (audit): a cancel or error at the provider returns without a
// code and leaves the state cookie in place, usable for the rest of its ten
// minutes by whoever uses the browser next.
func TestOAuthCallbackClearsStateOnEveryOutcome(t *testing.T) {
	t.Parallel()

	for name, b := range map[string]func(t *testing.T, f *callbackFixture) browser{
		"cancelled at the provider": func(t *testing.T, f *callbackFixture) browser {
			t.Helper()

			return browser{stateCookie: f.stateCookie(t, oauthModeConnect), query: "state=" + callbackStateValue + "&error=access_denied"}
		},
		"provider error without state": func(t *testing.T, f *callbackFixture) browser {
			t.Helper()

			return browser{stateCookie: f.stateCookie(t, oauthModeSignIn), query: "error=server_error"}
		},
		"state mismatch": func(t *testing.T, f *callbackFixture) browser {
			t.Helper()

			return browser{stateCookie: f.stateCookie(t, oauthModeSignIn), query: "state=other&code=provider-code"}
		},
		"undecryptable state cookie": func(*testing.T, *callbackFixture) browser {
			return browser{stateCookie: "v2.bm9uY2U.Y2lwaGVydGV4dA"}
		},
		"successful sign-in": func(t *testing.T, f *callbackFixture) browser {
			t.Helper()

			return browser{stateCookie: f.stateCookie(t, oauthModeSignIn)}
		},
		"successful connect": func(t *testing.T, f *callbackFixture) browser {
			t.Helper()

			return browser{stateCookie: f.stateCookie(t, oauthModeConnect), accessSession: sessionPrincipal(ownerUserID, ownerSessionID)}
		},
		"no state cookie": func(*testing.T, *callbackFixture) browser {
			return browser{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fixture := newCallbackFixture(t)
			assertStateCookieCleared(t, fixture, fixture.callback(t, b(t, fixture)))
		})
	}
}

// Hypothesis: a provider that accepts the connection but never answers holds
// the callback (and its goroutine and rate-limit slot) open indefinitely.
func TestOAuthCallbackBoundsProviderCalls(t *testing.T) {
	t.Parallel()

	t.Run("token exchange", func(t *testing.T) {
		t.Parallel()

		release := make(chan struct{})
		hanging := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		t.Cleanup(func() { close(release); hanging.Close() })

		fixture := newCallbackFixture(t)
		fixture.handler.providerTimeout = 100 * time.Millisecond
		fixture.oauthConfig.Endpoint.TokenURL = hanging.URL

		started := time.Now()
		response := fixture.callback(t, browser{stateCookie: fixture.stateCookie(t, oauthModeSignIn)})

		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Fatalf("callback took %s with a hanging token endpoint", elapsed)
		}
		if code := redirectError(t, response); code != string(authredirect.ErrorOAuthExchangeFailed) {
			t.Fatalf("handoff error = %q, want %q", code, authredirect.ErrorOAuthExchangeFailed)
		}
	})

	t.Run("identity lookup has a deadline", func(t *testing.T) {
		t.Parallel()

		fixture := newCallbackFixture(t)
		fixture.callback(t, browser{stateCookie: fixture.stateCookie(t, oauthModeSignIn)})

		if len(fixture.identityCtxs) != 1 {
			t.Fatalf("identity lookups = %d, want 1", len(fixture.identityCtxs))
		}
		deadline, ok := fixture.identityCtxs[0].Deadline()
		if !ok || time.Until(deadline) > oauthProviderTimeout {
			t.Fatalf("identity context deadline = %v (set %t), want at most %s away", deadline, ok, oauthProviderTimeout)
		}
	})

	t.Run("GitHub API calls stop at the deadline", func(t *testing.T) {
		t.Parallel()

		client := &http.Client{Transport: githubRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()

			return nil, r.Context().Err()
		})}

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		started := time.Now()
		if _, err := (&authHandler{}).fetchGitHubIdentity(ctx, nil, client, ""); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("fetchGitHubIdentity() error = %v, want deadline exceeded", err)
		}
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Fatalf("fetchGitHubIdentity() took %s", elapsed)
		}
	})
}

func assertCallbacksRejected(t *testing.T, mode string) {
	t.Helper()

	rejected := map[string]browser{
		"only another user's refresh cookie":                  {refreshCookie: "refresh-B-current"},
		"another user's access token":                         {accessSession: sessionPrincipal(otherUserID, otherSessionID)},
		"another user's access token and refresh cookie":      {accessSession: sessionPrincipal(otherUserID, otherSessionID), refreshCookie: "refresh-B-current"},
		"the owner's access token but another user's refresh": {accessSession: sessionPrincipal(ownerUserID, ownerSessionID), refreshCookie: "refresh-B-current"},
		"the owner's other session":                           {refreshCookie: "refresh-A2-current"},
		"only a retired refresh token of the bound session":   {refreshCookie: "refresh-A-retired"},
		"no credential at all":                                {},
		"an unknown refresh cookie and no access token":       {refreshCookie: "garbage"},
		"another session's access token of the same user":     {accessSession: sessionPrincipal(ownerUserID, "session-A2")},
	}

	for name, b := range rejected {
		t.Run(mode+"/rejects "+name, func(t *testing.T) {
			t.Parallel()

			fixture := newCallbackFixture(t)
			b.stateCookie = fixture.stateCookie(t, mode)
			response := fixture.callback(t, b)

			if code := redirectError(t, response); code != string(authredirect.ErrorOAuthStateInvalid) {
				t.Fatalf("handoff error = %q, want %q", code, authredirect.ErrorOAuthStateInvalid)
			}
			if fixture.service.connectUser != "" || fixture.service.recentUser != "" {
				t.Fatalf("flow completed for connect=%q recent=%q", fixture.service.connectUser, fixture.service.recentUser)
			}
			if fixture.exchanges.Load() != 0 {
				t.Fatal("the provider code was redeemed before the browser binding was checked")
			}
			assertStateCookieCleared(t, fixture, response)
		})
	}
}

func assertCallbacksAccepted(t *testing.T, mode string) {
	t.Helper()

	accepted := map[string]browser{
		"the owner's access token":                            {accessSession: sessionPrincipal(ownerUserID, ownerSessionID)},
		"the owner's current or previous refresh token only":  {refreshCookie: "refresh-A-current"},
		"the owner's access token and refresh cookie":         {accessSession: sessionPrincipal(ownerUserID, ownerSessionID), refreshCookie: "refresh-A-current"},
		"the owner's access token and an older refresh token": {accessSession: sessionPrincipal(ownerUserID, ownerSessionID), refreshCookie: "refresh-A-retired"},
	}

	for name, b := range accepted {
		t.Run(mode+"/accepts "+name, func(t *testing.T) {
			t.Parallel()

			fixture := newCallbackFixture(t)
			b.stateCookie = fixture.stateCookie(t, mode)
			response := fixture.callback(t, b)

			if code := redirectError(t, response); code != "" {
				t.Fatalf("handoff error = %q, want success", code)
			}
			gotUser, gotSession := fixture.service.connectUser, fixture.service.connectSession
			if mode == oauthModeRecentAuth {
				gotUser, gotSession = fixture.service.recentUser, fixture.service.recentSession
			}
			if gotUser != ownerUserID || gotSession != ownerSessionID {
				t.Fatalf("completed for %q/%q, want the bound session", gotUser, gotSession)
			}
			assertStateCookieCleared(t, fixture, response)
		})
	}
}
