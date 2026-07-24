package routes

import (
	"net/http"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/handler"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
)

func SetupRoutes(app *app.App) http.Handler {
	// Handlers
	authRateLimiter := middleware.NewAuthRateLimiter(app.ClientIPResolver, app.AuthCookies)
	anchorRateLimiter := middleware.NewAnchorRateLimiter(app.ClientIPResolver)
	auth := handler.NewAuthHandler(app.AuthService, app.UserService, app.ProfileService, app.Cfg, app.ClientIPResolver, app.AuthCookies)
	account := handler.NewAccountHandler(app.AuthService, app.UserService, app.AuthCookies)
	profile := handler.NewProfileHandler(app.ProfileService)
	apiKey := handler.NewAPIKeyHandler(app.APIKeyService)
	anchor := handler.NewAnchorHandler(app.AnchorService, app.PushoverConnectionService)
	occurrenceResponse := handler.NewOccurrenceResponseHandler(app.ResponseTokenService)
	pushoverCallback := handler.NewPushoverCallbackHandler(app.Workers)
	me := handler.NewMeHandler(app.UserService, app.ProfileService)
	apiSession := handler.NewSessionHandler(app.UserService, app.ProfileService, app.AuthService)

	router := NewRouter()
	requireRecentAuth := func(next api.HandlerFunc) api.HandlerFunc {
		return middleware.RequireAPIRecentAuth(app.AuthService, next)
	}

	// ============================================================================
	// PUBLIC ROUTES
	// ============================================================================

	// Operations
	router.HandleFunc("GET /health", handler.Health)

	// Swagger
	registerSwaggerRoutes(router, app.Cfg.IsProduction())

	// API
	router.HandleAPI("GET /v1/session", apiSession.Session)
	router.HandleAPI("POST /v1/auth/email-challenges", auth.APIStartEmailChallenge, authRateLimiter.LimitEmailChallengeSend)
	router.HandleAPI("POST /v1/auth/email-challenges/{id}/verify", auth.APIVerifyEmailChallenge, authRateLimiter.LimitEmailCodeVerification)
	router.HandleAPI("POST /v1/auth/password", auth.APIPasswordAuth, authRateLimiter.LimitPasswordLogin)
	router.HandleAPI("POST /v1/auth/recent/password", auth.APIConfirmRecentAuthPassword, authRateLimiter.LimitRecentAuthPassword, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/auth/recent/email-challenges", auth.APIStartRecentEmailChallenge, authRateLimiter.LimitRecentEmailChallengeSend, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/auth/recent/email-challenges/{id}/verify", auth.APIVerifyRecentEmailChallenge, authRateLimiter.LimitEmailCodeVerification, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/auth/recent/oauth/{provider}", auth.APIStartRecentAuthOAuth, authRateLimiter.LimitRecentAuthOAuthStart, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/auth/logout", auth.APILogout, middleware.RequireAPIAuth)
	router.HandleAPI("POST /v1/auth/onboarding", auth.APICompleteOnboarding, middleware.RequireAPIAuth)
	router.HandleAPI("POST /v1/auth/password-reset/email-challenges", auth.APIStartPasswordResetChallenge, authRateLimiter.LimitForgotPasswordSend)
	router.HandleAPI("POST /v1/auth/password-reset/email-challenges/{id}/verify", auth.APIVerifyPasswordResetChallenge, authRateLimiter.LimitEmailCodeVerification)
	router.HandleAPI("POST /v1/auth/reset-password", auth.APIResetPassword, authRateLimiter.LimitResetPassword)
	router.HandleAPI("GET /v1/account/sessions", account.APIAccountSessions, middleware.RequireAPISessionAuth)
	router.HandleAPI("DELETE /v1/account/sessions/{id}", account.APIDeleteAccountSession, requireRecentAuth)
	router.HandleAPI("PATCH /v1/profile/name", profile.APIUpdateName, middleware.RequireAPIAuth)
	router.HandleAPI("POST /v1/account/email-challenges", account.APIStartEmailChangeChallenge, authRateLimiter.LimitEmailChangeSend, requireRecentAuth)
	router.HandleAPI("POST /v1/account/email-challenges/{id}/verify", account.APIVerifyEmailChangeChallenge, authRateLimiter.LimitEmailCodeVerification, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/account/password", account.APIChangePassword, middleware.RequireAPIAuth)
	router.HandleAPI("POST /v1/account/password/set", account.APISetPassword, requireRecentAuth)
	router.HandleAPI("DELETE /v1/account/password", account.APIRemovePassword, requireRecentAuth)
	router.HandleAPI("GET /v1/account/sign-in-methods", auth.APISignInMethods, middleware.RequireAPIAuth)
	router.HandleAPI("POST /v1/account/oauth/{provider}/connect", auth.APIStartOAuthConnect, requireRecentAuth)
	router.HandleAPI("DELETE /v1/account/oauth/{provider}", auth.APIDisconnectOAuth, requireRecentAuth)
	router.HandleAPI("DELETE /v1/account", account.APIDeleteAccount, requireRecentAuth)
	router.HandleAPI("GET /v1/account/api-keys", apiKey.APIKeys, requireRecentAuth)
	router.HandleAPI("POST /v1/account/api-keys", apiKey.APICreate, requireRecentAuth)
	router.HandleAPI("PATCH /v1/account/api-keys/{id}", apiKey.APIUpdate, requireRecentAuth)
	router.HandleAPI("DELETE /v1/account/api-keys/{id}", apiKey.APIRevoke, requireRecentAuth)
	router.HandleAPI("GET /v1/anchor-settings", anchor.APISettings, middleware.RequireAPISessionAuth)
	router.HandleAPI("PATCH /v1/anchor-settings", anchor.APIUpdateSettings, requireRecentAuth)
	router.HandleAPI("POST /v1/anchor-settings/pushover-test", anchor.APITestPushover, anchorRateLimiter.LimitOwnerAction, middleware.RequireAPISessionAuth)
	router.HandleAPI("GET /v1/rules", anchor.APIRules, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/rules", anchor.APICreateRule, middleware.RequireAPISessionAuth)
	router.HandleAPI("GET /v1/rules/{rule_id}", anchor.APIRule, middleware.RequireAPISessionAuth)
	router.HandleAPI("PATCH /v1/rules/{rule_id}", anchor.APIUpdateRule, middleware.RequireAPISessionAuth)
	router.HandleAPI("DELETE /v1/rules/{rule_id}", anchor.APIDeleteRule, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/rules/{rule_id}/duplicate", anchor.APIDuplicateRule, middleware.RequireAPISessionAuth)
	router.HandleAPIKey("POST /v1/rules/{rule_id}/trigger", model.APIActionRulesTrigger, anchor.APITriggerRule, anchorRateLimiter.LimitOwnerAction, middleware.RequireAPIAuth)
	router.HandleAPI("GET /v1/occurrences", anchor.APIOccurrences, middleware.RequireAPISessionAuth)
	router.HandleAPI("GET /v1/occurrences/{occurrence_id}", anchor.APIOccurrence, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/occurrences/{occurrence_id}/acknowledge", anchor.APIAcknowledgeOccurrence, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/occurrences/{occurrence_id}/complete", anchor.APICompleteOccurrence, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/occurrences/{occurrence_id}/snooze", anchor.APISnoozeOccurrence, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/occurrences/{occurrence_id}/skip", anchor.APISkipOccurrence, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/occurrences/{occurrence_id}/cancel", anchor.APICancelOccurrence, middleware.RequireAPISessionAuth)
	router.HandleAPI("GET /v1/occurrence-responses/{occurrence_public_id}", occurrenceResponse.APIView, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/occurrence-responses/{occurrence_public_id}/acknowledge", occurrenceResponse.APIAcknowledge, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/occurrence-responses/{occurrence_public_id}/complete", occurrenceResponse.APIComplete, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/occurrence-responses/{occurrence_public_id}/snooze", occurrenceResponse.APISnooze, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/occurrence-responses/{occurrence_public_id}/skip", occurrenceResponse.APISkip, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /webhooks/pushover/receipts/{delivery_public_id}", pushoverCallback.APIReceipt, anchorRateLimiter.LimitCallback)
	router.HandleAPIKey("GET /v1/me", model.APIActionAccountRead, me.APIGet, middleware.RequireAPIAuth)

	// OAuth
	router.HandleFunc("GET /auth/google", authRateLimiter.OAuthStartMiddleware(middleware.RequireGuest(auth.GoogleAuth)))
	router.HandleFunc("GET /auth/google/callback", authRateLimiter.OAuthCallbackMiddleware(auth.GoogleCallback))
	router.HandleFunc("GET /auth/github", authRateLimiter.OAuthStartMiddleware(middleware.RequireGuest(auth.GitHubAuth)))
	router.HandleFunc("GET /auth/github/callback", authRateLimiter.OAuthCallbackMiddleware(auth.GitHubCallback))

	// ============================================================================
	// FALLBACK
	// ============================================================================

	// 404
	router.HandleFallback("/{path...}", http.NotFound)

	// Global middleware - executed in order (top to bottom)
	applicationHandler := middleware.Chain(
		router.Handler(),
		middleware.CORS(app.Cfg),
		middleware.RequestContext,
		middleware.Config(app.Cfg), // Config must precede middleware that reads app configuration.
		middleware.NonceMiddleware,
		middleware.SecurityHeaders, // Security headers for all responses (XSS, clickjacking, etc.)
		middleware.RequestLogging(app.ClientIPResolver),
		middleware.APIKeyAuthMiddleware(app.APIKeyService, app.Cfg.APIKeyPrefix, app.ClientIPResolver, app.APIKeyRateLimiters, router),
		middleware.CSRFProtection(app.ClientIPResolver, app.AuthCookies), // CSRF protection for all state-changing requests
		middleware.AuthMiddleware(app.AuthService, app.AuthCookies),
		middleware.WithURLPath,
	)

	return withHealthCheckFastPath(applicationHandler)
}

func withHealthCheckFastPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/health" {
			handler.Health(w, r)

			return
		}

		next.ServeHTTP(w, r)
	})
}
