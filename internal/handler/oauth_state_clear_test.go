//nolint:wsl_v5,paralleltest // Contract tests group isolated HTTP setup, action, and assertions tightly.
package handler_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/api"
)

func assertOAuthStateCleared(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()

	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "oauth_state" && cookie.MaxAge < 0 && cookie.Value == "" {
			return
		}
	}

	t.Fatalf("Set-Cookie = %q, want oauth_state cleared", response.Header().Values("Set-Cookie"))
}

// Hypothesis (audit): an OAuth flow abandoned before sign-out or before
// another sign-in leaves its state cookie in the browser, so the next person
// to use it can finish the flow under the new session.
func TestLogoutAndSignInClearAbandonedOAuthState(t *testing.T) {
	newHandler := func() interface {
		APILogout(w http.ResponseWriter, r *http.Request) error
		APIPasswordAuth(w http.ResponseWriter, r *http.Request) error
		APIVerifyEmailChallenge(w http.ResponseWriter, r *http.Request) error
		APIResetPassword(w http.ResponseWriter, r *http.Request) error
	} {
		return newContractAuthHandler(newContractAuthService(), newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
	}
	withState := func(request *http.Request) *http.Request {
		request.AddCookie(&http.Cookie{Name: "oauth_state", Value: "v2.abandoned.flow"})

		return request
	}

	t.Run("logout", func(t *testing.T) {
		for name, ctx := range map[string]context.Context{"with an access token": contractCtx(), "anonymous": context.Background()} {
			response := serveAPI(withState(newAPIRequest(ctx, http.MethodPost, "/v1/auth/logout", "", "")), newHandler().APILogout)
			assertStatus(t, response, http.StatusNoContent)
			if t.Failed() {
				t.Fatalf("logout %s", name)
			}
			assertOAuthStateCleared(t, response)
		}
	})

	t.Run("password sign-in", func(t *testing.T) {
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/password",
			`{"email":"user@example.com","password":"correct-password"}`, api.JSONContentType)
		response := serveAPI(withState(request), newHandler().APIPasswordAuth)
		assertStatus(t, response, http.StatusOK)
		assertOAuthStateCleared(t, response)
	})

	t.Run("email-code sign-in", func(t *testing.T) {
		request := newAPIRequest(contractConfigCtx(context.Background()), http.MethodPost, "/v1/auth/email-challenges/id/verify", `{"code":"ABCD-EFGH"}`, api.JSONContentType)
		request.SetPathValue("id", "00000000-0000-4000-8000-000000000001")
		request.AddCookie(&http.Cookie{Name: "email_sign_in_challenge_secret", Value: "email-challenge-secret"})
		response := serveAPI(withState(request), newHandler().APIVerifyEmailChallenge)
		assertStatus(t, response, http.StatusOK)
		assertOAuthStateCleared(t, response)
	})

	t.Run("password reset sign-in", func(t *testing.T) {
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/reset-password",
			`{"new_password":"correct horse battery","confirm_password":"correct horse battery"}`, api.JSONContentType)
		request.AddCookie(&http.Cookie{Name: "password_reset_grant", Value: "reset-grant-secret"})
		response := serveAPI(withState(request), newHandler().APIResetPassword)
		assertStatus(t, response, http.StatusOK)
		assertOAuthStateCleared(t, response)
	})
}
