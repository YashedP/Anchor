package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A callback over the failure limit never reaches its handler, so the limiter
// itself must clear the single-use OAuth state cookie.
func TestSetupRoutesRateLimitedOAuthCallbackClearsState(t *testing.T) {
	t.Parallel()

	fixture := newAuthenticatedSecurityRouteFixture(t)
	stateName := fixture.authCookies.OAuthStateCookieName()

	for range 30 {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/auth/github/callback?state=x&code=y", nil)
		request.RemoteAddr = "198.51.100.7:1234"
		request.AddCookie(&http.Cookie{Name: stateName, Value: "v2.abc.def"})

		response := fixture.serve(request)
		if response.Code != http.StatusTooManyRequests {
			continue
		}

		for _, cookie := range response.Result().Cookies() {
			if cookie.Name == stateName && cookie.MaxAge < 0 {
				return
			}
		}

		t.Fatal("rate-limited callback left the OAuth state cookie in place")
	}

	t.Fatal("callback was never rate limited")
}
