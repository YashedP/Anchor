package routes

import (
	"net/http"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/handler"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/telemetry"
)

func SetupRoutes(app *app.App) http.Handler {
	// Handlers
	anchorRateLimiter := middleware.NewAnchorRateLimiter(app.ClientIPResolver)
	account := handler.NewAccountHandler(app.IdentityService, app.UserService, app.AuthCookies)
	profile := handler.NewProfileHandler(app.ProfileService)
	apiKey := handler.NewAPIKeyHandler(app.APIKeyService)
	notificationResponse := handler.NewNotificationResponseHandler(app.ResponseTokenService)
	pushoverCallback := handler.NewPushoverCallbackHandler(app.Workers)
	me := handler.NewMeHandler(app.IdentityService, app.ProfileService)
	apiSession := handler.NewSessionHandler(app.IdentityService, app.ProfileService, app.IdentityService, app.AuthCookies)
	docs := handler.NewDocsHandler(app.DocsService)
	legal := handler.NewLegalHandler(app.LegalService)

	router := NewRouter()
	router.UseAPI(middleware.EndedSessionGuard(app.IdentityService, app.AuthCookies))

	requireRecentAuth := func(next api.HandlerFunc) api.HandlerFunc {
		return middleware.RequireAPIRecentAuth(app.IdentityService, app.AuthCookies, next)
	}
	requireRecentSessionOrAPIKey := func(next api.HandlerFunc) api.HandlerFunc {
		return middleware.RequireAPIRecentSessionOrAPIKey(app.IdentityService, app.AuthCookies, next)
	}
	anchor := handler.NewAnchorHandler(app.AnchorService, app.PushoverConnectionService, requireRecentSessionOrAPIKey)

	// ============================================================================
	// PUBLIC ROUTES
	// ============================================================================

	// Health check
	router.HandleFunc("GET /health", handler.Health)

	// API documentation
	registerDocumentationRoutes(router, app.Cfg.IsProduction())

	// Identity: sign-in, sessions, credentials, and token discovery.
	registerIdentityRoutes(router, app, account, requireRecentAuth)

	// API
	router.HandleAPI("GET /v1/session", apiSession.Session)
	router.HandleAPI("GET /v1/content/docs", docs.APIDocs)
	router.HandleAPI("GET /v1/content/docs/{path...}", docs.APIDocsPage)
	router.HandleAPI("GET /v1/content/legal/{page}", legal.APIShowPage)
	router.HandleAPI("POST /v1/auth/onboarding", account.APICompleteOnboarding, middleware.RequireAPIAuth)
	router.HandleAPI("PATCH /v1/profile/name", profile.APIUpdateName, middleware.RequireAPIAuth)
	router.HandleAPI("DELETE /v1/account", account.APIDeleteAccount, requireRecentAuth)
	router.HandleAPI("GET /v1/account/api-keys", apiKey.APIKeys, requireRecentAuth)
	router.HandleAPI("POST /v1/account/api-keys", apiKey.APICreate, requireRecentAuth)
	router.HandleAPI("PATCH /v1/account/api-keys/{id}", apiKey.APIUpdate, requireRecentAuth)
	router.HandleAPI("DELETE /v1/account/api-keys/{id}", apiKey.APIRevoke, requireRecentAuth)
	router.HandleBearer("GET /v1/anchor-settings", model.APIActionAnchorRead, anchor.APISettings, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/dashboard", model.APIActionAnchorRead, anchor.APIDashboard, middleware.RequireAPIAuth)
	router.HandleBearer("PATCH /v1/anchor-settings", model.APIActionAnchorManage, anchor.APIUpdateSettings, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/anchor-settings/pushover-test", model.APIActionAnchorManage, anchor.APITestPushover, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/automations", model.APIActionAnchorRead, anchor.APIAutomations, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations", model.APIActionAnchorManage, anchor.APICreateAutomation, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations/preview", model.APIActionAnchorManage, anchor.APIAutomationPreview, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations/bulk-actions", model.APIActionAnchorManage, anchor.APIBulkAutomationAction, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/automations/{automation_id}", model.APIActionAnchorRead, anchor.APIAutomation, middleware.RequireAPIAuth)
	router.HandleBearer("PATCH /v1/automations/{automation_id}", model.APIActionAnchorManage, anchor.APIUpdateAutomation, middleware.RequireAPIAuth)
	router.HandleBearer("DELETE /v1/automations/{automation_id}", model.APIActionAnchorManage, anchor.APIDeleteAutomation, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations/{automation_id}/duplicate", model.APIActionAnchorManage, anchor.APIDuplicateAutomation, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations/{automation_id}/trigger", model.APIActionAnchorManage, anchor.APIManualTriggerAutomation, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations/{automation_id}/complete-next", model.APIActionAnchorManage, anchor.APICompleteNextAutomation, anchorRateLimiter.LimitOwnerAction, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/reminders", model.APIActionAnchorRead, anchor.APIReminders, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/reminders", model.APIActionAnchorManage, anchor.APICreateReminder, anchorRateLimiter.LimitReminderManagement, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/reminders/{reminder_id}", model.APIActionAnchorRead, anchor.APIReminder, middleware.RequireAPIAuth)
	router.HandleBearer("PATCH /v1/reminders/{reminder_id}", model.APIActionAnchorManage, anchor.APIUpdateReminder, anchorRateLimiter.LimitReminderManagement, middleware.RequireAPIAuth)
	router.HandleBearer("DELETE /v1/reminders/{reminder_id}", model.APIActionAnchorManage, anchor.APIDeleteReminder, anchorRateLimiter.LimitReminderManagement, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/birthday-policy", model.APIActionAnchorRead, anchor.APIBirthdayPolicy, middleware.RequireAPIAuth)
	router.HandleBearer("PATCH /v1/birthday-policy", model.APIActionAnchorManage, anchor.APIUpdateBirthdayPolicy, anchorRateLimiter.LimitReminderManagement, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/notifications", model.APIActionAnchorRead, anchor.APINotifications, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications", model.APIActionNotificationsCreate, anchor.APICreateNotification, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/notifications/{notification_id}", model.APIActionAnchorRead, anchor.APINotification, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/acknowledge", model.APIActionAnchorManage, anchor.APIAcknowledgeNotification, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/complete", model.APIActionAnchorManage, anchor.APICompleteNotification, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/snooze", model.APIActionAnchorManage, anchor.APISnoozeNotification, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/skip", model.APIActionAnchorManage, anchor.APISkipNotification, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/cancel", model.APIActionAnchorManage, anchor.APICancelNotification, middleware.RequireAPIAuth)
	router.HandleAPI("GET /v1/notification-responses/{notification_public_id}", notificationResponse.APIView, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/notification-responses/{notification_public_id}/acknowledge", notificationResponse.APIAcknowledge, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/notification-responses/{notification_public_id}/complete", notificationResponse.APIComplete, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/notification-responses/{notification_public_id}/snooze", notificationResponse.APISnooze, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/notification-responses/{notification_public_id}/skip", notificationResponse.APISkip, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /webhooks/pushover/receipts/{delivery_public_id}", pushoverCallback.APIReceipt, anchorRateLimiter.LimitCallback)
	router.HandleBearer("GET /v1/me", model.APIActionAccountRead, me.APIGet, middleware.RequireAPIAuth)

	// ============================================================================
	// FALLBACK
	// ============================================================================

	// 404
	router.HandleFallback("/{path...}", http.NotFound)

	// Global middleware - executed in order (top to bottom)
	applicationHandler := middleware.Chain(
		telemetry.RouteMiddleware(router.Handler()), // Directly around the mux, where the matched pattern is visible.
		// Outermost: the span covers every middleware and log line below.
		telemetry.HTTPMiddleware(
			telemetry.WithRoutes(router.appMux, router.Patterns()...),
			// The last part of a receipt callback is all its caller needs to use it.
			telemetry.WithSecretPathParameters("delivery_public_id"),
			decision.PerRequest("request"),
		),
		middleware.CORS(app.Cfg, app.ClientIPResolver),
		middleware.RequestContext,
		middleware.Config(app.Cfg), // Config must precede middleware that reads app configuration.
		middleware.NonceMiddleware,
		middleware.SecurityHeaders, // Security headers for all responses (XSS, clickjacking, etc.)
		middleware.RequestLogging(app.ClientIPResolver),
		middleware.APIKeyAuthMiddleware(app.APIKeyService, app.Cfg.APIKeyPrefix, app.ClientIPResolver, app.APIKeyRateLimiters, router),
		middleware.CSRFProtection(app.ClientIPResolver, app.AuthCookies), // CSRF protection for all state-changing requests
		middleware.AuthMiddleware(app.AccessTokens, app.AuthCookies),
		middleware.WithURLPath,
	)

	return withHealthCheckFastPath(applicationHandler)
}

// registerIdentityRoutes registers the routes identity owns: sign-in, email
// challenges, password reset, refresh, logout, recent auth, OAuth, session
// management, sign-in methods, email and password changes, OAuth connections,
// and token discovery. They are grouped so identity can be lifted out with
// its routes intact; routes that compose product state stay in SetupRoutes.
func registerIdentityRoutes(router *Router, app *app.App, account *handler.AccountHandler, requireRecentAuth func(api.HandlerFunc) api.HandlerFunc) {
	authRateLimiter := middleware.NewAuthRateLimiter(app.ClientIPResolver, app.AuthCookies)
	auth := handler.NewAuthHandler(app.IdentityService, app.IdentityService, app.ProfileService, app.Cfg, app.ClientIPResolver, app.AuthCookies, authRateLimiter)
	wellKnown := handler.NewWellKnownHandler(app.AccessTokens)

	// Token discovery: paths fixed by RFC 8414 and convention, outside /v1.
	router.HandleAPI("GET /.well-known/jwks.json", wellKnown.JWKS)
	router.HandleAPI("GET /.well-known/oauth-authorization-server", wellKnown.AuthorizationServerMetadata)

	router.HandleAPI("POST /v1/auth/email-challenges", auth.APIStartEmailChallenge, authRateLimiter.LimitEmailChallengeSend)
	router.HandleAPI("POST /v1/auth/email-challenges/{id}/verify", auth.APIVerifyEmailChallenge, authRateLimiter.LimitEmailCodeVerification)
	router.HandleAPI("POST /v1/auth/password", auth.APIPasswordAuth, authRateLimiter.LimitPasswordLogin)
	router.HandleAPI("POST /v1/auth/recent/password", auth.APIConfirmRecentAuthPassword, authRateLimiter.LimitRecentAuthPassword, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/auth/recent/email-challenges", auth.APIStartRecentEmailChallenge, authRateLimiter.LimitRecentEmailChallengeSend, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/auth/recent/email-challenges/{id}/verify", auth.APIVerifyRecentEmailChallenge, authRateLimiter.LimitEmailCodeVerification, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/auth/recent/oauth/{provider}", auth.APIStartRecentAuthOAuth, authRateLimiter.LimitRecentAuthOAuthStart, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/auth/refresh", auth.APIRefresh, authRateLimiter.LimitRefresh)
	// Logout accepts an access token or a refresh-token cookie, so it works
	// after the access token expired; the handler reads whichever is present
	// and limits, per client IP, refresh cookies that match no session.
	router.HandleAPI("POST /v1/auth/logout", auth.APILogout)
	router.HandleAPI("POST /v1/auth/password-reset/email-challenges", auth.APIStartPasswordResetChallenge, authRateLimiter.LimitForgotPasswordSend)
	router.HandleAPI("POST /v1/auth/password-reset/email-challenges/{id}/verify", auth.APIVerifyPasswordResetChallenge, authRateLimiter.LimitEmailCodeVerification)
	router.HandleAPI("POST /v1/auth/reset-password", auth.APIResetPassword, authRateLimiter.LimitResetPassword)
	router.HandleAPI("GET /v1/account/sessions", account.APIAccountSessions, middleware.RequireAPISessionAuth)
	router.HandleAPI("DELETE /v1/account/sessions/{id}", account.APIDeleteAccountSession, requireRecentAuth)
	router.HandleAPI("POST /v1/account/email-challenges", account.APIStartEmailChangeChallenge, authRateLimiter.LimitEmailChangeSend, requireRecentAuth)
	router.HandleAPI("POST /v1/account/email-challenges/{id}/verify", account.APIVerifyEmailChangeChallenge, authRateLimiter.LimitEmailCodeVerification, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/account/password", account.APIChangePassword, middleware.RequireAPISessionAuth)
	router.HandleAPI("POST /v1/account/password/set", account.APISetPassword, requireRecentAuth)
	router.HandleAPI("DELETE /v1/account/password", account.APIRemovePassword, requireRecentAuth)
	router.HandleAPI("GET /v1/account/sign-in-methods", auth.APISignInMethods, middleware.RequireAPIAuth)
	router.HandleAPI("POST /v1/account/oauth/{provider}/connect", auth.APIStartOAuthConnect, requireRecentAuth)
	router.HandleAPI("DELETE /v1/account/oauth/{provider}", auth.APIDisconnectOAuth, requireRecentAuth)

	// OAuth
	router.HandleFunc("GET /auth/google", authRateLimiter.OAuthStartMiddleware(middleware.RequireGuest(auth.GoogleAuth)))
	router.HandleFunc("GET /auth/google/callback", authRateLimiter.OAuthCallbackMiddleware(auth.GoogleCallback))
	router.HandleFunc("GET /auth/github", authRateLimiter.OAuthStartMiddleware(middleware.RequireGuest(auth.GitHubAuth)))
	router.HandleFunc("GET /auth/github/callback", authRateLimiter.OAuthCallbackMiddleware(auth.GitHubCallback))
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
