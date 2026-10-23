package routes

import (
	"net/http"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/handler"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/telemetry"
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
	notificationResponse := handler.NewNotificationResponseHandler(app.ResponseTokenService)
	pushoverCallback := handler.NewPushoverCallbackHandler(app.Workers)
	me := handler.NewMeHandler(app.UserService, app.ProfileService)
	apiSession := handler.NewSessionHandler(app.UserService, app.ProfileService, app.AuthService)
	docs := handler.NewDocsHandler(app.DocsService)
	legal := handler.NewLegalHandler(app.LegalService)

	router := NewRouter()
	requireRecentAuth := func(next api.HandlerFunc) api.HandlerFunc {
		return middleware.RequireAPIRecentAuth(app.AuthService, next)
	}
	requireRecentSessionOrAPIKey := func(next api.HandlerFunc) api.HandlerFunc {
		return middleware.RequireAPIRecentSessionOrAPIKey(app.AuthService, next)
	}

	// ============================================================================
	// PUBLIC ROUTES
	// ============================================================================

	// Operations
	router.HandleFunc("GET /health", handler.Health)

	// API documentation
	registerDocumentationRoutes(router, app.Cfg.IsProduction())

	// API
	router.HandleAPI("GET /v1/session", apiSession.Session)
	router.HandleAPI("GET /v1/content/docs", docs.APIDocs)
	router.HandleAPI("GET /v1/content/docs/{path...}", docs.APIDocsPage)
	router.HandleAPI("GET /v1/content/legal/{page}", legal.APIShowPage)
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
	router.HandleAPIKey("GET /v1/anchor-settings", model.APIActionAnchorRead, anchor.APISettings, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /v1/dashboard", model.APIActionAnchorRead, anchor.APIDashboard, middleware.RequireAPIAuth)
	router.HandleAPIKey("PATCH /v1/anchor-settings", model.APIActionAnchorManage, anchor.APIUpdateSettings, requireRecentSessionOrAPIKey)
	router.HandleAPIKey("POST /v1/anchor-settings/pushover-test", model.APIActionAnchorManage, anchor.APITestPushover, anchorRateLimiter.LimitOwnerAction, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /v1/automations", model.APIActionAnchorRead, anchor.APIAutomations, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/automations", model.APIActionAnchorManage, anchor.APICreateAutomation, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/automations/preview", model.APIActionAnchorManage, anchor.APIAutomationPreview, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/automations/bulk-actions", model.APIActionAnchorManage, anchor.APIBulkAutomationAction, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /v1/automations/{automation_id}", model.APIActionAnchorRead, anchor.APIAutomation, middleware.RequireAPIAuth)
	router.HandleAPIKey("PATCH /v1/automations/{automation_id}", model.APIActionAnchorManage, anchor.APIUpdateAutomation, middleware.RequireAPIAuth)
	router.HandleAPIKey("DELETE /v1/automations/{automation_id}", model.APIActionAnchorManage, anchor.APIDeleteAutomation, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/automations/{automation_id}/duplicate", model.APIActionAnchorManage, anchor.APIDuplicateAutomation, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/automations/{automation_id}/trigger", model.APIActionAnchorManage, anchor.APIManualTriggerAutomation, anchorRateLimiter.LimitOwnerAction, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/automations/{automation_id}/complete-next", model.APIActionAnchorManage, anchor.APICompleteNextAutomation, anchorRateLimiter.LimitOwnerAction, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /v1/reminders", model.APIActionAnchorRead, anchor.APIReminders, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/reminders", model.APIActionAnchorManage, anchor.APICreateReminder, anchorRateLimiter.LimitReminderManagement, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /v1/reminders/{reminder_id}", model.APIActionAnchorRead, anchor.APIReminder, middleware.RequireAPIAuth)
	router.HandleAPIKey("PATCH /v1/reminders/{reminder_id}", model.APIActionAnchorManage, anchor.APIUpdateReminder, anchorRateLimiter.LimitReminderManagement, middleware.RequireAPIAuth)
	router.HandleAPIKey("DELETE /v1/reminders/{reminder_id}", model.APIActionAnchorManage, anchor.APIDeleteReminder, anchorRateLimiter.LimitReminderManagement, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /v1/birthday-policy", model.APIActionAnchorRead, anchor.APIBirthdayPolicy, middleware.RequireAPIAuth)
	router.HandleAPIKey("PATCH /v1/birthday-policy", model.APIActionAnchorManage, anchor.APIUpdateBirthdayPolicy, anchorRateLimiter.LimitReminderManagement, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /v1/notifications", model.APIActionAnchorRead, anchor.APINotifications, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/notifications", model.APIActionNotificationsCreate, anchor.APICreateNotification, anchorRateLimiter.LimitOwnerAction, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /v1/notifications/{notification_id}", model.APIActionAnchorRead, anchor.APINotification, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/notifications/{notification_id}/acknowledge", model.APIActionAnchorManage, anchor.APIAcknowledgeNotification, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/notifications/{notification_id}/complete", model.APIActionAnchorManage, anchor.APICompleteNotification, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/notifications/{notification_id}/snooze", model.APIActionAnchorManage, anchor.APISnoozeNotification, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/notifications/{notification_id}/skip", model.APIActionAnchorManage, anchor.APISkipNotification, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /v1/notifications/{notification_id}/cancel", model.APIActionAnchorManage, anchor.APICancelNotification, middleware.RequireAPIAuth)
	router.HandleAPI("GET /v1/notification-responses/{notification_public_id}", notificationResponse.APIView, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/notification-responses/{notification_public_id}/acknowledge", notificationResponse.APIAcknowledge, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/notification-responses/{notification_public_id}/complete", notificationResponse.APIComplete, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/notification-responses/{notification_public_id}/snooze", notificationResponse.APISnooze, anchorRateLimiter.LimitResponse)
	router.HandleAPI("POST /v1/notification-responses/{notification_public_id}/skip", notificationResponse.APISkip, anchorRateLimiter.LimitResponse)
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

	return withHealthCheckFastPath(telemetry.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Resolve the registered template before middleware clones the request.
		_, r.Pattern = router.appMux.Handler(r)
		applicationHandler.ServeHTTP(w, r)
	})))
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
