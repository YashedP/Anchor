//nolint:paralleltest // The metric tests replace process-wide providers; the rest share their fixtures.
package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/routes"
)

const unknownChallenge = "4b7358f0-2b63-4b2c-9cf4-c108f3db69f5"

// decisionsOf serves a request and returns the answer and what was decided.
func decisionsOf(handler http.Handler, request *http.Request) (*httptest.ResponseRecorder, decision.Notes) {
	ctx, recorded := decisiontest.Record(request.Context())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(ctx))

	return response, recorded.Notes()
}

// Hypothesis: a sign-in or session choice is recorded under the wrong reason or
// not at all, or its line holds a token, a code or an address.
func TestSignInDecisionsAreRecorded(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	setRouteUserPassword(t, fixture, "right-password")

	verify := `{"code":"ABCD-EFGH"}`
	current := fixture.sessionStart.RefreshToken

	for _, test := range []struct {
		name    string
		prepare func()
		request func() *http.Request
		status  int
		want    []string
	}{
		{
			"no refresh cookie", nil,
			func() *http.Request { return fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/refresh", "") },
			http.StatusUnauthorized,
			[]string{"credential_rejected refresh_cookie_missing"},
		},
		{
			"malformed refresh token", nil, func() *http.Request { return fixture.refreshRequest("marker-token") },
			http.StatusUnauthorized,
			[]string{"credential_rejected refresh_token_malformed"},
		},
		{
			"unknown refresh token", nil, func() *http.Request { return fixture.refreshRequest(randomRefreshCookie(t)) },
			http.StatusUnauthorized,
			[]string{"credential_rejected refresh_token_unknown"},
		},
		{"rotation", nil, func() *http.Request { return fixture.refreshRequest(current) }, http.StatusNoContent, nil},
		{
			"second tab", nil, func() *http.Request { return fixture.refreshRequest(current) },
			http.StatusNoContent,
			[]string{"fallback_used refresh_token_in_grace user_id=route-user"},
		},
		{
			"lost answer", func() { fixture.ageSupersession(t) }, func() *http.Request { return fixture.refreshRequest(current) },
			http.StatusNoContent,
			[]string{"fallback_used refresh_token_recovered user_id=route-user"},
		},
		{
			"code from another browser", nil,
			func() *http.Request {
				return fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/email-challenges/"+unknownChallenge+"/verify", verify)
			},
			http.StatusUnauthorized,
			[]string{"credential_rejected challenge_cookie_missing challenge_id=" + unknownChallenge + " purpose=sign_in"},
		},
		{
			"no such challenge", nil,
			func() *http.Request {
				request := fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/email-challenges/"+unknownChallenge+"/verify", verify)
				response := httptest.NewRecorder()
				fixture.authCookies.SetEmailSignInChallenge(response, "marker-secret", time.Now().Add(time.Hour))
				request.AddCookie(response.Result().Cookies()[0])

				return request
			},
			http.StatusUnauthorized,
			[]string{"credential_rejected email_challenge_not_live challenge_id=" + unknownChallenge + " purpose=sign_in"},
		},
		{
			"reset without a grant", nil,
			func() *http.Request {
				return fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/reset-password", `{"new_password":"marker-password"}`)
			},
			http.StatusUnauthorized,
			[]string{"credential_rejected reset_grant_missing"},
		},
		{
			"wrong password", nil,
			func() *http.Request {
				return fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/password", `{"email":"route@example.com","password":"marker-password"}`)
			},
			http.StatusUnauthorized, nil, // Its line has the address: nothing more may be told there.
		},
		{
			"logout with a stranger's cookie", nil,
			func() *http.Request { return fixture.logoutRequest("", randomRefreshCookie(t)) },
			http.StatusNoContent,
			[]string{"treated_as_empty logout_matched_no_session"},
		},
		{
			"session ended elsewhere", func() { fixture.mustExec(t, "DELETE FROM sessions") },
			func() *http.Request { return fixture.authenticatedJSONRequest(http.MethodGet, "/v1/session", "") },
			http.StatusOK,
			[]string{"session_ended session_row_gone"},
		},
		{
			"recent-auth route after that", nil,
			func() *http.Request {
				return fixture.authenticatedJSONRequest(http.MethodDelete, "/v1/account/password", "")
			},
			http.StatusUnauthorized,
			[]string{"session_ended session_row_gone"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.prepare != nil {
				test.prepare()
			}

			lines := logtest.Capture(t)

			response, notes := decisionsOf(fixture.handler, test.request())
			if response.Code != test.status {
				t.Errorf("status = %d, want %d: %s", response.Code, test.status, response.Body)
			}

			decisiontest.Want(t, notes, test.want...)

			for _, note := range notes {
				if strings.Contains(response.Body.String(), string(note.Reason)) {
					t.Errorf("the answer tells the reason: %s", response.Body)
				}
			}

			for _, line := range lines.With("decision") {
				for _, value := range line {
					if text, ok := value.(string); ok && (strings.Contains(text, "marker") || strings.Contains(text, "@") || strings.Contains(text, "ABCD")) {
						t.Errorf("a decision holds what it must not: %v", line)
					}
				}
			}
		})
	}
}

// Hypothesis: the answer to a password reset for an unknown address, or its
// recorded reason, tells the address or which of the two causes it was.
func TestResetCodeNotNeededHasNoAddress(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	lines := logtest.Capture(t)

	answers := map[string]int{}

	for _, address := range []string{"route@example.com", "nobody@example.com"} { // Without a password, and without an account.
		response, notes := decisionsOf(fixture.handler, fixture.authenticatedJSONRequest(
			http.MethodPost, "/v1/auth/password-reset/email-challenges", `{"email":"`+address+`"}`))

		decisiontest.Want(t, notes, "followup_skipped reset_code_not_needed")

		if len(notes[0].Facts) != 1 || notes[0].Fact("challenge_id") == "" {
			t.Errorf("facts = %v, want the challenge id alone", notes[0].Facts)
		}

		answers[http.StatusText(response.Code)]++
	}

	if len(answers) != 1 || strings.Contains(lines.String(), "@example.com") {
		t.Errorf("answers = %v, lines:\n%s", answers, lines)
	}
}

// Hypothesis: the request line leaves out what was decided, or has empty groups
// when nothing was.
func TestRequestLineHasTheTotals(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	lines := logtest.Capture(t)

	for _, request := range []*http.Request{
		fixture.refreshRequest("marker-token"),
		httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil),
	} {
		fixture.handler.ServeHTTP(httptest.NewRecorder(), request)
	}

	found := lines.With("http request")
	if len(found) != 2 {
		t.Fatalf("%d request lines", len(found))
	}

	if routine, ok := found[0]["routine"].(map[string]any); !ok || routine["refresh_token_malformed"] != 1.0 {
		t.Errorf("routine = %v", found[0]["routine"])
	}

	for _, group := range []string{"routine", "decisions", "decisions_dropped"} {
		if value, ok := found[1][group]; ok {
			t.Errorf("a request that decided nothing has %s = %v", group, value)
		}
	}
}

// Hypothesis: a refused origin leaves the caller's own text on the span.
func TestRefusedOriginIsNamedByItsHostAlone(t *testing.T) {
	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))

	for origin, want := range map[string]string{
		"https://evil.example/path?x=marker":            "evil.example",
		"marker text <script>":                          "unusual",
		"https://" + strings.Repeat("m", 300) + ".test": "unusual",
	} {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
		request.Header.Set("Origin", origin)

		response, notes := decisionsOf(handler, request)
		if response.Code != http.StatusForbidden {
			t.Errorf("status = %d", response.Code)
		}

		decisiontest.Want(t, notes, "blocked origin_not_allowed origin_host="+want)
	}
}
