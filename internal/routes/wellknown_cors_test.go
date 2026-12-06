//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Hypothesis: a verifier running in a browser on another origin cannot fetch
// the public discovery documents (403 for an unlisted Origin), or the response
// is credentialed and varies by Origin, so a shared cache stores per-origin
// copies or hands one origin's CORS grant to another.
func TestSetupRoutesServesDiscoveryToAnyOrigin(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	for _, path := range []string{"/.well-known/jwks.json", "/.well-known/oauth-authorization-server"} {
		for _, origin := range []string{"", "https://unlisted.example", "https://app.example.com", "null", "http://localhost:3000"} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				request := httptest.NewRequestWithContext(context.Background(), method, path, nil)
				if origin != "" {
					request.Header.Set("Origin", origin)
				}

				request.AddCookie(&http.Cookie{Name: fixture.authCookies.AccessTokenCookieName(), Value: fixture.sessionStart.AccessToken.Value})

				response := fixture.serve(request)
				assertPublicDiscoveryCORS(t, method+" "+path+" from "+origin, response, http.StatusOK)
			}
		}

		for _, origin := range []string{"https://unlisted.example", "https://app.example.com"} {
			request := httptest.NewRequestWithContext(context.Background(), http.MethodOptions, path, nil)
			request.Header.Set("Origin", origin)
			request.Header.Set("Access-Control-Request-Method", http.MethodGet)

			response := fixture.serve(request)
			assertPublicDiscoveryCORS(t, "preflight "+path+" from "+origin, response, http.StatusNoContent)

			if got := response.Header().Get("Access-Control-Allow-Methods"); got != "GET, HEAD" {
				t.Fatalf("preflight %s Access-Control-Allow-Methods = %q, want GET, HEAD", path, got)
			}
		}
	}

	t.Run("control: API routes still refuse unlisted origins", func(t *testing.T) {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
		request.Header.Set("Origin", "https://unlisted.example")

		if response := fixture.serve(request); response.Code != http.StatusForbidden {
			t.Fatalf("GET /v1/session from an unlisted origin = %d, want 403", response.Code)
		}
	})
}

func assertPublicDiscoveryCORS(t *testing.T, name string, response *httptest.ResponseRecorder, status int) {
	t.Helper()

	if response.Code != status {
		t.Fatalf("%s status = %d, want %d; body = %s", name, response.Code, status, response.Body.String())
	}

	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("%s Access-Control-Allow-Origin = %q, want *", name, got)
	}

	if got := response.Header().Values("Access-Control-Allow-Credentials"); len(got) != 0 {
		t.Fatalf("%s Access-Control-Allow-Credentials = %q, want none", name, got)
	}

	for _, vary := range response.Header().Values("Vary") {
		for part := range strings.SplitSeq(vary, ",") {
			switch strings.ToLower(strings.TrimSpace(part)) {
			case "origin", "cookie", "authorization":
				t.Fatalf("%s Vary = %q, want no per-requester variation", name, response.Header().Values("Vary"))
			}
		}
	}

	if got := response.Header().Values("Set-Cookie"); len(got) != 0 {
		t.Fatalf("%s Set-Cookie = %q, want none", name, got)
	}
}
