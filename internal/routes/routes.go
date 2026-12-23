package routes

import (
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/app"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/handler"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

func SetupRoutes(app *app.App) http.Handler {
	// Handlers
	seo := handler.NewSEOHandler(app.SitemapService)
	blog := handler.NewBlogHandler(app.BlogService)
	docs := handler.NewDocsHandler(app.DocsService)
	legal := handler.NewLegalHandler(app.LegalService)
	newsletter := handler.NewNewsletterHandler(app.EmailService)
	account := handler.NewAccountHandler(app.IdentityService, app.UserService, app.FileService, app.AuthCookies)
	profile := handler.NewProfileHandler(app.ProfileService)
	goal := handler.NewGoalHandler(app.GoalService)
	apiKey := handler.NewAPIKeyHandler(app.APIKeyService)
	me := handler.NewMeHandler(app.IdentityService, app.ProfileService, app.SubscriptionService)
	billing := handler.NewBillingHandler(app.SubscriptionService, app.IdentityService, app.PaymentService, app.Cfg.BillingEnabled)
	apiSession := handler.NewSessionHandler(app.IdentityService, app.ProfileService, app.SubscriptionService, app.IdentityService, app.AuthCookies)

	router := NewRouter()
	router.UseAPI(middleware.EndedSessionGuard(app.IdentityService, app.AuthCookies))

	requireRecentAuth := func(next api.HandlerFunc) api.HandlerFunc {
		return middleware.RequireAPIRecentAuth(app.IdentityService, app.AuthCookies, next)
	}
	// Routes whose effect outlives the access token read the session row.
	requireActiveSession := func(next api.HandlerFunc) api.HandlerFunc {
		return middleware.RequireAPIActiveSession(app.IdentityService, app.AuthCookies, next)
	}

	// ============================================================================
	// PUBLIC ROUTES
	// ============================================================================

	// SEO
	router.HandleFunc("GET /robots.txt", seo.Robots)
	router.HandleFunc("GET /sitemap.xml", seo.Sitemap)

	// Operations
	router.HandleFunc("GET /health", handler.Health)

	// API documentation
	registerDocumentationRoutes(router, app.Cfg.IsProduction())

	// Identity: sign-in, sessions, credentials, and token discovery.
	registerIdentityRoutes(router, app, account, requireRecentAuth)

	// API
	router.HandleAPI("GET /v1/session", apiSession.Session)
	router.HandleAPI("POST /v1/auth/onboarding", account.APICompleteOnboarding, middleware.RequireAPIAuth)
	router.HandleAPI("PATCH /v1/profile/name", profile.APIUpdateName, middleware.RequireAPIAuth)
	router.HandleAPI("GET /v1/account/avatar", account.APIAvatar, middleware.RequireAPIAuth)
	router.HandleAPI("POST /v1/account/avatar", account.APIUploadAvatar, middleware.RequireAPIAuth)
	router.HandleAPI("DELETE /v1/account/avatar", account.APIDeleteAvatar, middleware.RequireAPIAuth)
	router.HandleAPI("DELETE /v1/account", account.APIDeleteAccount, requireRecentAuth)
	router.HandleAPI("GET /v1/account/api-keys", apiKey.APIKeys, requireRecentAuth)
	router.HandleAPI("POST /v1/account/api-keys", apiKey.APICreate, requireRecentAuth)
	router.HandleAPI("PATCH /v1/account/api-keys/{id}", apiKey.APIUpdate, requireRecentAuth)
	router.HandleAPI("DELETE /v1/account/api-keys/{id}", apiKey.APIRevoke, requireRecentAuth)
	router.HandleBearer("GET /v1/me", model.APIActionAccountRead, me.APIGet, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/billing/subscription", model.APIActionBillingSubscriptionRead, billing.APISubscription, middleware.RequireAPIAuth)
	router.HandleAPI("POST /v1/billing/checkout", billing.APICreateCheckout, requireActiveSession)
	router.HandleAPI("POST /v1/billing/portal", billing.APICustomerPortal, requireActiveSession)
	router.HandleBearer("GET /v1/goals", model.APIActionGoalsRead, goal.APIGoals, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/goals", model.APIActionGoalsWrite, goal.APICreate, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/goals/{id}", model.APIActionGoalsRead, goal.APIGoal, middleware.RequireAPIAuth)
	router.HandleBearer("PATCH /v1/goals/{id}", model.APIActionGoalsWrite, goal.APIUpdate, middleware.RequireAPIAuth)
	router.HandleBearer("DELETE /v1/goals/{id}", model.APIActionGoalsWrite, goal.APIDelete, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/goals/{id}/entries/{step}/complete", model.APIActionGoalsWrite, goal.APICompleteEntry, middleware.RequireAPIAuth)
	router.HandleBearer("PATCH /v1/goals/{id}/entries/{step}", model.APIActionGoalsWrite, goal.APIUpdateEntry, middleware.RequireAPIAuth)
	router.HandleBearer("DELETE /v1/goals/{id}/entries/{step}", model.APIActionGoalsWrite, goal.APIUncompleteEntry, middleware.RequireAPIAuth)
	router.HandleAPI("GET /v1/content/blog/posts", blog.APIListPosts)
	router.HandleAPI("GET /v1/content/blog/posts/{slug}", blog.APIShowPost)
	router.HandleAPI("GET /v1/content/blog/tags/{tag}/posts", blog.APIListByTag)
	router.HandleAPI("GET /v1/content/docs", docs.APIDocs)
	router.HandleAPI("GET /v1/content/docs/{path...}", docs.APIDocsPage)
	router.HandleAPI("GET /v1/content/legal/{page}", legal.APIShowPage)
	router.HandleAPI("POST /v1/newsletter/subscribe", newsletter.APISubscribe)

	// ============================================================================
	// WEBHOOKS
	// ============================================================================

	// Stripe payment webhook
	router.HandleFunc("POST /webhooks/payment/{provider}", billing.Webhook)

	// ============================================================================
	// FALLBACK
	// ============================================================================

	// 404
	router.HandleFallback("/{path...}", http.NotFound)

	// Global middleware - executed in order (top to bottom)
	applicationHandler := middleware.Chain(
		telemetry.RouteMiddleware(router.Handler()), // Directly around the mux, where the matched pattern is visible.
		// Outermost: the span covers every middleware and log line below.
		telemetry.HTTPMiddleware(telemetry.WithRoutes(router.appMux, router.Patterns()...), decision.PerRequest("request")),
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
	auth := handler.NewAuthHandler(app.IdentityService, app.IdentityService, app.ProfileService, app.SubscriptionService, app.Cfg, app.ClientIPResolver, app.AuthCookies, authRateLimiter)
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
