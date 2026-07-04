package routes

import (
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/app"
	"github.com/YashedP/go-boilerplate/internal/handler"
	"github.com/YashedP/go-boilerplate/internal/middleware"
)

func SetupRoutes(app *app.App) http.Handler {
	// Handlers
	seo := handler.NewSEOHandler(app.SitemapService)
	blog := handler.NewBlogHandler(app.BlogService)
	docs := handler.NewDocsHandler(app.DocsService)
	legal := handler.NewLegalHandler(app.LegalService)
	newsletter := handler.NewNewsletterHandler(app.EmailService)
	auth := handler.NewAuthHandler(app.AuthService, app.UserService, app.ProfileService, app.SubscriptionService, app.Cfg, app.ClientIPResolver, app.AuthCookies)
	account := handler.NewAccountHandler(app.AuthService, app.UserService, app.FileService, app.AuthCookies)
	profile := handler.NewProfileHandler(app.ProfileService)
	goal := handler.NewGoalHandler(app.GoalService)
	billing := handler.NewBillingHandler(app.SubscriptionService, app.UserService, app.ProfileService, app.PaymentService)
	apiSession := handler.NewSessionHandler(app.UserService, app.ProfileService, app.SubscriptionService)

	mux := http.NewServeMux()

	// ============================================================================
	// PUBLIC ROUTES
	// ============================================================================

	// Auth - Authentication flow (rate limited)
	rateLimiter := middleware.RateLimitAuth(app.ClientIPResolver)

	// SEO
	mux.HandleFunc("GET /robots.txt", seo.Robots)
	mux.HandleFunc("GET /sitemap.xml", seo.Sitemap)

	// Swagger
	registerSwaggerRoutes(mux, app.Cfg.IsProduction())

	// API
	mux.HandleFunc("GET /api/v1/session", api.Handle(apiSession.Session))
	mux.HandleFunc("POST /api/v1/auth/magic-link", rateLimiter(api.Handle(auth.APISendMagicLink)))
	mux.HandleFunc("GET /api/v1/auth/login-attempts/{id}", api.Handle(auth.APILoginAttempt))
	mux.HandleFunc("POST /api/v1/auth/login-attempts/{id}/complete", api.Handle(auth.APICompleteLoginAttempt))
	mux.HandleFunc("POST /api/v1/auth/password", rateLimiter(api.Handle(auth.APIPasswordAuth)))
	mux.HandleFunc("POST /api/v1/auth/logout", api.Handle(middleware.RequireAPIAuth(auth.APILogout)))
	mux.HandleFunc("POST /api/v1/auth/onboarding", api.Handle(middleware.RequireAPIAuth(auth.APICompleteOnboarding)))
	mux.HandleFunc("POST /api/v1/auth/forgot-password", rateLimiter(api.Handle(auth.APIForgotPassword)))
	mux.HandleFunc("POST /api/v1/auth/reset-password", rateLimiter(api.Handle(auth.APIResetPassword)))
	mux.HandleFunc("PATCH /api/v1/profile/name", api.Handle(middleware.RequireAPIAuth(profile.APIUpdateName)))
	mux.HandleFunc("PATCH /api/v1/account/email", api.Handle(middleware.RequireAPIAuth(account.APIChangeEmail)))
	mux.HandleFunc("POST /api/v1/account/password", api.Handle(middleware.RequireAPIAuth(account.APIChangePassword)))
	mux.HandleFunc("POST /api/v1/account/password/set", api.Handle(middleware.RequireAPIRecentAuth(app.AuthService, account.APISetPassword)))
	mux.HandleFunc("DELETE /api/v1/account/password", api.Handle(middleware.RequireAPIRecentAuth(app.AuthService, account.APIRemovePassword)))
	mux.HandleFunc("GET /api/v1/account/sign-in-methods", api.Handle(middleware.RequireAPIAuth(auth.APISignInMethods)))
	mux.HandleFunc("POST /api/v1/account/oauth/{provider}/connect", api.Handle(middleware.RequireAPIRecentAuth(app.AuthService, auth.APIStartOAuthConnect)))
	mux.HandleFunc("DELETE /api/v1/account/oauth/{provider}", api.Handle(middleware.RequireAPIRecentAuth(app.AuthService, auth.APIDisconnectOAuth)))
	mux.HandleFunc("GET /api/v1/account/avatar", api.Handle(middleware.RequireAPIAuth(account.APIAvatar)))
	mux.HandleFunc("POST /api/v1/account/avatar", api.Handle(middleware.RequireAPIAuth(account.APIUploadAvatar)))
	mux.HandleFunc("DELETE /api/v1/account/avatar", api.Handle(middleware.RequireAPIAuth(account.APIDeleteAvatar)))
	mux.HandleFunc("DELETE /api/v1/account", api.Handle(middleware.RequireAPIAuth(account.APIDeleteAccount)))
	mux.HandleFunc("GET /api/v1/billing/subscription", api.Handle(middleware.RequireAPIOnboarding(billing.APISubscription)))
	mux.HandleFunc("POST /api/v1/billing/checkout", api.Handle(middleware.RequireAPIOnboarding(billing.APICreateCheckout)))
	mux.HandleFunc("GET /api/v1/billing/portal", api.Handle(middleware.RequireAPIOnboarding(billing.APICustomerPortal)))
	mux.HandleFunc("GET /api/v1/goals", api.Handle(middleware.RequireAPIOnboarding(goal.APIGoals)))
	mux.HandleFunc("POST /api/v1/goals", api.Handle(middleware.RequireAPIOnboarding(goal.APICreate)))
	mux.HandleFunc("GET /api/v1/goals/{id}", api.Handle(middleware.RequireAPIOnboarding(goal.APIGoal)))
	mux.HandleFunc("PATCH /api/v1/goals/{id}", api.Handle(middleware.RequireAPIOnboarding(goal.APIUpdate)))
	mux.HandleFunc("DELETE /api/v1/goals/{id}", api.Handle(middleware.RequireAPIOnboarding(goal.APIDelete)))
	mux.HandleFunc("POST /api/v1/goals/{id}/entries/{step}/complete", api.Handle(middleware.RequireAPIOnboarding(goal.APICompleteEntry)))
	mux.HandleFunc("PATCH /api/v1/goals/{id}/entries/{step}", api.Handle(middleware.RequireAPIOnboarding(goal.APIUpdateEntry)))
	mux.HandleFunc("DELETE /api/v1/goals/{id}/entries/{step}", api.Handle(middleware.RequireAPIOnboarding(goal.APIUncompleteEntry)))
	mux.HandleFunc("GET /api/v1/content/blog/posts", api.Handle(blog.APIListPosts))
	mux.HandleFunc("GET /api/v1/content/blog/posts/{slug}", api.Handle(blog.APIShowPost))
	mux.HandleFunc("GET /api/v1/content/blog/tags/{tag}/posts", api.Handle(blog.APIListByTag))
	mux.HandleFunc("GET /api/v1/content/docs", api.Handle(docs.APIDocs))
	mux.HandleFunc("GET /api/v1/content/docs/{path...}", api.Handle(docs.APIDocsPage))
	mux.HandleFunc("GET /api/v1/content/legal/{page}", api.Handle(legal.APIShowPage))
	mux.HandleFunc("POST /api/v1/newsletter/subscribe", api.Handle(newsletter.APISubscribe))

	// OAuth
	mux.HandleFunc("GET /auth/google", rateLimiter(middleware.RequireGuest(auth.GoogleAuth)))
	mux.HandleFunc("GET /auth/google/callback", rateLimiter(auth.GoogleCallback))
	mux.HandleFunc("GET /auth/github", rateLimiter(middleware.RequireGuest(auth.GitHubAuth)))
	mux.HandleFunc("GET /auth/github/callback", rateLimiter(auth.GitHubCallback))

	// Token Verifications
	mux.HandleFunc("GET /auth/magic-link/{token}", auth.VerifyMagicLink)
	mux.HandleFunc("GET /auth/forgot-password/{token}", auth.VerifyForgotPassword)
	mux.HandleFunc("GET /auth/verify-email-change/{token}", auth.VerifyEmailChange)

	// ============================================================================
	// WEBHOOKS
	// ============================================================================

	// Stripe payment webhook
	mux.HandleFunc("POST /webhooks/payment/{provider}", billing.Webhook)

	// ============================================================================
	// FALLBACK
	// ============================================================================

	// 404
	mux.HandleFunc("/{path...}", http.NotFound)

	// Global middleware - executed in order (top to bottom)
	handler := middleware.Chain(
		mux,
		middleware.CORS(app.Cfg),
		middleware.RequestContext,
		middleware.Config(app.Cfg), // Config must precede middleware that reads app configuration.
		middleware.NonceMiddleware,
		middleware.SecurityHeaders, // Security headers for all responses (XSS, clickjacking, etc.)
		middleware.RequestLogging(app.ClientIPResolver),
		middleware.CSRFProtection(app.ClientIPResolver, app.AuthCookies), // CSRF protection for all state-changing requests
		middleware.AuthMiddleware(app.AuthService, app.ProfileService, app.AuthCookies),
		middleware.WithURLPath,
	)

	return handler
}
