//nolint:wsl_v5,paralleltest // Contract tests group isolated HTTP setup, action, and assertions tightly.
package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/handler"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/service/payment"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	contractUserID    = "user-contract-1"
	contractSessionID = "session-contract-1"
	contractGoalID    = "550e8400-e29b-41d4-a716-446655440000"
	contractEmail     = "user@example.com"
)

var (
	errContractProviderDown   = errors.New("provider down")
	errContractRepositoryDown = errors.New("session repository unavailable")
	errContractNotImplemented = errors.New("not implemented")
)

func contractNow() time.Time {
	return time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
}

//nolint:gocognit,maintidx // Subtests intentionally keep related auth API contracts together.
func TestAuthHandlerRequestContracts(t *testing.T) {
	t.Parallel()

	t.Run("password login normalizes credentials and returns sanitized session", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		userReader := newContractUserReader()
		profileReader := newContractProfileReader()
		subscriptionReader := newContractSubscriptionReader()
		authHandler := newContractAuthHandler(authService, userReader, profileReader, subscriptionReader)
		request := newAPIRequest(
			context.Background(),
			http.MethodPost,
			"/v1/auth/password",
			`{"email":"  USER@Example.COM  ","password":"correct-password"}`,
			api.JSONContentType,
		)
		request.Header.Set("User-Agent", "contract-agent")
		response := serveAPI(request, authHandler.APIPasswordAuth)

		assertStatus(t, response, http.StatusOK)
		assertJSONContentType(t, response)
		if authService.loginEmail != contractEmail {
			t.Fatalf("Login email = %q, want normalized %s", authService.loginEmail, contractEmail)
		}
		if authService.loginPassword != "correct-password" {
			t.Fatalf("Login password = %q, want request password", authService.loginPassword)
		}
		if authService.createSessionUserID != contractUserID {
			t.Fatalf("CreateSession userID = %q, want %q", authService.createSessionUserID, contractUserID)
		}
		if authService.createSessionInfo.UserAgent != "contract-agent" || authService.createSessionInfo.IPAddress != "203.0.113.10" {
			t.Fatalf("CreateSession info = %#v", authService.createSessionInfo)
		}
		assertBodyNotContains(t, response, "password_hash", "hash-material", contractRefreshToken, contractAccessToken)
		assertSessionCookiesSet(t, response)
		assertJSONPath(t, response, "authenticated", true)
		assertJSONPath(t, response, "recent_auth.verified", true)
		assertJSONPath(t, response, "recent_auth.expires_at", contractNow().Add(15*time.Minute).Format(time.RFC3339))
		assertJSONPath(t, response, "user.email", contractEmail)
		assertJSONPath(t, response, "user.has_password", true)
	})

	t.Run("reset password requires browser grant cookie before body is trusted", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/reset-password", `{"new_password":"correct horse battery","confirm_password":"correct horse battery"}`, api.JSONContentType)
		response := serveAPI(request, authHandler.APIResetPassword)

		assertProblemResponse(t, response, http.StatusUnauthorized, "unauthorized")
		if authService.resetPasswordCalls != 0 {
			t.Fatalf("ResetPassword calls = %d, want 0 without grant cookie", authService.resetPasswordCalls)
		}
	})

	t.Run("reset password consumes grant cookie and returns sanitized session", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/reset-password", `{"new_password":"correct horse battery","confirm_password":"correct horse battery"}`, api.JSONContentType)
		request.AddCookie(&http.Cookie{Name: "password_reset_grant", Value: "reset-grant-secret"})
		response := serveAPI(request, authHandler.APIResetPassword)

		assertStatus(t, response, http.StatusOK)
		if authService.resetPasswordGrant != "reset-grant-secret" || authService.resetPasswordNewPassword != "correct horse battery" {
			t.Fatalf("ResetPassword input = grant %q password %q", authService.resetPasswordGrant, authService.resetPasswordNewPassword)
		}
		assertSessionCookiesSet(t, response)
		if got := countSetCookies(response, "password_reset_grant"); got != 1 {
			t.Fatalf("password reset clear cookie count = %d, want 1", got)
		}
		assertJSONPath(t, response, "recent_auth.verified", true)
		assertBodyNotContains(t, response, "correct horse battery", "reset-grant-secret", contractRefreshToken, contractAccessToken, "password_hash")
	})

	t.Run("onboarding trims name and uses authenticated user id", func(t *testing.T) {
		t.Parallel()

		userReader := newContractUserReader()
		accountHandler := handler.NewAccountHandler(newContractAuthService(), userReader, &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/auth/onboarding", `{"name":"  Ada Lovelace  "}`, api.JSONContentType)
		response := serveAPI(request, accountHandler.APICompleteOnboarding)

		assertStatus(t, response, http.StatusNoContent)
		if userReader.completeOnboardingUserID != contractUserID || userReader.completeOnboardingName != "Ada Lovelace" {
			t.Fatalf("CompleteOnboarding input = userID %q name %q", userReader.completeOnboardingUserID, userReader.completeOnboardingName)
		}
		assertEmptyBody(t, response)
	})

	t.Run("logout passes both credentials and clears both cookies", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/auth/logout", "", "")
		request.AddCookie(&http.Cookie{Name: "access_token", Value: contractAccessToken})
		request.AddCookie(&http.Cookie{Name: "refresh_token", Value: contractRefreshToken})
		response := serveAPI(request, authHandler.APILogout)

		assertStatus(t, response, http.StatusNoContent)
		if authService.logoutUserID != contractUserID || authService.logoutSessionID != contractSessionID ||
			authService.logoutRefreshToken != contractRefreshToken {
			t.Fatalf("Logout input = userID %q sessionID %q refresh token present %t",
				authService.logoutUserID, authService.logoutSessionID, authService.logoutRefreshToken != "")
		}
		assertSessionCookiesCleared(t, response)
	})

	// Hypothesis: logout needs a valid access token, so a browser whose access
	// token expired cannot sign out and keeps a usable refresh cookie.
	t.Run("logout without an access token uses the refresh cookie and clears both cookies", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/logout", "", "")
		request.AddCookie(&http.Cookie{Name: "refresh_token", Value: contractRefreshToken})
		response := serveAPI(request, authHandler.APILogout)

		assertStatus(t, response, http.StatusNoContent)
		if authService.logoutUserID != "" || authService.logoutSessionID != "" || authService.logoutRefreshToken != contractRefreshToken {
			t.Fatalf("Logout input = userID %q sessionID %q, want refresh-cookie logout", authService.logoutUserID, authService.logoutSessionID)
		}
		assertSessionCookiesCleared(t, response)
	})

	t.Run("logout with no credentials still returns 204 and clears cookies", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/logout", "", "")
		response := serveAPI(request, authHandler.APILogout)

		assertStatus(t, response, http.StatusNoContent)
		assertSessionCookiesCleared(t, response)
	})

	t.Run("logout propagates durable session deletion failures", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authService.logoutErr = errContractRepositoryDown
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/auth/logout", "", "")
		response := serveAPI(request, authHandler.APILogout)

		assertProblemResponse(t, response, http.StatusInternalServerError, "internal_error")
		if cookies := response.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("cookies after failed logout = %#v, want none", cookies)
		}
		assertBodyNotContains(t, response, errContractRepositoryDown.Error())
	})

	t.Run("sign in methods uses authenticated user and response hides identity internals", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractCtx(), http.MethodGet, "/v1/account/sign-in-methods", "", "")
		response := serveAPI(request, authHandler.APISignInMethods)

		assertStatus(t, response, http.StatusOK)
		if authService.signInMethodsUserID != contractUserID {
			t.Fatalf("SignInMethods userID = %q, want authenticated user", authService.signInMethodsUserID)
		}
		assertJSONPath(t, response, "password.enabled", true)
		assertJSONPath(t, response, "email_code.email", contractEmail)
		assertBodyNotContains(t, response, "provider_subject", contractUserID)
	})

	t.Run("recent auth password uses authenticated session and returns no content", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/auth/recent/password", `{"password":"correct-password"}`, api.JSONContentType)
		response := serveAPI(request, authHandler.APIConfirmRecentAuthPassword)

		assertStatus(t, response, http.StatusNoContent)
		if authService.recentAuthUserID != contractUserID ||
			authService.recentAuthSessionIDInput != contractSessionID ||
			authService.recentAuthPassword != "correct-password" {
			t.Fatalf("ConfirmRecentAuthPassword input = userID %q sessionID %q password %q", authService.recentAuthUserID, authService.recentAuthSessionIDInput, authService.recentAuthPassword)
		}
	})

	t.Run("recent auth oauth validates provider and starts bound oauth state", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractConfigCtx(contractCtx()), http.MethodPost, "/v1/auth/recent/oauth/google", `{}`, api.JSONContentType)
		request.SetPathValue("provider", "google")
		response := serveAPI(request, authHandler.APIStartRecentAuthOAuth)

		assertStatus(t, response, http.StatusOK)
		if authService.recentAuthOAuthUserID != contractUserID || authService.recentAuthOAuthProvider != model.OAuthProviderGoogle {
			t.Fatalf("StartRecentAuthOAuth input = userID %q provider %q", authService.recentAuthOAuthUserID, authService.recentAuthOAuthProvider)
		}
		var body struct {
			AuthorizationURL string `json:"authorization_url"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode oauth start response: %v", err)
		}
		if !strings.HasPrefix(body.AuthorizationURL, "https://accounts.google.com/o/oauth2/auth?") ||
			!strings.Contains(body.AuthorizationURL, "redirect_uri=https%3A%2F%2Fapi.example.test%2Fauth%2Fgoogle%2Fcallback") ||
			!strings.Contains(body.AuthorizationURL, "state=") {
			t.Fatalf("authorization_url = %q, want Google OAuth URL with callback and state", body.AuthorizationURL)
		}
		if got := countSetCookies(response, "oauth_state"); got != 1 {
			t.Fatalf("oauth_state cookie count = %d, want 1", got)
		}
	})
}

func TestEmailChallengeHandlerContracts(t *testing.T) {
	t.Run("password reset challenge normalizes email and returns browser-bound challenge", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/password-reset/email-challenges", `{"email":" Missing@Example.COM "}`, api.JSONContentType)
		response := serveAPI(request, authHandler.APIStartPasswordResetChallenge)

		assertStatus(t, response, http.StatusAccepted)
		if authService.passwordResetEmail != "missing@example.com" {
			t.Fatalf("StartPasswordReset email = %q, want normalized missing@example.com", authService.passwordResetEmail)
		}
		assertJSONPath(t, response, "status", "accepted")
		assertJSONPath(t, response, "challenge_id", "00000000-0000-4000-8000-000000000003")
		assertBodyNotContains(t, response, "password-reset-challenge-secret", "ABCD-EFGH")
		if got := countSetCookies(response, "password_reset_email_challenge_secret"); got != 1 {
			t.Fatalf("password reset challenge cookies = %d, want 1", got)
		}
	})

	t.Run("password reset verification requires browser proof and creates grant", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/password-reset/email-challenges/id/verify", `{"code":" abcd-efgh "}`, api.JSONContentType)
		request.SetPathValue("id", "00000000-0000-4000-8000-000000000003")
		request.AddCookie(&http.Cookie{Name: "password_reset_email_challenge_secret", Value: "password-reset-challenge-secret"})
		response := serveAPI(request, authHandler.APIVerifyPasswordResetChallenge)

		assertStatus(t, response, http.StatusNoContent)
		if authService.passwordResetCode != "ABCDEFGH" || authService.passwordResetSecret != "password-reset-challenge-secret" {
			t.Fatalf("password reset proof = %q/%q, want normalized code and browser secret", authService.passwordResetCode, authService.passwordResetSecret)
		}
		if countSetCookies(response, "password_reset_grant") != 1 || countSetCookies(response, "password_reset_email_challenge_secret") != 1 {
			t.Fatalf("password reset verification cookies = %#v, want grant set and challenge cleared", response.Result().Cookies())
		}
	})

	t.Run("sign-in challenge normalizes email and never returns the code", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/email-challenges", `{"email":"  USER@Example.COM  "}`, api.JSONContentType)
		response := serveAPI(request, authHandler.APIStartEmailChallenge)

		assertStatus(t, response, http.StatusAccepted)
		if authService.emailChallengeEmail != contractEmail {
			t.Fatalf("StartEmailSignIn email = %q, want %q", authService.emailChallengeEmail, contractEmail)
		}
		assertJSONPath(t, response, "status", "accepted")
		assertJSONPath(t, response, "challenge_id", "00000000-0000-4000-8000-000000000001")
		assertBodyNotContains(t, response, "ABCD-EFGH", "email-challenge-secret")
		if got := countSetCookies(response, "email_sign_in_challenge_secret"); got != 1 {
			t.Fatalf("challenge cookies = %d, want 1", got)
		}
	})

	t.Run("sign-in verification normalizes code and requires browser proof", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractConfigCtx(context.Background()), http.MethodPost, "/v1/auth/email-challenges/id/verify", `{"code":" abcd-efgh "}`, api.JSONContentType)
		request.SetPathValue("id", "00000000-0000-4000-8000-000000000001")
		request.AddCookie(&http.Cookie{Name: "email_sign_in_challenge_secret", Value: "email-challenge-secret"})
		response := serveAPI(request, authHandler.APIVerifyEmailChallenge)

		assertStatus(t, response, http.StatusOK)
		if authService.emailChallengeCode != "ABCDEFGH" || authService.emailChallengeSecret != "email-challenge-secret" {
			t.Fatalf("verification proof = %q/%q, want normalized code and browser secret", authService.emailChallengeCode, authService.emailChallengeSecret)
		}
		assertJSONPath(t, response, "authenticated", true)
		assertSessionCookiesSet(t, response)
		if countSetCookies(response, "email_sign_in_challenge_secret") != 1 {
			t.Fatalf("verification cookies = %#v, want challenge cleared", response.Result().Cookies())
		}
	})

	t.Run("malformed code is validation error before service", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/email-challenges/id/verify", `{"code":"O0IL-1234"}`, api.JSONContentType)
		request.SetPathValue("id", "00000000-0000-4000-8000-000000000001")
		request.AddCookie(&http.Cookie{Name: "email_sign_in_challenge_secret", Value: "email-challenge-secret"})
		response := serveAPI(request, authHandler.APIVerifyEmailChallenge)

		assertStatus(t, response, http.StatusUnprocessableEntity)
		if authService.emailChallengeCompleteCalls != 0 {
			t.Fatalf("CompleteEmailSignIn calls = %d, want 0", authService.emailChallengeCompleteCalls)
		}
	})

	t.Run("wrong code is uniform unauthorized and retains browser proof", func(t *testing.T) {
		authService := newContractAuthService()
		authService.emailChallengeCompleteErr = identity.ErrEmailAuthCodeInvalid
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/email-challenges/id/verify", `{"code":"ABCD-EFGH"}`, api.JSONContentType)
		request.SetPathValue("id", "00000000-0000-4000-8000-000000000001")
		request.AddCookie(&http.Cookie{Name: "email_sign_in_challenge_secret", Value: "email-challenge-secret"})
		response := serveAPI(request, authHandler.APIVerifyEmailChallenge)

		assertStatus(t, response, http.StatusUnauthorized)
		assertJSONPath(t, response, "code", "invalid_email_code")
		if countSetCookies(response, "email_sign_in_challenge_secret") != 0 {
			t.Fatal("retryable failure cleared challenge cookie")
		}
	})

	t.Run("recent-auth challenge is bound to authenticated user and session", func(t *testing.T) {
		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
			Subject:   contractUserID,
			Kind:      model.CredentialKindSession,
			SessionID: contractSessionID,
		})
		startResponse := serveAPI(newAPIRequest(ctx, http.MethodPost, "/v1/auth/recent/email-challenges", "", ""), authHandler.APIStartRecentEmailChallenge)
		assertStatus(t, startResponse, http.StatusAccepted)

		request := newAPIRequest(ctx, http.MethodPost, "/v1/auth/recent/email-challenges/id/verify", `{"code":"jkmn pqrs"}`, api.JSONContentType)
		request.SetPathValue("id", "00000000-0000-4000-8000-000000000002")
		request.AddCookie(&http.Cookie{Name: "recent_auth_email_challenge_secret", Value: "recent-email-challenge-secret"})
		response := serveAPI(request, authHandler.APIVerifyRecentEmailChallenge)
		assertStatus(t, response, http.StatusNoContent)
		if authService.recentEmailChallengeCode != "JKMNPQRS" || authService.recentEmailChallengeUserID != contractUserID || authService.recentEmailChallengeSessionID != contractSessionID {
			t.Fatalf("recent verification inputs = %q/%q/%q", authService.recentEmailChallengeCode, authService.recentEmailChallengeUserID, authService.recentEmailChallengeSessionID)
		}
		// Hypothesis: recent-auth confirmation leaves the old auth_time in the browser.
		if got := setCookieValue(response, "access_token"); got != contractReissuedAccessToken {
			t.Fatalf("access_token cookie = %q, want reissued token", got)
		}
		if countSetCookies(response, "refresh_token") != 0 {
			t.Fatal("recent-auth confirmation rotated the refresh token")
		}
	})
}

func TestAccountSessionHandlerContracts(t *testing.T) {
	t.Parallel()

	t.Run("list sessions marks current session and hides secret material", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		now := timestamp.Now()
		authService.sessions = []*model.Session{
			{
				ID:                   contractSessionID,
				UserID:               contractUserID,
				TokenHash:            "current-session-digest",
				UserAgent:            "current-agent",
				IPAddress:            "203.0.113.10",
				CreatedAt:            now,
				LastSeenAt:           now,
				ExpiresAt:            timestamp.From(time.Now().Add(time.Hour)),
				RecentAuthVerifiedAt: now,
			},
			{
				ID:                   "550e8400-e29b-41d4-a716-446655440001",
				UserID:               contractUserID,
				TokenHash:            "other-session-digest",
				UserAgent:            "other-agent",
				IPAddress:            "203.0.113.11",
				CreatedAt:            timestamp.From(time.Now().Add(-2 * time.Hour)),
				LastSeenAt:           timestamp.From(time.Now().Add(-90 * time.Minute)),
				ExpiresAt:            timestamp.From(time.Now().Add(time.Hour)),
				RecentAuthVerifiedAt: now,
			},
		}
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodGet, "/v1/account/sessions", "", "")
		response := serveAPI(request, accountHandler.APIAccountSessions)

		assertStatus(t, response, http.StatusOK)
		if authService.listSessionsUserID != contractUserID {
			t.Fatalf("ListUserSessions userID = %q, want authenticated user", authService.listSessionsUserID)
		}
		var body struct {
			Items []struct {
				ID      string `json:"id"`
				Current bool   `json:"current"`
				Status  string `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode sessions response: %v; body = %s", err, response.Body.String())
		}
		if len(body.Items) != 2 {
			t.Fatalf("items count = %d, want 2", len(body.Items))
		}
		if body.Items[0].ID != contractSessionID || !body.Items[0].Current || body.Items[0].Status != "active" {
			t.Fatalf("current item = %#v, want current active session", body.Items[0])
		}
		if body.Items[1].Status != "active" {
			t.Fatalf("item statuses = %#v, want active sessions only", body.Items)
		}
		assertBodyNotContains(t, response, "token_hash", "current-session-digest", "recent_auth_verified_at")
	})

	t.Run("delete session uses authenticated ownership and clears current session cookie", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		currentSessionID := "550e8400-e29b-41d4-a716-446655440000"
		ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{Subject: contractUserID, Kind: model.CredentialKindSession, SessionID: currentSessionID})
		request := newAPIRequest(ctx, http.MethodDelete, "/v1/account/sessions/"+currentSessionID, "", "")
		request.SetPathValue("id", currentSessionID)
		response := serveAPI(request, accountHandler.APIDeleteAccountSession)

		assertStatus(t, response, http.StatusNoContent)
		if authService.deleteUserSessionUserID != contractUserID || authService.deleteUserSessionID != currentSessionID {
			t.Fatalf("DeleteUserSession input = userID %q sessionID %q", authService.deleteUserSessionUserID, authService.deleteUserSessionID)
		}
		assertSessionCookiesCleared(t, response)
	})

	t.Run("delete other session does not clear current session cookie", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		otherSessionID := "550e8400-e29b-41d4-a716-446655440001"
		request := newAPIRequest(contractCtx(), http.MethodDelete, "/v1/account/sessions/"+otherSessionID, "", "")
		request.SetPathValue("id", otherSessionID)
		response := serveAPI(request, accountHandler.APIDeleteAccountSession)

		assertStatus(t, response, http.StatusNoContent)
		if authService.deleteUserSessionUserID != contractUserID || authService.deleteUserSessionID != otherSessionID {
			t.Fatalf("DeleteUserSession input = userID %q sessionID %q", authService.deleteUserSessionUserID, authService.deleteUserSessionID)
		}
		if cookies := response.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("deleting another session changed cookies: %#v", cookies)
		}
	})

	t.Run("delete missing session maps to not found", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authService.deleteUserSessionErr = identity.ErrSessionNotFound
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		sessionID := "550e8400-e29b-41d4-a716-446655440003"
		request := newAPIRequest(contractCtx(), http.MethodDelete, "/v1/account/sessions/"+sessionID, "", "")
		request.SetPathValue("id", sessionID)
		response := serveAPI(request, accountHandler.APIDeleteAccountSession)

		assertProblemResponse(t, response, http.StatusNotFound, "session_not_found")
	})
}

// Hypothesis (audit): a revoked session's access token changes the password.
func TestAccountHandlerChangePasswordRevokedSession(t *testing.T) {
	t.Parallel()

	t.Run("change password with a revoked session is unauthorized and clears cookies", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authService.updatePasswordErr = identity.ErrSessionNotActive
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password", `{"current_password":"old","new_password":"correct horse battery","confirm_password":"correct horse battery"}`, api.JSONContentType)
		response := serveAPI(request, accountHandler.APIChangePassword)

		assertStatus(t, response, http.StatusUnauthorized)
		if countSetCookies(response, "access_token") != 1 || countSetCookies(response, "refresh_token") != 1 {
			t.Fatal("revoked-session password change did not clear the auth cookies")
		}
	})
}

//nolint:gocognit // Subtests intentionally keep related account API contracts together.
func TestAccountHandlerContracts(t *testing.T) {
	t.Parallel()

	t.Run("email change challenge normalizes input and uses authenticated session", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		userReader := newContractUserReader()
		accountHandler := handler.NewAccountHandler(authService, userReader, &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/email-challenges", `{"email":"  NEW@Example.COM  "}`, api.JSONContentType)
		response := serveAPI(request, accountHandler.APIStartEmailChangeChallenge)

		assertStatus(t, response, http.StatusAccepted)
		assertJSONPath(t, response, "challenge_id", "00000000-0000-4000-8000-000000000004")
		if countSetCookies(response, "email_change_challenge_secret") != 1 {
			t.Fatalf("email change challenge cookies = %#v", response.Result().Cookies())
		}
		if userReader.byID != "" {
			t.Fatalf("ByID id = %q, want no handler-side user lookup", userReader.byID)
		}
		if authService.emailChangeUserID != contractUserID ||
			authService.emailChangeSessionID != contractSessionID ||
			authService.emailChangeNewEmail != "new@example.com" {
			t.Fatalf(
				"RequestEmailChange input = userID %q sessionID %q email %q",
				authService.emailChangeUserID,
				authService.emailChangeSessionID,
				authService.emailChangeNewEmail,
			)
		}
	})

	t.Run("email change challenge maps duplicate email to validation field", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authService.emailChangeErr = identity.ErrEmailAlreadyExists
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/email-challenges", `{"email":"new@example.com"}`, api.JSONContentType)
		response := serveAPI(request, accountHandler.APIStartEmailChangeChallenge)

		assertProblemResponse(t, response, http.StatusUnprocessableEntity, "validation_error")
		assertJSONPath(t, response, "fields.email", "Email already exists.")
	})

	t.Run("email change verification is bound to current user and session", func(t *testing.T) {
		authService := newContractAuthService()
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/email-challenges/id/verify", `{"code":" jkmn-pqrs "}`, api.JSONContentType)
		request.SetPathValue("id", "00000000-0000-4000-8000-000000000004")
		request.AddCookie(&http.Cookie{Name: "email_change_challenge_secret", Value: "email-change-challenge-secret"})
		response := serveAPI(request, accountHandler.APIVerifyEmailChangeChallenge)

		assertStatus(t, response, http.StatusOK)
		if authService.emailChangeCode != "JKMNPQRS" || authService.emailChangeSecret != "email-change-challenge-secret" ||
			authService.emailChangeUserID != contractUserID || authService.emailChangeSessionID != contractSessionID {
			t.Fatalf("CompleteEmailChange inputs = code %q secret %q user %q session %q", authService.emailChangeCode, authService.emailChangeSecret, authService.emailChangeUserID, authService.emailChangeSessionID)
		}
		assertJSONPath(t, response, "email", contractEmail)
		if countSetCookies(response, "email_change_challenge_secret") != 1 {
			t.Fatal("successful email change did not clear challenge cookie")
		}
	})

	t.Run("change password passes session scoped ownership", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password", `{"current_password":"old","new_password":"correct horse battery","confirm_password":"correct horse battery"}`, api.JSONContentType)
		response := serveAPI(request, accountHandler.APIChangePassword)

		assertStatus(t, response, http.StatusNoContent)
		assertEmptyBody(t, response)
		if authService.updatePasswordUserID != contractUserID || authService.updatePasswordSessionID != contractSessionID {
			t.Fatalf("UpdatePassword scoped to userID %q sessionID %q", authService.updatePasswordUserID, authService.updatePasswordSessionID)
		}
		// The replacement session's cookies are set; status and body are unchanged.
		if countSetCookies(response, "access_token") != 1 || countSetCookies(response, "refresh_token") != 1 {
			t.Fatal("password change did not set the replacement session's cookies")
		}
	})

	t.Run("set password returns no content and uses authenticated user", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		accountHandler := handler.NewAccountHandler(authService, newContractUserReader(), &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password/set", `{"new_password":"correct horse battery","confirm_password":"correct horse battery"}`, api.JSONContentType)
		response := serveAPI(request, accountHandler.APISetPassword)

		assertStatus(t, response, http.StatusNoContent)
		assertEmptyBody(t, response)
		if authService.setPasswordUserID != contractUserID || authService.setPasswordValue != "correct horse battery" {
			t.Fatalf("SetPassword input = userID %q password %q", authService.setPasswordUserID, authService.setPasswordValue)
		}
	})

	t.Run("change password mismatch returns lower snake case field", func(t *testing.T) {
		t.Parallel()

		accountHandler := handler.NewAccountHandler(newContractAuthService(), newContractUserReader(), &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password", `{"current_password":"old","new_password":"correct horse battery","confirm_password":"wrong horse battery"}`, api.JSONContentType)
		response := serveAPI(request, accountHandler.APIChangePassword)

		assertProblemResponse(t, response, http.StatusUnprocessableEntity, "validation_error")
		assertJSONPath(t, response, "fields.confirm_password", "Values do not match.")
	})

	t.Run("oauth disconnect uses authenticated user and provider path", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractCtx(), http.MethodDelete, "/v1/account/oauth/google", "", "")
		request.SetPathValue("provider", "google")
		response := serveAPI(request, authHandler.APIDisconnectOAuth)

		assertStatus(t, response, http.StatusNoContent)
		if authService.disconnectOAuthUserID != contractUserID || authService.disconnectOAuthProvider != model.OAuthProviderGoogle {
			t.Fatalf("DisconnectOAuth input = userID %q provider %q", authService.disconnectOAuthUserID, authService.disconnectOAuthProvider)
		}
	})

	t.Run("oauth connect rejects unsupported provider before service work", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authHandler := newContractAuthHandler(authService, newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/oauth/slack/connect", "", "")
		request.SetPathValue("provider", "slack")
		response := serveAPI(request, authHandler.APIStartOAuthConnect)

		assertProblemResponse(t, response, http.StatusUnprocessableEntity, "validation_error")
		assertJSONPath(t, response, "fields.provider", "Must be one of: google, github.")
	})

	t.Run("delete account maps active subscription and does not delete session", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		userReader := newContractUserReader()
		userReader.deleteAccountErr = service.ErrActiveSubscription
		accountHandler := handler.NewAccountHandler(authService, userReader, &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodDelete, "/v1/account", `{"delete_confirmation":" DELETE "}`, api.JSONContentType)
		request.AddCookie(&http.Cookie{Name: "access_token", Value: contractAccessToken})
		response := serveAPI(request, accountHandler.APIDeleteAccount)

		assertProblemResponse(t, response, http.StatusConflict, "active_subscription")
		if userReader.deleteAccountUserID != contractUserID {
			t.Fatalf("DeleteAccount userID = %q, want authenticated user", userReader.deleteAccountUserID)
		}
		if authService.deleteUserSessionID != "" {
			t.Fatalf("DeleteUserSession sessionID = %q, want no session delete on failed account delete", authService.deleteUserSessionID)
		}
	})

	t.Run("delete account maps a reserved checkout and preserves the session cookie", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		userReader := newContractUserReader()
		userReader.deleteAccountErr = service.ErrCheckoutPending
		accountHandler := handler.NewAccountHandler(authService, userReader, &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodDelete, "/v1/account", `{"delete_confirmation":"DELETE"}`, api.JSONContentType)
		request.AddCookie(&http.Cookie{Name: "access_token", Value: contractAccessToken})
		response := serveAPI(request, accountHandler.APIDeleteAccount)

		assertProblemResponse(t, response, http.StatusConflict, "checkout_pending")
		if cookies := response.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("failed account deletion changed cookies: %#v", cookies)
		}
	})

	t.Run("delete account clears cookie without deleting session separately", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		userReader := newContractUserReader()
		accountHandler := handler.NewAccountHandler(authService, userReader, &contractFileService{}, contractAuthCookies())
		request := newAPIRequest(contractCtx(), http.MethodDelete, "/v1/account", `{"delete_confirmation":" DELETE "}`, api.JSONContentType)
		response := serveAPI(request, accountHandler.APIDeleteAccount)

		assertStatus(t, response, http.StatusNoContent)
		if userReader.deleteAccountUserID != contractUserID {
			t.Fatalf("DeleteAccount userID = %q, want authenticated user", userReader.deleteAccountUserID)
		}
		if authService.deleteUserSessionID != "" {
			t.Fatalf("DeleteUserSession sessionID = %q, want cascade-only account cleanup", authService.deleteUserSessionID)
		}
		assertSessionCookiesCleared(t, response)
	})
}

func TestPasswordRequestByteLimitContracts(t *testing.T) {
	t.Parallel()

	overLimit := strings.Repeat("🙂", 19)
	atLimit := strings.Repeat("🙂", 18)
	requestBody := func(currentPassword, password string) string {
		body := map[string]string{"new_password": password, "confirm_password": password}
		if currentPassword != "" {
			body["current_password"] = currentPassword
		}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal password request: %v", err)
		}

		return string(encoded)
	}

	tests := []struct {
		name        string
		password    string
		wantStatus  int
		wantMessage string
		serve       func(string) *httptest.ResponseRecorder
	}{
		{name: "change rejects multibyte over limit", password: overLimit, wantStatus: http.StatusUnprocessableEntity, wantMessage: "Password must be at most 72 bytes.", serve: func(password string) *httptest.ResponseRecorder {
			h := handler.NewAccountHandler(newContractAuthService(), newContractUserReader(), &contractFileService{}, contractAuthCookies())

			return serveAPI(newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password", requestBody("old", password), api.JSONContentType), h.APIChangePassword)
		}},
		{name: "change accepts exact byte limit", password: atLimit, wantStatus: http.StatusNoContent, serve: func(password string) *httptest.ResponseRecorder {
			h := handler.NewAccountHandler(newContractAuthService(), newContractUserReader(), &contractFileService{}, contractAuthCookies())

			return serveAPI(newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password", requestBody("old", password), api.JSONContentType), h.APIChangePassword)
		}},
		{name: "set rejects multibyte over limit", password: overLimit, wantStatus: http.StatusUnprocessableEntity, wantMessage: "Password must be at most 72 bytes.", serve: func(password string) *httptest.ResponseRecorder {
			h := handler.NewAccountHandler(newContractAuthService(), newContractUserReader(), &contractFileService{}, contractAuthCookies())

			return serveAPI(newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password/set", requestBody("", password), api.JSONContentType), h.APISetPassword)
		}},
		{name: "set rejects common password with polished message", password: "password1234", wantStatus: http.StatusUnprocessableEntity, wantMessage: "Password is too common.", serve: func(password string) *httptest.ResponseRecorder {
			h := handler.NewAccountHandler(newContractAuthService(), newContractUserReader(), &contractFileService{}, contractAuthCookies())

			return serveAPI(newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password/set", requestBody("", password), api.JSONContentType), h.APISetPassword)
		}},
		{name: "set accepts exact byte limit", password: atLimit, wantStatus: http.StatusNoContent, serve: func(password string) *httptest.ResponseRecorder {
			h := handler.NewAccountHandler(newContractAuthService(), newContractUserReader(), &contractFileService{}, contractAuthCookies())

			return serveAPI(newAPIRequest(contractCtx(), http.MethodPost, "/v1/account/password/set", requestBody("", password), api.JSONContentType), h.APISetPassword)
		}},
		{name: "reset rejects multibyte over limit", password: overLimit, wantStatus: http.StatusUnprocessableEntity, wantMessage: "Password must be at most 72 bytes.", serve: func(password string) *httptest.ResponseRecorder {
			h := newContractAuthHandler(newContractAuthService(), newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
			request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/reset-password", requestBody("", password), api.JSONContentType)
			request.AddCookie(&http.Cookie{Name: "password_reset_grant", Value: "reset-grant-secret"})

			return serveAPI(request, h.APIResetPassword)
		}},
		{name: "reset accepts exact byte limit", password: atLimit, wantStatus: http.StatusOK, serve: func(password string) *httptest.ResponseRecorder {
			h := newContractAuthHandler(newContractAuthService(), newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader())
			request := newAPIRequest(context.Background(), http.MethodPost, "/v1/auth/reset-password", requestBody("", password), api.JSONContentType)
			request.AddCookie(&http.Cookie{Name: "password_reset_grant", Value: "reset-grant-secret"})

			return serveAPI(request, h.APIResetPassword)
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			response := test.serve(test.password)
			if test.wantStatus == http.StatusUnprocessableEntity {
				assertProblemResponse(t, response, test.wantStatus, "validation_error")
				assertJSONPath(t, response, "fields.new_password", test.wantMessage)

				return
			}

			assertStatus(t, response, test.wantStatus)
		})
	}
}

func TestProfileSessionAndMeHandlerContracts(t *testing.T) {
	t.Parallel()

	t.Run("profile name patch trims and rejects ownership fields", func(t *testing.T) {
		t.Parallel()

		profileReader := newContractProfileReader()
		profileHandler := handler.NewProfileHandler(profileReader)

		rejected := newAPIRequest(contractCtx(), http.MethodPatch, "/v1/profile/name", `{"user_id":"attacker"}`, api.MergePatchContentType)
		rejectedResponse := serveAPI(rejected, profileHandler.APIUpdateName)
		assertProblemResponse(t, rejectedResponse, http.StatusBadRequest, "bad_request")
		if profileReader.updateNameCalls != 0 {
			t.Fatalf("UpdateName calls = %d, want 0 for rejected patch", profileReader.updateNameCalls)
		}

		accepted := newAPIRequest(contractCtx(), http.MethodPatch, "/v1/profile/name", `{"name":"  Ada  "}`, api.MergePatchContentType)
		acceptedResponse := serveAPI(accepted, profileHandler.APIUpdateName)
		assertStatus(t, acceptedResponse, http.StatusOK)
		if profileReader.byUserID != contractUserID || profileReader.updateNameUserID != contractUserID || profileReader.updateName != "Ada" {
			t.Fatalf("profile service input = byUserID %q updateUserID %q name %q", profileReader.byUserID, profileReader.updateNameUserID, profileReader.updateName)
		}
	})

	t.Run("session anonymous response contains public config and no service reads", func(t *testing.T) {
		t.Parallel()

		userReader := newContractUserReader()
		profileReader := newContractProfileReader()
		subscriptionReader := newContractSubscriptionReader()
		sessionHandler := handler.NewSessionHandler(userReader, profileReader, subscriptionReader, newContractAuthService(), contractAuthCookies())
		request := newAPIRequest(contractConfigCtx(context.Background()), http.MethodGet, "/v1/session", "", "")
		response := serveAPI(request, sessionHandler.Session)

		assertStatus(t, response, http.StatusOK)
		assertJSONPath(t, response, "authenticated", false)
		assertJSONPath(t, response, "refresh_required", false)
		assertJSONPath(t, response, "csrf_token", "csrf-token-1")
		assertJSONPath(t, response, "recent_auth.verified", false)
		assertJSONPath(t, response, "recent_auth.expires_at", nil)
		assertJSONPath(t, response, "public_config.app_name", "Contract App")
		assertJSONPath(t, response, "public_config.billing_enabled", true)
		if got := response.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Fatalf("Cache-Control = %q, want private, no-store", got)
		}
		if got := response.Header().Get("Pragma"); got != "no-cache" {
			t.Fatalf("Pragma = %q, want no-cache", got)
		}
		if got := response.Header().Get("Vary"); !strings.Contains(got, "Cookie") {
			t.Fatalf("Vary = %q, want Cookie", got)
		}
		if userReader.byID != "" || profileReader.byUserID != "" || subscriptionReader.userID != "" {
			t.Fatalf("anonymous session unexpectedly loaded services: user=%q profile=%q subscription=%q", userReader.byID, profileReader.byUserID, subscriptionReader.userID)
		}
	})

	t.Run("session authenticated response is sanitized and includes entitlements", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		sessionHandler := handler.NewSessionHandler(newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader(), authService, contractAuthCookies())
		request := newAPIRequest(contractConfigCtx(contractCtx()), http.MethodGet, "/v1/session", "", "")
		response := serveAPI(request, sessionHandler.Session)

		assertStatus(t, response, http.StatusOK)
		assertJSONPath(t, response, "authenticated", true)
		assertJSONPath(t, response, "requires_onboarding", false)
		assertJSONPath(t, response, "recent_auth.verified", true)
		assertJSONPath(t, response, "public_config.billing_enabled", true)
		assertJSONPath(t, response, "recent_auth.expires_at", contractNow().Add(15*time.Minute).Format(time.RFC3339))
		assertJSONPath(t, response, "entitlements.can_export", true)
		assertJSONPath(t, response, "refresh_required", false)
		if authService.currentSessionCalls != 1 || authService.recentAuthSessionID != contractSessionID {
			t.Fatalf("session row reads = %d for %q, want one read of %q", authService.currentSessionCalls, authService.recentAuthSessionID, contractSessionID)
		}
		assertBodyNotContains(t, response, "password_hash", "hash-material")
	})

	t.Run("session reports refresh_required without a valid access token but with a refresh cookie", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		userReader := newContractUserReader()
		sessionHandler := handler.NewSessionHandler(userReader, newContractProfileReader(), newContractSubscriptionReader(), authService, contractAuthCookies())
		request := newAPIRequest(contractConfigCtx(context.Background()), http.MethodGet, "/v1/session", "", "")
		request.AddCookie(&http.Cookie{Name: "refresh_token", Value: contractRefreshToken})
		response := serveAPI(request, sessionHandler.Session)

		assertStatus(t, response, http.StatusOK)
		assertJSONPath(t, response, "authenticated", false)
		assertJSONPath(t, response, "refresh_required", true)
		if authService.currentSessionCalls != 0 || userReader.byID != "" {
			t.Fatal("anonymous session response read the session row or user")
		}
		if cookies := response.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("refresh-required response changed cookies: %#v", cookies)
		}
		assertBodyNotContains(t, response, contractRefreshToken)
	})

	// Hypothesis: a valid access token for a revoked session still reports the
	// user as signed in, or reports refresh_required for a dead refresh token.
	t.Run("session with a deleted row is unauthenticated and clears auth cookies", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authService.currentSessionErr = identity.ErrSessionNotActive
		userReader := newContractUserReader()
		sessionHandler := handler.NewSessionHandler(userReader, newContractProfileReader(), newContractSubscriptionReader(), authService, contractAuthCookies())
		request := newAPIRequest(contractConfigCtx(contractCtx()), http.MethodGet, "/v1/session", "", "")
		request.AddCookie(&http.Cookie{Name: "refresh_token", Value: contractRefreshToken})
		response := serveAPI(request, sessionHandler.Session)

		assertStatus(t, response, http.StatusOK)
		assertJSONPath(t, response, "authenticated", false)
		assertJSONPath(t, response, "refresh_required", false)
		assertJSONPath(t, response, "csrf_token", "csrf-token-1")
		assertSessionCookiesCleared(t, response)
		if userReader.byID != "" {
			t.Fatal("revoked session response loaded the user")
		}
	})

	t.Run("session row read failures are internal errors", func(t *testing.T) {
		t.Parallel()

		authService := newContractAuthService()
		authService.currentSessionErr = errContractRepositoryDown
		sessionHandler := handler.NewSessionHandler(newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader(), authService, contractAuthCookies())
		response := serveAPI(newAPIRequest(contractConfigCtx(contractCtx()), http.MethodGet, "/v1/session", "", ""), sessionHandler.Session)

		assertProblemResponse(t, response, http.StatusInternalServerError, "internal_error")
		if cookies := response.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("failed session read changed cookies: %#v", cookies)
		}
	})

	t.Run("session authenticated response includes stale recent auth expiry", func(t *testing.T) {
		t.Parallel()

		expiresAt := contractNow().Add(-time.Minute)
		authService := newContractAuthService()
		authService.recentAuthState = &model.RecentAuthState{Verified: false, ExpiresAt: timestamp.Ptr(expiresAt)}
		sessionHandler := handler.NewSessionHandler(newContractUserReader(), newContractProfileReader(), newContractSubscriptionReader(), authService, contractAuthCookies())
		request := newAPIRequest(contractConfigCtx(contractCtx()), http.MethodGet, "/v1/session", "", "")
		response := serveAPI(request, sessionHandler.Session)

		assertStatus(t, response, http.StatusOK)
		assertJSONPath(t, response, "authenticated", true)
		assertJSONPath(t, response, "recent_auth.verified", false)
		assertJSONPath(t, response, "recent_auth.expires_at", expiresAt.Format(time.RFC3339))
	})

	t.Run("me response uses authenticated user and is sanitized", func(t *testing.T) {
		t.Parallel()

		userReader := newContractUserReader()
		profileReader := newContractProfileReader()
		subscriptionReader := newContractSubscriptionReader()
		meHandler := handler.NewMeHandler(userReader, profileReader, subscriptionReader)
		request := newAPIRequest(contractCtx(), http.MethodGet, "/v1/me", "", "")
		response := serveAPI(request, meHandler.APIGet)

		assertStatus(t, response, http.StatusOK)
		if userReader.byID != contractUserID || profileReader.byUserID != contractUserID || subscriptionReader.userID != contractUserID {
			t.Fatalf("me service inputs = user %q profile %q subscription %q", userReader.byID, profileReader.byUserID, subscriptionReader.userID)
		}
		assertJSONPath(t, response, "user.email", contractEmail)
		assertJSONPath(t, response, "entitlements.goal_limit", float64(25))
		assertBodyNotContains(t, response, "password_hash", "hash-material")
	})
}

func TestGoalHandlerContracts(t *testing.T) {
	t.Parallel()

	t.Run("list uses query defaults, fetches one extra item, and returns next cursor", func(t *testing.T) {
		t.Parallel()

		goalService := newContractGoalService()
		goalHandler := handler.NewGoalHandler(goalService)
		request := newAPIRequest(contractCtx(), http.MethodGet, "/v1/goals?limit=2&cursor=1&sort=title&ignored=1", "", "")
		response := serveAPI(request, goalHandler.APIGoals)

		assertStatus(t, response, http.StatusOK)
		if goalService.goalsUserID != contractUserID || goalService.goalsSort != "title" || goalService.goalsLimit != 3 || goalService.goalsOffset != 1 {
			t.Fatalf("Goals input = userID %q sort %q limit %d offset %d", goalService.goalsUserID, goalService.goalsSort, goalService.goalsLimit, goalService.goalsOffset)
		}
		assertJSONPath(t, response, "limit", float64(2))
		assertJSONPath(t, response, "next_cursor", "3")
	})

	t.Run("create validates body and uses authenticated user", func(t *testing.T) {
		t.Parallel()

		goalService := newContractGoalService()
		goalHandler := handler.NewGoalHandler(goalService)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/goals", `{"title":"Launch","description":"Ship it"}`, api.JSONContentType)
		response := serveAPI(request, goalHandler.APICreate)

		assertStatus(t, response, http.StatusCreated)
		if goalService.createUserID != contractUserID || goalService.createTitle != "Launch" || goalService.createDescription != "Ship it" {
			t.Fatalf("Create input = userID %q title %q description %q", goalService.createUserID, goalService.createTitle, goalService.createDescription)
		}
	})

	t.Run("create maps subscription change to conflict", func(t *testing.T) {
		t.Parallel()

		goalService := newContractGoalService()
		goalService.createErr = service.ErrGoalCreationConflict
		goalHandler := handler.NewGoalHandler(goalService)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/goals", `{"title":"Launch"}`, api.JSONContentType)
		response := serveAPI(request, goalHandler.APICreate)

		assertProblemResponse(t, response, http.StatusConflict, "goal_creation_conflict")
	})

	t.Run("update rejects server managed fields before mutation", func(t *testing.T) {
		t.Parallel()

		goalService := newContractGoalService()
		goalHandler := handler.NewGoalHandler(goalService)
		request := newAPIRequest(contractCtx(), http.MethodPatch, "/v1/goals/"+contractGoalID, `{"status":"completed"}`, api.MergePatchContentType)
		request.SetPathValue("id", contractGoalID)
		response := serveAPI(request, goalHandler.APIUpdate)

		assertProblemResponse(t, response, http.StatusBadRequest, "bad_request")
		if goalService.updateCalls != 0 {
			t.Fatalf("Update calls = %d, want 0 for rejected patch", goalService.updateCalls)
		}
	})

	t.Run("update rejects current step before mutation", func(t *testing.T) {
		t.Parallel()

		goalService := newContractGoalService()
		goalHandler := handler.NewGoalHandler(goalService)
		request := newAPIRequest(contractCtx(), http.MethodPatch, "/v1/goals/"+contractGoalID, `{"current_step":2}`, api.MergePatchContentType)
		request.SetPathValue("id", contractGoalID)
		response := serveAPI(request, goalHandler.APIUpdate)

		assertProblemResponse(t, response, http.StatusBadRequest, "bad_request")
		if goalService.updateCalls != 0 {
			t.Fatalf("UpdateMetadata calls = %d, want 0 for rejected patch", goalService.updateCalls)
		}
	})

	t.Run("update preserves ownership and mutable fields", func(t *testing.T) {
		t.Parallel()

		goalService := newContractGoalService()
		goalHandler := handler.NewGoalHandler(goalService)
		request := newAPIRequest(contractCtx(), http.MethodPatch, "/v1/goals/"+contractGoalID, `{"title":"Updated"}`, api.MergePatchContentType)
		request.SetPathValue("id", contractGoalID)
		response := serveAPI(request, goalHandler.APIUpdate)

		assertStatus(t, response, http.StatusOK)
		if goalService.byIDUserID != contractUserID || goalService.updateUserID != contractUserID {
			t.Fatalf("update ownership = byID %q update %q", goalService.byIDUserID, goalService.updateUserID)
		}
		if goalService.updateGoalID != contractGoalID ||
			goalService.updateTitle != "Updated" ||
			goalService.updateDescription != "Description" {
			t.Fatalf(
				"update metadata input = goal %q title %q description %q",
				goalService.updateGoalID,
				goalService.updateTitle,
				goalService.updateDescription,
			)
		}
		assertJSONPath(t, response, "goal.current_step", float64(2))
	})

	t.Run("entry path validation rejects invalid step", func(t *testing.T) {
		t.Parallel()

		goalService := newContractGoalService()
		goalHandler := handler.NewGoalHandler(goalService)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/goals/"+contractGoalID+"/entries/101/complete", "", "")
		request.SetPathValue("id", contractGoalID)
		request.SetPathValue("step", "101")
		response := serveAPI(request, goalHandler.APICompleteEntry)

		assertProblemResponse(t, response, http.StatusUnprocessableEntity, "validation_error")
		if goalService.completeEntryCalls != 0 {
			t.Fatalf("CompleteEntry calls = %d, want 0", goalService.completeEntryCalls)
		}
	})

	t.Run("entry update rejects unknown fields and uses authenticated user", func(t *testing.T) {
		t.Parallel()

		goalService := newContractGoalService()
		goalHandler := handler.NewGoalHandler(goalService)

		rejected := newAPIRequest(contractCtx(), http.MethodPatch, "/v1/goals/"+contractGoalID+"/entries/1", `{"goal_id":"attacker"}`, api.MergePatchContentType)
		rejected.SetPathValue("id", contractGoalID)
		rejected.SetPathValue("step", "1")
		rejectedResponse := serveAPI(rejected, goalHandler.APIUpdateEntry)
		assertProblemResponse(t, rejectedResponse, http.StatusBadRequest, "bad_request")

		accepted := newAPIRequest(contractCtx(), http.MethodPatch, "/v1/goals/"+contractGoalID+"/entries/1", `{"note":"Updated note"}`, api.MergePatchContentType)
		accepted.SetPathValue("id", contractGoalID)
		accepted.SetPathValue("step", "1")
		acceptedResponse := serveAPI(accepted, goalHandler.APIUpdateEntry)
		assertStatus(t, acceptedResponse, http.StatusOK)
		if goalService.updateEntryUserID != contractUserID || goalService.updateEntryGoalID != contractGoalID || goalService.updatedEntry.Note != "Updated note" {
			t.Fatalf("UpdateEntry input = userID %q goalID %q entry %#v", goalService.updateEntryUserID, goalService.updateEntryGoalID, goalService.updatedEntry)
		}
	})
}

func TestDisabledBillingHandlerContracts(t *testing.T) {
	t.Parallel()

	t.Run("disabled checkout returns unavailable before parsing or dependency work", func(t *testing.T) {
		t.Parallel()

		billingHandler := handler.NewBillingHandler(nil, nil, nil, false)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/billing/checkout", `{`, api.JSONContentType)
		response := serveAPI(request, billingHandler.APICreateCheckout)

		assertProblemResponse(t, response, http.StatusServiceUnavailable, "billing_unavailable")
	})

	t.Run("disabled portal returns unavailable before dependency work", func(t *testing.T) {
		t.Parallel()

		billingHandler := handler.NewBillingHandler(nil, nil, nil, false)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/billing/portal", "", "")
		response := serveAPI(request, billingHandler.APICustomerPortal)

		assertProblemResponse(t, response, http.StatusServiceUnavailable, "billing_unavailable")
	})

	t.Run("disabled webhook returns not found without reading or provider work", func(t *testing.T) {
		t.Parallel()

		body := &contractUnreadBody{}
		billingHandler := handler.NewBillingHandler(nil, nil, nil, false)
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/payment/stripe", body)
		request.SetPathValue("provider", "stripe")
		response := httptest.NewRecorder()

		billingHandler.Webhook(response, request)

		assertStatus(t, response, http.StatusNotFound)
		if body.read || body.closed {
			t.Fatalf("disabled webhook body read/closed = %v/%v, want untouched", body.read, body.closed)
		}
	})
}

func TestBillingHandlerContracts(t *testing.T) {
	t.Parallel()

	t.Run("subscription read uses authenticated user and returns entitlements", func(t *testing.T) {
		t.Parallel()

		subscriptionReader := newContractSubscriptionReader()
		billingHandler := handler.NewBillingHandler(subscriptionReader, newContractUserReader(), newContractPaymentService(), true)
		request := newAPIRequest(contractCtx(), http.MethodGet, "/v1/billing/subscription", "", "")
		response := serveAPI(request, billingHandler.APISubscription)

		assertStatus(t, response, http.StatusOK)
		if subscriptionReader.userID != contractUserID {
			t.Fatalf("Subscription userID = %q, want authenticated user", subscriptionReader.userID)
		}
		assertJSONPath(t, response, "entitlements.goal_limit", float64(25))
	})

	t.Run("checkout defaults provider and interval and uses authenticated account data", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		userReader := newContractUserReader()
		subscriptionReader := newContractSubscriptionReader()
		subscriptionReader.subscription = contractFreeSubscription()
		billingHandler := handler.NewBillingHandler(subscriptionReader, userReader, paymentService, true)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/billing/checkout", `{"plan_id":"pro"}`, api.JSONContentType)
		response := serveAPI(request, billingHandler.APICreateCheckout)

		assertStatus(t, response, http.StatusOK)
		if subscriptionReader.userID != contractUserID {
			t.Fatalf("Subscription userID = %q, want authenticated user", subscriptionReader.userID)
		}
		if paymentService.checkoutProvider != "stripe" || paymentService.checkoutUserID != contractUserID || paymentService.checkoutInterval != model.SubscriptionIntervalMonthly {
			t.Fatalf("checkout input = provider %q userID %q interval %q", paymentService.checkoutProvider, paymentService.checkoutUserID, paymentService.checkoutInterval)
		}
		if paymentService.checkoutEmail != contractEmail {
			t.Fatalf("checkout account email = %q", paymentService.checkoutEmail)
		}
		assertJSONPath(t, response, "url", "https://billing.example/checkout")
	})

	t.Run("checkout maps unsupported provider to validation field", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		paymentService.checkoutErr = payment.ErrProviderNotFound
		subscriptionReader := newContractSubscriptionReader()
		subscriptionReader.subscription = contractFreeSubscription()
		billingHandler := handler.NewBillingHandler(subscriptionReader, newContractUserReader(), paymentService, true)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/billing/checkout", `{"plan_id":"pro","provider":"unknown"}`, api.JSONContentType)
		response := serveAPI(request, billingHandler.APICreateCheckout)

		assertProblemResponse(t, response, http.StatusUnprocessableEntity, "validation_error")
		assertJSONPath(t, response, "fields.provider", "Unsupported payment provider.")
	})

	t.Run("checkout maps an existing reservation to checkout pending", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		paymentService.checkoutErr = payment.ErrCheckoutPending
		subscriptionReader := newContractSubscriptionReader()
		subscriptionReader.subscription = contractFreeSubscription()
		billingHandler := handler.NewBillingHandler(subscriptionReader, newContractUserReader(), paymentService, true)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/billing/checkout", `{"plan_id":"pro"}`, api.JSONContentType)
		response := serveAPI(request, billingHandler.APICreateCheckout)

		assertProblemResponse(t, response, http.StatusConflict, "checkout_pending")
	})

	t.Run("checkout rejects existing provider backed subscription", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		billingHandler := handler.NewBillingHandler(newContractSubscriptionReader(), newContractUserReader(), paymentService, true)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/billing/checkout", `{"plan_id":"enterprise"}`, api.JSONContentType)
		response := serveAPI(request, billingHandler.APICreateCheckout)

		assertProblemResponse(t, response, http.StatusConflict, "active_subscription")
		if paymentService.checkoutProvider != "" {
			t.Fatalf("CreateCheckoutURL called for active subscription with provider %q", paymentService.checkoutProvider)
		}
	})

	t.Run("portal is unavailable before paid provider customer exists", func(t *testing.T) {
		t.Parallel()

		subscriptionReader := newContractSubscriptionReader()
		subscriptionReader.subscription = contractSubscription()
		subscriptionReader.subscription.Provider = model.ProviderNone
		billingHandler := handler.NewBillingHandler(subscriptionReader, newContractUserReader(), newContractPaymentService(), true)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/billing/portal", "", "")
		response := serveAPI(request, billingHandler.APICustomerPortal)

		assertProblemResponse(t, response, http.StatusUnprocessableEntity, "billing_portal_unavailable")
	})

	t.Run("portal creation uses authenticated subscription provider", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		billingHandler := handler.NewBillingHandler(
			newContractSubscriptionReader(),
			newContractUserReader(),
			paymentService,
			true,
		)
		request := newAPIRequest(contractCtx(), http.MethodPost, "/v1/billing/portal", "", "")
		response := serveAPI(request, billingHandler.APICustomerPortal)

		assertStatus(t, response, http.StatusOK)
		assertJSONPath(t, response, "url", "https://billing.example/portal")
		if paymentService.portalProvider != string(model.ProviderStripe) || paymentService.portalUserID != contractUserID {
			t.Fatalf("portal input = provider %q userID %q, want stripe/%s", paymentService.portalProvider, paymentService.portalUserID, contractUserID)
		}
	})

	t.Run("webhook maps provider errors and preserves payload", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		billingHandler := handler.NewBillingHandler(newContractSubscriptionReader(), newContractUserReader(), paymentService, true)
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/payment/stripe", strings.NewReader(`{"id":"evt_1"}`))
		request.SetPathValue("provider", "stripe")
		request.Header.Set("Stripe-Signature", "test-signature")
		response := httptest.NewRecorder()

		billingHandler.Webhook(response, request)

		assertStatus(t, response, http.StatusOK)
		if paymentService.webhookProvider != "stripe" || string(paymentService.webhookPayload) != `{"id":"evt_1"}` || paymentService.webhookHeaders.Get("Stripe-Signature") != "test-signature" {
			t.Fatalf("webhook input = provider %q payload %q headers %#v", paymentService.webhookProvider, string(paymentService.webhookPayload), paymentService.webhookHeaders)
		}
		assertJSONPath(t, response, "received", true)
	})

	t.Run("webhook maps malformed events to sanitized 400", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		paymentService.webhookErr = fmt.Errorf("%w: invalid signature", payment.ErrInvalidWebhook)
		billingHandler := handler.NewBillingHandler(newContractSubscriptionReader(), newContractUserReader(), paymentService, true)
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/payment/stripe", strings.NewReader(`{"id":"evt_bad"}`))
		request.SetPathValue("provider", "stripe")
		response := httptest.NewRecorder()

		billingHandler.Webhook(response, request)

		assertStatus(t, response, http.StatusBadRequest)
		assertBodyNotContains(t, response, "invalid signature")
	})

	t.Run("webhook maps recoverable provider failures to sanitized 500", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		paymentService.webhookErr = errContractProviderDown
		billingHandler := handler.NewBillingHandler(newContractSubscriptionReader(), newContractUserReader(), paymentService, true)
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/payment/stripe", strings.NewReader(`{"id":"evt_retry"}`))
		request.SetPathValue("provider", "stripe")
		response := httptest.NewRecorder()

		billingHandler.Webhook(response, request)

		assertStatus(t, response, http.StatusInternalServerError)
		assertBodyNotContains(t, response, errContractProviderDown.Error())
	})

	t.Run("webhook too large returns 413 before service work", func(t *testing.T) {
		t.Parallel()

		paymentService := newContractPaymentService()
		billingHandler := handler.NewBillingHandler(newContractSubscriptionReader(), newContractUserReader(), paymentService, true)
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/payment/stripe", strings.NewReader(strings.Repeat("a", 1<<20+1)))
		request.SetPathValue("provider", "stripe")
		response := httptest.NewRecorder()

		billingHandler.Webhook(response, request)

		assertStatus(t, response, http.StatusRequestEntityTooLarge)
		if paymentService.webhookProvider != "" {
			t.Fatalf("webhook service provider = %q, want no call", paymentService.webhookProvider)
		}
	})
}

func TestContentAndNewsletterSmokeContracts(t *testing.T) {
	t.Parallel()

	t.Run("blog list validates query and paginates", func(t *testing.T) {
		t.Parallel()

		blogService := newContractBlogService()
		blogHandler := handler.NewBlogHandler(blogService)
		request := newAPIRequest(context.Background(), http.MethodGet, "/v1/content/blog/posts?limit=1&cursor=0&sort=title", "", "")
		response := serveAPI(request, blogHandler.APIListPosts)

		assertStatus(t, response, http.StatusOK)
		if blogService.postsSort != "title" {
			t.Fatalf("Posts sort = %q, want title", blogService.postsSort)
		}
		assertJSONPath(t, response, "limit", float64(1))
		assertJSONPath(t, response, "next_cursor", "1")

		invalid := newAPIRequest(context.Background(), http.MethodGet, "/v1/content/blog/posts?limit=0", "", "")
		invalidResponse := serveAPI(invalid, blogHandler.APIListPosts)
		assertProblemResponse(t, invalidResponse, http.StatusUnprocessableEntity, "validation_error")
	})

	t.Run("content path validation rejects traversal", func(t *testing.T) {
		t.Parallel()

		blogHandler := handler.NewBlogHandler(newContractBlogService())
		request := newAPIRequest(context.Background(), http.MethodGet, "/v1/content/blog/posts/../secret", "", "")
		request.SetPathValue("slug", "../secret")
		response := serveAPI(request, blogHandler.APIShowPost)
		assertProblemResponse(t, response, http.StatusUnprocessableEntity, "validation_error")

		docsHandler := handler.NewDocsHandler(newContractDocsService())
		docsRequest := newAPIRequest(context.Background(), http.MethodGet, "/v1/content/docs/../secret", "", "")
		docsRequest.SetPathValue("path", "../secret")
		docsResponse := serveAPI(docsRequest, docsHandler.APIDocsPage)
		assertProblemResponse(t, docsResponse, http.StatusUnprocessableEntity, "validation_error")

		legalHandler := handler.NewLegalHandler(newContractLegalService())
		legalRequest := newAPIRequest(context.Background(), http.MethodGet, "/v1/content/legal/../secret", "", "")
		legalRequest.SetPathValue("page", "../secret")
		legalResponse := serveAPI(legalRequest, legalHandler.APIShowPage)
		assertProblemResponse(t, legalResponse, http.StatusUnprocessableEntity, "validation_error")
	})

	t.Run("newsletter normalizes email and masks provider errors", func(t *testing.T) {
		t.Parallel()

		emailService := &contractNewsletterService{err: errContractProviderDown}
		newsletterHandler := handler.NewNewsletterHandler(emailService)
		request := newAPIRequest(context.Background(), http.MethodPost, "/v1/newsletter/subscribe", `{"email":"  USER@Example.COM "}`, api.JSONContentType)
		response := serveAPI(request, newsletterHandler.APISubscribe)

		assertStatus(t, response, http.StatusAccepted)
		if emailService.email != contractEmail {
			t.Fatalf("SubscribeNewsletter email = %q, want normalized %s", emailService.email, contractEmail)
		}
		assertJSONPath(t, response, "status", "accepted")
	})
}

func newAPIRequest(ctx context.Context, method string, target string, body string, contentType string) *http.Request {
	request := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}

	return request
}

func serveAPI(request *http.Request, next api.HandlerFunc) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	api.Handle(next).ServeHTTP(response, request)

	return response
}

func contractCtx() context.Context {
	return ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Subject:   contractUserID,
		Kind:      model.CredentialKindSession,
		SessionID: contractSessionID,
	})
}

func contractConfigCtx(ctx context.Context) context.Context {
	ctx = ctxkeys.Set(ctx, ctxkeys.Config, &config.Config{
		AppName:        "Contract App",
		AppEnv:         "test",
		AppURL:         "https://api.example.test",
		FrontendURL:    "https://app.example.test",
		SupportEmail:   "support@example.test",
		GoogleClientID: "google-client",
		BillingEnabled: true,
	})
	ctx = ctxkeys.Set(ctx, ctxkeys.CSRFToken, "csrf-token-1")

	return ctx
}

func contractAuthCookies() *httpcookie.AuthCookies {
	return httpcookie.NewAuthCookies(&config.Config{})
}

//nolint:interfacebloat // Test helper returns the subset of auth handler methods exercised by the contract table.
func newContractAuthHandler(authService *contractAuthService, userReader *contractUserReader, profileReader *contractProfileReader, subscriptionReader *contractSubscriptionReader) interface {
	APIPasswordAuth(w http.ResponseWriter, r *http.Request) error
	APIStartEmailChallenge(w http.ResponseWriter, r *http.Request) error
	APIVerifyEmailChallenge(w http.ResponseWriter, r *http.Request) error
	APIStartRecentEmailChallenge(w http.ResponseWriter, r *http.Request) error
	APIVerifyRecentEmailChallenge(w http.ResponseWriter, r *http.Request) error
	APIStartPasswordResetChallenge(w http.ResponseWriter, r *http.Request) error
	APIVerifyPasswordResetChallenge(w http.ResponseWriter, r *http.Request) error
	APIResetPassword(w http.ResponseWriter, r *http.Request) error
	APILogout(w http.ResponseWriter, r *http.Request) error
	APISignInMethods(w http.ResponseWriter, r *http.Request) error
	APIConfirmRecentAuthPassword(w http.ResponseWriter, r *http.Request) error
	APIRefresh(w http.ResponseWriter, r *http.Request) error
	APIStartRecentAuthOAuth(w http.ResponseWriter, r *http.Request) error
	APIDisconnectOAuth(w http.ResponseWriter, r *http.Request) error
	APIStartOAuthConnect(w http.ResponseWriter, r *http.Request) error
} {
	return handler.NewAuthHandler(
		authService,
		userReader,
		profileReader,
		subscriptionReader,
		&config.Config{
			AppURL:                  "https://api.example.test",
			FrontendURL:             "https://app.example.test",
			OAuthStateEncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
		},
		contractClientIPResolver{},
		contractAuthCookies(),
		contractLogoutLimiter{},
	)
}

// contractLogoutLimiter never limits; the route tests exercise the real one.
type contractLogoutLimiter struct{}

func (contractLogoutLimiter) LimitUnmatchedLogout(http.ResponseWriter, *http.Request) bool {
	return false
}

type contractClientIPResolver struct{}

func (contractClientIPResolver) Resolve(*http.Request) string {
	return "203.0.113.10"
}

func assertStatus(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()

	if response.Code != status {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, status, response.Body.String())
	}
}

func assertEmptyBody(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()

	if response.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", response.Body.String())
	}
}

func assertJSONContentType(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()

	if got := response.Header().Get("Content-Type"); got != api.JSONContentType {
		t.Fatalf("Content-Type = %q, want %q", got, api.JSONContentType)
	}
}

func assertProblemResponse(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	assertStatus(t, response, status)
	if got := response.Header().Get("Content-Type"); got != api.ProblemContentType {
		t.Fatalf("Content-Type = %q, want %q", got, api.ProblemContentType)
	}
	assertJSONPath(t, response, "code", code)
	assertJSONPath(t, response, "status", float64(status))
}

func assertJSONPath(t *testing.T, response *httptest.ResponseRecorder, path string, want any) {
	t.Helper()

	var body any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode json body: %v; body = %s", err, response.Body.String())
	}

	got := body
	for part := range strings.SplitSeq(path, ".") {
		object, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("path %q segment %q parent = %T, want object", path, part, got)
		}
		got = object[part]
	}

	if got != want {
		t.Fatalf("json path %q = %#v (%T), want %#v (%T); body = %s", path, got, got, want, want, response.Body.String())
	}
}

func assertBodyNotContains(t *testing.T, response *httptest.ResponseRecorder, values ...string) {
	t.Helper()

	body := response.Body.String()
	for _, value := range values {
		if strings.Contains(body, value) {
			t.Fatalf("response body contains %q: %s", value, body)
		}
	}
}

func countSetCookies(response *httptest.ResponseRecorder, name string) int {
	count := 0
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name {
			count++
		}
	}

	return count
}

func contractUser() *model.User {
	hash := "hash-material"

	return &model.User{
		ID:           contractUserID,
		Email:        contractEmail,
		PasswordHash: &hash,
		CreatedAt:    timestamp.From(contractNow()),
	}
}

func contractProfile() *model.Profile {
	onboardedAt := timestamp.From(contractNow())

	return &model.Profile{
		ID:          "profile-contract-1",
		UserID:      contractUserID,
		Name:        "Ada Lovelace",
		OnboardedAt: &onboardedAt,
		CreatedAt:   timestamp.From(contractNow()),
		UpdatedAt:   timestamp.From(contractNow()),
	}
}

func contractSubscription() *model.Subscription {
	interval := model.SubscriptionIntervalMonthly

	return &model.Subscription{
		ID:        "subscription-contract-1",
		UserID:    contractUserID,
		PlanID:    model.SubscriptionPlanPro,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderStripe,
		Interval:  &interval,
		CreatedAt: timestamp.From(contractNow()),
		UpdatedAt: timestamp.From(contractNow()),
	}
}

func contractFreeSubscription() *model.Subscription {
	return &model.Subscription{
		ID:        "subscription-contract-free",
		UserID:    contractUserID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: timestamp.From(contractNow()),
		UpdatedAt: timestamp.From(contractNow()),
	}
}

func contractGoal(title string) *model.Goal {
	return &model.Goal{
		ID:          contractGoalID,
		UserID:      contractUserID,
		Title:       title,
		Description: "Description",
		Status:      model.GoalStatusActive,
		CurrentStep: 1,
		CreatedAt:   timestamp.From(contractNow()),
		UpdatedAt:   timestamp.From(contractNow()),
	}
}

func contractEntry(step int, note string) *model.GoalEntry {
	completedAt := timestamp.From(contractNow())

	return &model.GoalEntry{
		ID:          "entry-contract-1",
		GoalID:      contractGoalID,
		Step:        step,
		Completed:   true,
		Note:        note,
		CompletedAt: &completedAt,
		CreatedAt:   timestamp.From(contractNow()),
	}
}

type contractAuthService struct {
	loginEmail                      string
	loginPassword                   string
	loginErr                        error
	emailChallengeEmail             string
	emailChallengeID                string
	emailChallengeSecret            string
	emailChallengeCode              string
	emailChallengeCompleteErr       error
	emailChallengeCompleteCalls     int
	recentEmailChallengeUserID      string
	recentEmailChallengeSessionID   string
	recentEmailChallengeCompleteErr error
	recentEmailChallengeCode        string
	recentAuthPassword              string
	recentAuthUserID                string
	recentAuthSessionIDInput        string
	recentAuthOAuthUserID           string
	recentAuthOAuthProvider         model.OAuthProvider
	passwordResetEmail              string
	passwordResetChallengeID        string
	passwordResetSecret             string
	passwordResetCode               string
	passwordResetChallengeErr       error
	resetPasswordCalls              int
	resetPasswordGrant              string
	resetPasswordNewPassword        string
	resetPasswordErr                error
	createSessionUserID             string
	createSessionInfo               identity.SessionRequestInfo
	recentAuthSessionID             string
	recentAuthState                 *model.RecentAuthState
	recentAuthPasswordErr           error
	currentSessionCalls             int
	currentSessionErr               error
	refreshToken                    string
	refreshErr                      error
	refreshInGraceWindow            bool
	sessions                        []*model.Session
	listSessionsUserID              string
	deleteUserSessionUserID         string
	deleteUserSessionID             string
	deleteUserSessionErr            error
	logoutUserID                    string
	logoutSessionID                 string
	logoutRefreshToken              string
	logoutErr                       error

	updatePasswordUserID    string
	updatePasswordSessionID string
	updatePasswordErr       error

	emailChangeUserID      string
	emailChangeSessionID   string
	emailChangeNewEmail    string
	emailChangeErr         error
	setPasswordUserID      string
	setPasswordValue       string
	setPasswordErr         error
	emailChangeChallengeID string
	emailChangeSecret      string
	emailChangeCode        string

	disconnectOAuthUserID   string
	disconnectOAuthProvider model.OAuthProvider
	disconnectOAuthErr      error

	signInMethodsUserID string
}

const (
	contractAccessToken         = "contract-access-token"
	contractReissuedAccessToken = "contract-reissued-access-token"
	contractRefreshToken        = "contract-refresh-token"
	contractRotatedRefreshToken = "contract-rotated-refresh-token"
)

func contractAccessTokenGrant() authtoken.Token {
	return authtoken.Token{Value: contractAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)}
}

func contractSession(userID string) *model.Session {
	return &model.Session{
		ID:                   contractSessionID,
		UserID:               userID,
		ExpiresAt:            timestamp.From(contractNow().Add(time.Hour)),
		CreatedAt:            timestamp.From(contractNow()),
		RecentAuthVerifiedAt: timestamp.From(contractNow()),
	}
}

func assertSessionCookiesSet(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()

	if got := setCookieValue(response, "access_token"); got != contractAccessToken {
		t.Fatalf("access_token cookie = %q, want issued access token", got)
	}

	if got := setCookieValue(response, "refresh_token"); got != contractRefreshToken {
		t.Fatalf("refresh_token cookie = %q, want issued refresh token", got)
	}
}

func assertSessionCookiesCleared(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()

	for _, name := range []string{"access_token", "refresh_token"} {
		found := false

		for _, cookie := range response.Result().Cookies() {
			if cookie.Name == name {
				found = true

				if cookie.Value != "" || cookie.MaxAge != -1 {
					t.Fatalf("%s cookie = %#v, want cleared", name, cookie)
				}
			}
		}

		if !found {
			t.Fatalf("%s cookie was not cleared; cookies = %#v", name, response.Result().Cookies())
		}
	}
}

func setCookieValue(response *httptest.ResponseRecorder, name string) string {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name {
			return cookie.Value
		}
	}

	return ""
}

func newContractAuthService() *contractAuthService {
	return &contractAuthService{}
}

func (s *contractAuthService) StartEmailSignIn(_ context.Context, email string) (*identity.EmailAuthChallengeStart, error) {
	s.emailChallengeEmail = email

	return &identity.EmailAuthChallengeStart{
		ChallengeID:   "00000000-0000-4000-8000-000000000001",
		BrowserSecret: "email-challenge-secret",
		ExpiresAt:     timestamp.From(contractNow().Add(time.Hour)),
	}, nil
}

func (s *contractAuthService) StartRecentEmailAuth(_ context.Context, userID, sessionID string) (*identity.EmailAuthChallengeStart, error) {
	s.recentEmailChallengeUserID = userID
	s.recentEmailChallengeSessionID = sessionID

	return &identity.EmailAuthChallengeStart{ //nolint:gosec // Deterministic handler contract test fixture.
		ChallengeID:   "00000000-0000-4000-8000-000000000002",
		BrowserSecret: "recent-email-challenge-secret",
		ExpiresAt:     timestamp.From(contractNow().Add(time.Hour)),
	}, nil
}

func (s *contractAuthService) CompleteEmailSignIn(_ context.Context, challengeID, browserSecret, code string, _ identity.SessionRequestInfo) (*identity.EmailSignInCompletion, error) {
	s.emailChallengeCompleteCalls++
	s.emailChallengeID = challengeID
	s.emailChallengeSecret = browserSecret
	s.emailChallengeCode = code
	if s.emailChallengeCompleteErr != nil {
		return nil, s.emailChallengeCompleteErr
	}

	return &identity.EmailSignInCompletion{
		User: contractUser(),
		SessionStart: &identity.SessionStart{
			RefreshToken: contractRefreshToken,
			AccessToken:  contractAccessTokenGrant(),
			Session:      contractSession(contractUserID),
		},
	}, nil
}

func (s *contractAuthService) CompleteRecentEmailAuth(_ context.Context, challengeID, browserSecret, code, userID, sessionID string) (authtoken.Token, error) {
	s.emailChallengeID = challengeID
	s.emailChallengeSecret = browserSecret
	s.recentEmailChallengeCode = code
	s.recentEmailChallengeUserID = userID
	s.recentEmailChallengeSessionID = sessionID

	if s.recentEmailChallengeCompleteErr != nil {
		return authtoken.Token{}, s.recentEmailChallengeCompleteErr
	}

	return authtoken.Token{Value: contractReissuedAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)}, nil
}

func (s *contractAuthService) StartPasswordReset(_ context.Context, email string) (*identity.EmailAuthChallengeStart, error) {
	s.passwordResetEmail = email

	return &identity.EmailAuthChallengeStart{
		ChallengeID:   "00000000-0000-4000-8000-000000000003",
		BrowserSecret: "password-reset-challenge-secret",
		ExpiresAt:     timestamp.From(contractNow().Add(time.Hour)),
	}, nil
}

func (s *contractAuthService) CompletePasswordResetChallenge(_ context.Context, challengeID, browserSecret, code string) (*identity.PasswordResetStart, error) {
	s.passwordResetChallengeID = challengeID
	s.passwordResetSecret = browserSecret
	s.passwordResetCode = code
	if s.passwordResetChallengeErr != nil {
		return nil, s.passwordResetChallengeErr
	}

	return &identity.PasswordResetStart{GrantSecret: "password-reset-grant", ExpiresAt: timestamp.From(contractNow().Add(time.Hour))}, nil
}

func (s *contractAuthService) ResetPassword(_ context.Context, grantSecret, newPassword string, _ identity.SessionRequestInfo) (*identity.PasswordResetCompletion, error) {
	s.resetPasswordCalls++
	s.resetPasswordGrant = grantSecret
	s.resetPasswordNewPassword = newPassword
	if s.resetPasswordErr != nil {
		return nil, s.resetPasswordErr
	}

	return &identity.PasswordResetCompletion{
		UserID: contractUserID,
		SessionStart: &identity.SessionStart{
			RefreshToken: contractRefreshToken,
			AccessToken:  contractAccessTokenGrant(),
			Session:      contractSession(contractUserID),
		},
	}, nil
}

func (s *contractAuthService) AuthenticateOAuth(context.Context, identity.OAuthIdentityInput) (*model.User, error) {
	return contractUser(), nil
}

func (s *contractAuthService) StartRecentAuthOAuth(_ context.Context, userID string, provider model.OAuthProvider) error {
	s.recentAuthOAuthUserID = userID
	s.recentAuthOAuthProvider = provider

	return nil
}

func (s *contractAuthService) CompleteRecentAuthOAuth(context.Context, string, string, identity.OAuthIdentityInput) (authtoken.Token, error) {
	return authtoken.Token{Value: contractReissuedAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)}, nil
}

func (s *contractAuthService) ConnectOAuthIdentity(context.Context, string, string, identity.OAuthIdentityInput) error {
	return nil
}

func (s *contractAuthService) DisconnectOAuthIdentity(_ context.Context, userID string, provider model.OAuthProvider) error {
	s.disconnectOAuthUserID = userID
	s.disconnectOAuthProvider = provider

	return s.disconnectOAuthErr
}

func (s *contractAuthService) SignInMethods(_ context.Context, userID string) (*model.SignInMethods, error) {
	s.signInMethodsUserID = userID

	return &model.SignInMethods{
		Password:  model.PasswordSignInMethod{Enabled: true},
		EmailCode: model.EmailCodeSignInMethod{Email: contractEmail},
		OAuthIdentities: []*model.AuthIdentity{
			{Provider: model.OAuthProviderGoogle, ProviderEmail: "user@gmail.com", CreatedAt: timestamp.From(contractNow())},
		},
	}, nil
}

func (s *contractAuthService) CreateSession(_ context.Context, userID string, info identity.SessionRequestInfo) (*identity.SessionStart, error) {
	s.createSessionUserID = userID
	s.createSessionInfo = info

	return &identity.SessionStart{
		RefreshToken: contractRefreshToken,
		AccessToken:  contractAccessTokenGrant(),
		Session:      contractSession(userID),
	}, nil
}

func (s *contractAuthService) RecentAuthStateOf(session *model.Session) *model.RecentAuthState {
	s.recentAuthSessionID = session.ID
	if s.recentAuthState != nil {
		return s.recentAuthState
	}
	expiresAt := contractNow().Add(15 * time.Minute)

	return &model.RecentAuthState{Verified: true, ExpiresAt: timestamp.Ptr(expiresAt)}
}

func (s *contractAuthService) CurrentSession(_ context.Context, userID, sessionID string) (*model.Session, error) {
	s.currentSessionCalls++
	if s.currentSessionErr != nil {
		return nil, s.currentSessionErr
	}

	session := contractSession(userID)
	session.ID = sessionID

	return session, nil
}

func (s *contractAuthService) RefreshTokenOwner(context.Context, string) (identity.RefreshTokenOwner, error) {
	return identity.RefreshTokenOwner{}, identity.ErrRefreshTokenInvalid
}

func (s *contractAuthService) Refresh(_ context.Context, refreshToken string) (*identity.RefreshResult, error) {
	s.refreshToken = refreshToken
	if s.refreshErr != nil {
		return nil, s.refreshErr
	}

	result := &identity.RefreshResult{AccessToken: contractAccessTokenGrant(), Session: contractSession(contractUserID)}
	if !s.refreshInGraceWindow {
		result.RefreshToken = contractRotatedRefreshToken
	}

	return result, nil
}

func (s *contractAuthService) ListUserSessions(_ context.Context, userID string) ([]*model.Session, error) {
	s.listSessionsUserID = userID

	return s.sessions, nil
}

func (s *contractAuthService) Logout(_ context.Context, userID, sessionID, refreshToken string) (identity.LogoutResult, error) {
	s.logoutUserID = userID
	s.logoutSessionID = sessionID
	s.logoutRefreshToken = refreshToken

	return identity.LogoutResult{}, s.logoutErr
}

func (s *contractAuthService) DeleteUserSession(_ context.Context, userID, sessionID string) error {
	s.deleteUserSessionUserID = userID
	s.deleteUserSessionID = sessionID

	return s.deleteUserSessionErr
}

func (s *contractAuthService) Login(_ context.Context, email, password string) (*model.User, error) {
	s.loginEmail = email
	s.loginPassword = password
	if s.loginErr != nil {
		return nil, s.loginErr
	}

	return contractUser(), nil
}

func (s *contractAuthService) ConfirmRecentAuthPassword(_ context.Context, userID, sessionID, password string) (authtoken.Token, error) {
	s.recentAuthUserID = userID
	s.recentAuthSessionIDInput = sessionID
	s.recentAuthPassword = password

	if s.recentAuthPasswordErr != nil {
		return authtoken.Token{}, s.recentAuthPasswordErr
	}

	return authtoken.Token{Value: contractReissuedAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)}, nil
}

func (s *contractAuthService) UpdatePassword(_ context.Context, userID, sessionID, _, _ string) (*identity.SessionStart, error) {
	s.updatePasswordUserID = userID
	s.updatePasswordSessionID = sessionID

	if s.updatePasswordErr != nil {
		return nil, s.updatePasswordErr
	}

	return &identity.SessionStart{
		RefreshToken: "replacement-refresh-token",
		AccessToken:  authtoken.Token{Value: contractReissuedAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)},
		Session:      &model.Session{ID: "replacement-session", UserID: userID, ExpiresAt: timestamp.From(contractNow().Add(time.Hour))},
	}, nil
}

func (s *contractAuthService) RequestEmailChange(_ context.Context, userID, sessionID, newEmail string) (*identity.EmailAuthChallengeStart, error) {
	s.emailChangeUserID = userID
	s.emailChangeSessionID = sessionID
	s.emailChangeNewEmail = newEmail

	if s.emailChangeErr != nil {
		return nil, s.emailChangeErr
	}

	return &identity.EmailAuthChallengeStart{
		ChallengeID:   "00000000-0000-4000-8000-000000000004",
		BrowserSecret: "email-change-challenge-secret",
		ExpiresAt:     timestamp.From(contractNow().Add(time.Hour)),
	}, nil
}

func (s *contractAuthService) CompleteEmailChange(_ context.Context, challengeID, browserSecret, code, userID, sessionID string) (*model.User, error) {
	s.emailChangeChallengeID = challengeID
	s.emailChangeSecret = browserSecret
	s.emailChangeCode = code
	s.emailChangeUserID = userID
	s.emailChangeSessionID = sessionID

	return contractUser(), nil
}

func (s *contractAuthService) SetPassword(_ context.Context, userID, newPassword string) error {
	s.setPasswordUserID = userID
	s.setPasswordValue = newPassword

	return s.setPasswordErr
}

func (s *contractAuthService) RemovePassword(context.Context, string) (*model.User, error) {
	return contractUser(), nil
}

type contractUserReader struct {
	byID                     string
	completeOnboardingUserID string
	completeOnboardingName   string
	deleteAccountUserID      string
	deleteAccountErr         error
}

func newContractUserReader() *contractUserReader {
	return &contractUserReader{}
}

func (r *contractUserReader) ByID(_ context.Context, id string) (*model.User, error) {
	r.byID = id

	return contractUser(), nil
}

func (r *contractUserReader) CompleteOnboarding(_ context.Context, userID, name string) error {
	r.completeOnboardingUserID = userID
	r.completeOnboardingName = name

	return nil
}

func (r *contractUserReader) DeleteAccount(_ context.Context, userID string) error {
	r.deleteAccountUserID = userID

	return r.deleteAccountErr
}

type contractProfileReader struct {
	byUserID         string
	updateNameUserID string
	updateName       string
	updateNameCalls  int
	profile          *model.Profile
}

func newContractProfileReader() *contractProfileReader {
	return &contractProfileReader{profile: contractProfile()}
}

func (r *contractProfileReader) ByUserID(_ context.Context, userID string) (*model.Profile, error) {
	r.byUserID = userID
	profile := *r.profile

	return &profile, nil
}

func (r *contractProfileReader) UpdateName(_ context.Context, userID, name string) (*model.Profile, error) {
	r.updateNameCalls++
	r.updateNameUserID = userID
	r.updateName = name
	profile := contractProfile()
	profile.Name = name

	return profile, nil
}

type contractSubscriptionReader struct {
	userID       string
	subscription *model.Subscription
}

func newContractSubscriptionReader() *contractSubscriptionReader {
	return &contractSubscriptionReader{subscription: contractSubscription()}
}

func (r *contractSubscriptionReader) Subscription(_ context.Context, userID string) (*model.Subscription, error) {
	r.userID = userID
	subscription := *r.subscription

	return &subscription, nil
}

type contractFileService struct{}

func (contractFileService) ReplaceAvatar(context.Context, string, multipart.File, *multipart.FileHeader) (*model.File, error) {
	return &model.File{ID: "avatar-file-1"}, nil
}

func (contractFileService) Avatar(context.Context, string, string, string) (*model.File, error) {
	return nil, repository.ErrFileNotFound
}

func (contractFileService) Open(context.Context, *model.File) (*storage.Object, error) {
	return nil, errContractNotImplemented
}

func (contractFileService) DeleteUserAvatar(context.Context, string) error {
	return nil
}

type contractGoalService struct {
	goalsUserID string
	goalsSort   string
	goalsLimit  int
	goalsOffset int

	createUserID      string
	createTitle       string
	createDescription string
	createErr         error

	byIDUserID string
	byIDGoalID string

	updateCalls       int
	updateUserID      string
	updateGoalID      string
	updateTitle       string
	updateDescription string

	completeEntryCalls  int
	completeEntryUserID string
	completeEntryGoalID string
	completeEntryStep   int

	updateEntryUserID string
	updateEntryGoalID string
	updatedEntry      *model.GoalEntry
}

func newContractGoalService() *contractGoalService {
	return &contractGoalService{}
}

func (s *contractGoalService) ByID(_ context.Context, userID, goalID string) (*model.Goal, error) {
	s.byIDUserID = userID
	s.byIDGoalID = goalID

	return contractGoal("Original"), nil
}

func (s *contractGoalService) Goals(_ context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error) {
	s.goalsUserID = userID
	s.goalsSort = sortBy
	s.goalsLimit = limit
	s.goalsOffset = offset

	return []*model.Goal{contractGoal("One"), contractGoal("Two"), contractGoal("Three")}, nil
}

func (s *contractGoalService) GoalWithEntries(_ context.Context, userID, goalID string) (*model.Goal, []*model.GoalEntry, error) {
	s.byIDUserID = userID
	s.byIDGoalID = goalID

	return contractGoal("Original"), []*model.GoalEntry{contractEntry(1, "Original note")}, nil
}

func (s *contractGoalService) Entries(context.Context, string, string) ([]*model.GoalEntry, error) {
	return []*model.GoalEntry{contractEntry(1, "Original note")}, nil
}

func (s *contractGoalService) Create(_ context.Context, userID, title, description string) (*model.Goal, error) {
	s.createUserID = userID
	s.createTitle = title
	s.createDescription = description
	if s.createErr != nil {
		return nil, s.createErr
	}
	goal := contractGoal(title)
	goal.Description = description

	return goal, nil
}

func (s *contractGoalService) UpdateMetadata(
	_ context.Context,
	userID, goalID, title, description string,
) (*model.Goal, error) {
	s.updateCalls++
	s.updateUserID = userID
	s.updateGoalID = goalID
	s.updateTitle = title
	s.updateDescription = description

	goal := contractGoal(title)
	goal.Description = description
	goal.CurrentStep = 2

	return goal, nil
}

func (s *contractGoalService) Delete(context.Context, string, string) error {
	return nil
}

func (s *contractGoalService) CompleteEntry(_ context.Context, userID, goalID string, step int) (*model.Goal, error) {
	s.completeEntryCalls++
	s.completeEntryUserID = userID
	s.completeEntryGoalID = goalID
	s.completeEntryStep = step

	return contractGoal("Original"), nil
}

func (s *contractGoalService) UpdateEntry(_ context.Context, userID, goalID string, entry *model.GoalEntry) error {
	s.updateEntryUserID = userID
	s.updateEntryGoalID = goalID
	copied := *entry
	s.updatedEntry = &copied

	return nil
}

func (s *contractGoalService) UncompleteEntry(context.Context, string, string, int) error {
	return nil
}

type contractPaymentService struct {
	checkoutProvider string
	checkoutUserID   string
	checkoutPlanID   model.SubscriptionPlanID
	checkoutInterval model.SubscriptionInterval
	checkoutEmail    string
	checkoutErr      error

	portalProvider string
	portalUserID   string
	portalErr      error

	webhookProvider string
	webhookPayload  []byte
	webhookHeaders  http.Header
	webhookErr      error
}

type contractUnreadBody struct {
	read   bool
	closed bool
}

func (b *contractUnreadBody) Read([]byte) (int, error) {
	b.read = true

	return 0, io.EOF
}

func (b *contractUnreadBody) Close() error {
	b.closed = true

	return nil
}

func newContractPaymentService() *contractPaymentService {
	return &contractPaymentService{}
}

func (s *contractPaymentService) DefaultName() string {
	return string(model.ProviderStripe)
}

func (s *contractPaymentService) CreateCheckoutURL(_ context.Context, providerName, userID string, planID model.SubscriptionPlanID, interval model.SubscriptionInterval, customerEmail string) (string, error) {
	s.checkoutProvider = providerName
	s.checkoutUserID = userID
	s.checkoutPlanID = planID
	s.checkoutInterval = interval
	s.checkoutEmail = customerEmail
	if s.checkoutErr != nil {
		return "", s.checkoutErr
	}

	return "https://billing.example/checkout", nil
}

func (s *contractPaymentService) CustomerPortalURL(_ context.Context, providerName, userID string) (string, error) {
	s.portalProvider = providerName
	s.portalUserID = userID
	if s.portalErr != nil {
		return "", s.portalErr
	}

	return "https://billing.example/portal", nil
}

func (s *contractPaymentService) HandleWebhook(_ context.Context, providerName string, payload []byte, headers http.Header) error {
	s.webhookProvider = providerName
	s.webhookPayload = append([]byte(nil), payload...)
	s.webhookHeaders = headers.Clone()

	return s.webhookErr
}

type contractBlogService struct {
	postsSort string
}

func newContractBlogService() *contractBlogService {
	return &contractBlogService{}
}

func (s *contractBlogService) Posts(_ context.Context, sortBy string) ([]*model.BlogPost, error) {
	s.postsSort = sortBy

	return []*model.BlogPost{
		{Title: "One", Slug: "one", Date: contractNow()},
		{Title: "Two", Slug: "two", Date: contractNow().Add(-time.Hour)},
	}, nil
}

func (s *contractBlogService) Post(_ context.Context, slug string) (*model.BlogPost, error) {
	if slug == "missing" {
		return nil, service.ErrBlogPostNotFound
	}

	return &model.BlogPost{Title: "One", Slug: slug, Date: contractNow()}, nil
}

func (s *contractBlogService) PostsByTag(context.Context, string, string) ([]*model.BlogPost, error) {
	return []*model.BlogPost{{Title: "One", Slug: "one", Date: contractNow()}}, nil
}

type contractDocsService struct{}

func newContractDocsService() *contractDocsService {
	return &contractDocsService{}
}

func (contractDocsService) BuildDocsTree() error {
	return nil
}

func (contractDocsService) DocPage(slug string) (*model.DocPage, error) {
	return &model.DocPage{Title: "Docs", Slug: slug, Path: slug}, nil
}

func (contractDocsService) DocsTree() (*model.DocPage, error) {
	return &model.DocPage{Title: "Root", Slug: "", Path: ""}, nil
}

func (contractDocsService) PrevNextPages(*model.DocPage) (*model.DocPage, *model.DocPage) {
	return nil, nil
}

type contractLegalService struct{}

func newContractLegalService() *contractLegalService {
	return &contractLegalService{}
}

func (contractLegalService) LoadPages(context.Context) error {
	return nil
}

func (contractLegalService) Page(_ context.Context, slug string) (*model.LegalPage, error) {
	return &model.LegalPage{Title: "Legal", Slug: slug, Content: "<p>Legal</p>", LastUpdated: "2026-07-04"}, nil
}

type contractNewsletterService struct {
	email string
	err   error
}

func (s *contractNewsletterService) SubscribeNewsletter(_ context.Context, email string) error {
	s.email = email

	return s.err
}
