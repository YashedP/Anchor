package httpcookie_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
)

func TestAuthCookiesProductionNamesUseHostPrefix(t *testing.T) {
	t.Parallel()

	cookies := httpcookie.NewAuthCookies(&config.Config{AppEnv: "production"})

	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "access token", got: cookies.AccessTokenCookieName(), want: "__Host-access_token"},
		{name: "refresh token", got: cookies.RefreshTokenCookieName(), want: "__Host-refresh_token"},
		{name: "legacy session", got: cookies.LegacySessionCookieName(), want: "__Host-session_id"},
		{name: "csrf", got: cookies.CSRFCookieName(), want: "__Host-csrf_token"},
		{name: "email sign-in challenge", got: cookies.EmailSignInChallengeCookieName(), want: "__Host-email_sign_in_challenge_secret"},
		{name: "recent email challenge", got: cookies.RecentEmailChallengeCookieName(), want: "__Host-recent_auth_email_challenge_secret"},
		{name: "password reset challenge", got: cookies.PasswordResetChallengeCookieName(), want: "__Host-password_reset_email_challenge_secret"},
		{name: "email change challenge", got: cookies.EmailChangeChallengeCookieName(), want: "__Host-email_change_challenge_secret"},
		{name: "password reset", got: cookies.PasswordResetCookieName(), want: "__Host-password_reset_grant"},
		{name: "oauth state", got: cookies.OAuthStateCookieName(), want: "__Host-oauth_state"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if test.got != test.want {
				t.Fatalf("cookie name = %q, want %q", test.got, test.want)
			}
		})
	}
}

func TestAuthCookiesSetDevCookieFlags(t *testing.T) {
	t.Parallel()

	cookies := httpcookie.NewAuthCookies(&config.Config{AppEnv: "development"})
	response := httptest.NewRecorder()
	expires := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)

	cookies.SetRefreshToken(response, "refresh-token", expires)

	cookie := onlyCookie(t, response)
	if cookie.Name != cookies.RefreshTokenCookieName() {
		t.Fatalf("cookie name = %q, want %q", cookie.Name, cookies.RefreshTokenCookieName())
	}

	if cookie.Value != "refresh-token" {
		t.Fatalf("cookie value = %q, want refresh-token", cookie.Value)
	}

	if !cookie.Expires.Equal(expires) {
		t.Fatalf("cookie Expires = %v, want %v", cookie.Expires, expires)
	}

	if cookie.Path != "/" {
		t.Fatalf("cookie path = %q, want /", cookie.Path)
	}

	if cookie.Domain != "" {
		t.Fatalf("cookie domain = %q, want empty", cookie.Domain)
	}

	if !cookie.HttpOnly {
		t.Fatal("cookie HttpOnly = false, want true")
	}

	if cookie.Secure {
		t.Fatal("cookie Secure = true, want false in development")
	}

	if cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie SameSite = %v, want Lax", cookie.SameSite)
	}

	if !cookie.Expires.Equal(expires) {
		t.Fatalf("cookie Expires = %v, want %v", cookie.Expires, expires)
	}
}

func TestAuthCookiesSetProductionCookieFlags(t *testing.T) {
	t.Parallel()

	cookies := httpcookie.NewAuthCookies(&config.Config{
		AppEnv: "production",
	})
	response := httptest.NewRecorder()

	cookies.SetCSRF(response, "csrf-token", 3600)

	cookie := onlyCookie(t, response)
	if cookie.Name != cookies.CSRFCookieName() {
		t.Fatalf("cookie name = %q, want %q", cookie.Name, cookies.CSRFCookieName())
	}

	if cookie.Name != "__Host-csrf_token" {
		t.Fatalf("cookie name = %q, want __Host-csrf_token", cookie.Name)
	}

	if cookie.Domain != "" {
		t.Fatalf("cookie domain = %q, want host-only", cookie.Domain)
	}

	if !cookie.Secure {
		t.Fatal("cookie Secure = false, want true in production")
	}

	if !cookie.HttpOnly {
		t.Fatal("cookie HttpOnly = false, want true")
	}

	if cookie.MaxAge != 3600 {
		t.Fatalf("cookie MaxAge = %d, want 3600", cookie.MaxAge)
	}
}

func TestAuthCookiesClearMethodsExpireCookies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cookieName func(*httpcookie.AuthCookies) string
		clear      func(*httpcookie.AuthCookies, http.ResponseWriter)
	}{
		{name: "legacy session", cookieName: (*httpcookie.AuthCookies).LegacySessionCookieName, clear: func(c *httpcookie.AuthCookies, w http.ResponseWriter) { c.ClearLegacySession(w) }},
		{name: "email sign-in challenge", cookieName: (*httpcookie.AuthCookies).EmailSignInChallengeCookieName, clear: func(c *httpcookie.AuthCookies, w http.ResponseWriter) { c.ClearEmailSignInChallenge(w) }},
		{name: "recent email challenge", cookieName: (*httpcookie.AuthCookies).RecentEmailChallengeCookieName, clear: func(c *httpcookie.AuthCookies, w http.ResponseWriter) { c.ClearRecentEmailChallenge(w) }},
		{name: "password reset challenge", cookieName: (*httpcookie.AuthCookies).PasswordResetChallengeCookieName, clear: func(c *httpcookie.AuthCookies, w http.ResponseWriter) { c.ClearPasswordResetChallenge(w) }},
		{name: "email change challenge", cookieName: (*httpcookie.AuthCookies).EmailChangeChallengeCookieName, clear: func(c *httpcookie.AuthCookies, w http.ResponseWriter) { c.ClearEmailChangeChallenge(w) }},
		{name: "password reset", cookieName: (*httpcookie.AuthCookies).PasswordResetCookieName, clear: func(c *httpcookie.AuthCookies, w http.ResponseWriter) { c.ClearPasswordReset(w) }},
		{name: "oauth state", cookieName: (*httpcookie.AuthCookies).OAuthStateCookieName, clear: func(c *httpcookie.AuthCookies, w http.ResponseWriter) { c.ClearOAuthState(w) }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cookies := httpcookie.NewAuthCookies(&config.Config{})
			response := httptest.NewRecorder()

			test.clear(cookies, response)

			cookie := onlyCookie(t, response)
			if cookie.Name != test.cookieName(cookies) {
				t.Fatalf("cookie name = %q, want %q", cookie.Name, test.cookieName(cookies))
			}

			if cookie.Value != "" {
				t.Fatalf("cookie value = %q, want empty", cookie.Value)
			}

			if cookie.MaxAge != -1 {
				t.Fatalf("cookie MaxAge = %d, want -1", cookie.MaxAge)
			}

			if !cookie.Expires.Equal(time.Unix(0, 0)) {
				t.Fatalf("cookie Expires = %v, want Unix epoch", cookie.Expires)
			}
		})
	}
}

func TestAuthCookiesReadersRejectMissingAndEmptyValues(t *testing.T) {
	t.Parallel()

	cookies := httpcookie.NewAuthCookies(&config.Config{})
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)

	if _, ok := cookies.AccessToken(request); ok {
		t.Fatal("AccessToken() ok = true for missing cookie")
	}

	if cookies.HasLegacySession(request) {
		t.Fatal("HasLegacySession() = true for missing cookie")
	}

	request.AddCookie(&http.Cookie{Name: cookies.AccessTokenCookieName(), Value: ""})
	request.AddCookie(&http.Cookie{Name: cookies.RefreshTokenCookieName(), Value: ""})
	request.AddCookie(&http.Cookie{Name: cookies.LegacySessionCookieName(), Value: ""})

	if _, ok := cookies.AccessToken(request); ok {
		t.Fatal("AccessToken() ok = true for empty cookie")
	}

	if _, ok := cookies.RefreshToken(request); ok {
		t.Fatal("RefreshToken() ok = true for empty cookie")
	}

	if !cookies.HasLegacySession(request) {
		t.Fatal("HasLegacySession() = false for an empty legacy cookie that still needs clearing")
	}
}

// Hypothesis: clearing auth on failure leaves one of the two token cookies behind.
func TestAuthCookiesClearAuthTokensExpiresBothTokenCookies(t *testing.T) {
	t.Parallel()

	cookies := httpcookie.NewAuthCookies(&config.Config{AppEnv: "production"})
	response := httptest.NewRecorder()

	cookies.ClearAuthTokens(response)

	cleared := map[string]bool{}

	for _, cookie := range response.Result().Cookies() {
		if cookie.MaxAge != -1 || cookie.Value != "" || !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" {
			t.Fatalf("cleared cookie = %#v", cookie)
		}

		cleared[cookie.Name] = true
	}

	if len(cleared) != 2 || !cleared["__Host-access_token"] || !cleared["__Host-refresh_token"] {
		t.Fatalf("cleared cookies = %v, want access and refresh tokens", cleared)
	}
}

func TestAuthCookiesReadersReturnValues(t *testing.T) {
	t.Parallel()

	cookies := httpcookie.NewAuthCookies(&config.Config{})
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
	request.AddCookie(&http.Cookie{Name: cookies.AccessTokenCookieName(), Value: "access-token"})
	request.AddCookie(&http.Cookie{Name: cookies.RefreshTokenCookieName(), Value: "refresh-token"})
	request.AddCookie(&http.Cookie{Name: cookies.CSRFCookieName(), Value: "csrf-token"})
	request.AddCookie(&http.Cookie{Name: cookies.EmailSignInChallengeCookieName(), Value: "sign-in-secret"})
	request.AddCookie(&http.Cookie{Name: cookies.RecentEmailChallengeCookieName(), Value: "recent-secret"})
	request.AddCookie(&http.Cookie{Name: cookies.PasswordResetChallengeCookieName(), Value: "reset-challenge-secret"})
	request.AddCookie(&http.Cookie{Name: cookies.EmailChangeChallengeCookieName(), Value: "email-change-secret"})
	request.AddCookie(&http.Cookie{Name: cookies.PasswordResetCookieName(), Value: "reset-secret"})
	request.AddCookie(&http.Cookie{Name: cookies.OAuthStateCookieName(), Value: "oauth-state"})

	assertCookieValue(t, "AccessToken", cookies.AccessToken, request, "access-token")
	assertCookieValue(t, "RefreshToken", cookies.RefreshToken, request, "refresh-token")
	assertCookieValue(t, "CSRFToken", cookies.CSRFToken, request, "csrf-token")
	assertCookieValue(t, "EmailSignInChallengeSecret", cookies.EmailSignInChallengeSecret, request, "sign-in-secret")
	assertCookieValue(t, "RecentEmailChallengeSecret", cookies.RecentEmailChallengeSecret, request, "recent-secret")
	assertCookieValue(t, "PasswordResetChallengeSecret", cookies.PasswordResetChallengeSecret, request, "reset-challenge-secret")
	assertCookieValue(t, "EmailChangeChallengeSecret", cookies.EmailChangeChallengeSecret, request, "email-change-secret")
	assertCookieValue(t, "PasswordResetSecret", cookies.PasswordResetSecret, request, "reset-secret")
	assertCookieValue(t, "OAuthState", cookies.OAuthState, request, "oauth-state")
}

func onlyCookie(t *testing.T, response *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()

	cookies := response.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("response cookies = %d, want 1", len(cookies))
	}

	return cookies[0]
}

func assertCookieValue(
	t *testing.T,
	name string,
	reader func(*http.Request) (string, bool),
	request *http.Request,
	want string,
) {
	t.Helper()

	got, ok := reader(request)
	if !ok {
		t.Fatalf("%s() ok = false, want true", name)
	}

	if got != want {
		t.Fatalf("%s() = %q, want %q", name, got, want)
	}
}
