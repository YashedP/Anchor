package handler

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
	"golang.org/x/oauth2/google"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/validation"
)

const (
	oauthStateCookieName   = "oauth_state"
	oauthStateCookieMaxAge = 10 * 60
	oauthStateBytes        = 32
)

var (
	ErrProviderEmailRequestFailed   = errors.New("provider email request failed")
	ErrProviderVerifiedEmailMissing = errors.New("provider verified email missing")
)

type authHandler struct {
	authService         authAuthService
	userService         userReader
	profileService      profileReader
	subscriptionService subscriptionReader
	fileService         avatarURLService
	googleOAuthConfig   *oauth2.Config
	githubOAuthConfig   *oauth2.Config
}

//nolint:interfacebloat
type authAuthService interface {
	VerifyMagicLink(ctx context.Context, token string) (*model.User, error)
	VerifyForgotPassword(ctx context.Context, token string) (*service.PasswordResetStart, error)
	SendMagicLink(ctx context.Context, email string) (*service.MagicLinkStart, error)
	VerifyEmailChange(ctx context.Context, token string) (*model.User, error)
	SendForgotPasswordLink(ctx context.Context, email string) error
	SetPasswordResetCookie(w http.ResponseWriter, secret string, expiry time.Time)
	ResetPassword(w http.ResponseWriter, r *http.Request, grantSecret, newPassword string) (*model.User, error)
	AuthenticateOAuth(ctx context.Context, email, provider string) (*model.User, error)
	LoginAttemptStatus(ctx context.Context, id, secret string) (string, error)
	CompleteLoginAttempt(ctx context.Context, id, secret string) (*model.User, error)
	SetLoginAttemptCookie(w http.ResponseWriter, secret string, expiry time.Time)
	ClearLoginAttemptCookie(w http.ResponseWriter)
	CreateSession(w http.ResponseWriter, r *http.Request, user *model.User) (*model.Session, error)
	RevokeSessionFromRequest(w http.ResponseWriter, r *http.Request)
	Login(ctx context.Context, email, password string) (*model.User, error)
	NeedsOnboarding(ctx context.Context, userID string) (bool, error)
	CompleteOnboarding(ctx context.Context, userID, name string) error
}

type userReader interface {
	ByID(ctx context.Context, id string) (*model.User, error)
}

type profileReader interface {
	ByUserID(ctx context.Context, userID string) (*model.Profile, error)
}

type subscriptionReader interface {
	Subscription(ctx context.Context, userID string) (*model.Subscription, error)
}

type avatarURLService interface {
	Avatar(ctx context.Context, userID, ownerType, ownerID string) (*model.File, error)
	URL(ctx context.Context, file *model.File) (string, error)
}

func NewAuthHandler(authService authAuthService, userService userReader, profileService profileReader, subscriptionService subscriptionReader, fileService avatarURLService, cfg *config.Config) *authHandler {
	return &authHandler{
		authService:         authService,
		userService:         userService,
		profileService:      profileService,
		subscriptionService: subscriptionService,
		fileService:         fileService,
		googleOAuthConfig: &oauth2.Config{
			ClientID:     cfg.GoogleClientID,
			ClientSecret: cfg.GoogleClientSecret,
			RedirectURL:  cfg.AppURL + "/auth/google/callback",
			Scopes:       []string{"https://www.googleapis.com/auth/userinfo.email"},
			Endpoint:     google.Endpoint,
		},
		githubOAuthConfig: &oauth2.Config{
			ClientID:     cfg.GitHubClientID,
			ClientSecret: cfg.GitHubClientSecret,
			RedirectURL:  cfg.AppURL + "/auth/github/callback",
			Scopes:       []string{"user:email"},
			Endpoint:     github.Endpoint,
		},
	}
}

type apiMagicLinkResponse struct {
	Status         string    `json:"status"`
	LoginAttemptID string    `json:"login_attempt_id"`
	ExpiresAt      time.Time `json:"expires_at"`
}

type apiLoginAttemptPathRequest struct {
	ID string `json:"id" validate:"required,uuid4"`
}

type apiEmailRequest struct {
	Email string `json:"email" validate:"required,email,max=254"`
}

type apiPasswordLoginRequest struct {
	Email    string `json:"email"    validate:"required,email,max=254"`
	Password string `json:"password" validate:"required"`
}

type apiResetPasswordRequest struct {
	NewPassword     string `json:"new_password"     validate:"required,min=12,max=72"`
	ConfirmPassword string `json:"confirm_password" validate:"required,eqfield=NewPassword"`
}

func (r apiResetPasswordRequest) Validate() error {
	return validateNewPassword(r.NewPassword)
}

type apiOnboardingRequest struct {
	Name string `json:"name" validate:"required,max=100"`
}

type oauthCallbackQueryRequest struct {
	State string `query:"state" validate:"required"`
	Code  string `query:"code"  validate:"required"`
}

// VerifyForgotPassword verifies a forgot-password token.
//
//	@Summary		Verify forgot password token
//	@Description	Consumes a forgot-password token, creates a short-lived reset grant, and redirects to the frontend reset form.
//	@Tags			auth,internal
//	@Produce		plain
//	@Param			token	path	string	true	"Forgot password token"
//	@Success		303		"Redirect to frontend"
//	@Failure		303		"Redirect to frontend auth error"
//	@Router			/auth/forgot-password/{token} [get]
func (h *authHandler) VerifyForgotPassword(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	start, err := h.authService.VerifyForgotPassword(r.Context(), token)
	if err != nil {
		slog.WarnContext(r.Context(), "forgot password verification failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	h.authService.SetPasswordResetCookie(w, start.GrantSecret, start.ExpiresAt)
	http.Redirect(w, r, cfg.FrontendResetPath, http.StatusSeeOther)
}

// VerifyEmailChange verifies an email-change token.
//
//	@Summary		Verify email change token
//	@Description	Consumes an email-change token, starts a session, and redirects to the configured frontend settings path.
//	@Tags			auth,internal
//	@Produce		plain
//	@Param			token	path	string	true	"Email change token"
//	@Success		303		"Redirect to frontend"
//	@Failure		303		"Redirect to frontend auth error"
//	@Router			/auth/verify-email-change/{token} [get]
func (h *authHandler) VerifyEmailChange(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	user, err := h.authService.VerifyEmailChange(r.Context(), token)
	if err != nil {
		slog.WarnContext(r.Context(), "email change verification failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	if !h.startSession(w, r, user, "email change") {
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	slog.InfoContext(r.Context(), "email changed", "user_id", user.ID, "new_email", user.Email)
	http.Redirect(w, r, cfg.FrontendSettingsPath+"?email_changed=1", http.StatusSeeOther)
}

// VerifyMagicLink verifies a magic-link token.
//
//	@Summary		Verify magic link token
//	@Description	Consumes a magic-link token, starts a session, and redirects to the configured frontend app or onboarding path.
//	@Tags			auth,internal
//	@Produce		plain
//	@Param			token	path	string	true	"Magic link token"
//	@Success		303		"Redirect to frontend"
//	@Failure		303		"Redirect to frontend auth error"
//	@Router			/auth/magic-link/{token} [get]
func (h *authHandler) VerifyMagicLink(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	user, err := h.authService.VerifyMagicLink(r.Context(), token)
	if err != nil {
		slog.WarnContext(r.Context(), "magic link verification failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	if !h.startSession(w, r, user, "magic link") {
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	needsOnboarding, err := h.authService.NeedsOnboarding(r.Context(), user.ID)
	if err != nil {
		slog.WarnContext(r.Context(), "failed to check onboarding status", "error", err, "user_id", user.ID)
	}

	if needsOnboarding {
		slog.InfoContext(r.Context(), "new user needs onboarding", "user_id", user.ID, "email", user.Email)
		http.Redirect(w, r, cfg.FrontendOnboardingPath, http.StatusSeeOther)

		return
	}

	slog.InfoContext(r.Context(), "user logged in via magic link", "user_id", user.ID, "email", user.Email)
	http.Redirect(w, r, cfg.FrontendAppPath, http.StatusSeeOther)
}

// GoogleAuth redirects user to Google OAuth consent screen.
//
//	@Summary		Start Google OAuth
//	@Description	Stores an OAuth state cookie and redirects the browser to Google.
//	@Tags			auth,internal
//	@Produce		plain
//	@Success		307	"Redirect to Google OAuth"
//	@Failure		429	{object}	api.Problem
//	@Router			/auth/google [get]
func (h *authHandler) GoogleAuth(w http.ResponseWriter, r *http.Request) {
	// Generate secure state token for CSRF protection
	state := generateOAuthState()

	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	isProduction := cfg != nil && cfg.IsProduction()

	// Store state in secure cookie
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   isProduction, // Secure flag based on APP_ENV (safer than r.TLS behind load balancers)
		SameSite: http.SameSiteLaxMode,
		MaxAge:   oauthStateCookieMaxAge,
	})

	url := h.googleOAuthConfig.AuthCodeURL(state, oauth2.AccessTypeOffline)
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

// GoogleCallback handles the OAuth callback from Google.
//
//	@Summary		Handle Google OAuth callback
//	@Description	Validates OAuth state, exchanges the provider code, starts a session, and redirects to the configured frontend path.
//	@Tags			auth,internal
//	@Produce		plain
//	@Param			state	query	string	true	"OAuth state"
//	@Param			code	query	string	true	"OAuth code"
//	@Success		303		"Redirect to frontend"
//	@Failure		303		"Redirect to frontend auth error"
//	@Failure		429		{string}	string	"Too many requests"
//	@Router			/auth/google/callback [get]
func (h *authHandler) GoogleCallback(w http.ResponseWriter, r *http.Request) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	var callback oauthCallbackQueryRequest
	if err := api.ParseQuery(r, &callback); err != nil {
		slog.WarnContext(r.Context(), "google oauth callback query parse failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	if err := api.Validate(callback); err != nil {
		slog.WarnContext(r.Context(), "google oauth callback validation failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	cookie, err := r.Cookie(oauthStateCookieName)
	if err != nil || cookie.Value != callback.State {
		slog.WarnContext(r.Context(), "google oauth state validation failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	// Clear state cookie
	http.SetCookie(w, &http.Cookie{
		Name:   oauthStateCookieName,
		Value:  "",
		Path:   "/",
		MaxAge: -1,
	})

	// Exchange code for token
	token, err := h.googleOAuthConfig.Exchange(r.Context(), callback.Code)
	if err != nil {
		slog.ErrorContext(r.Context(), "google oauth token exchange failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	// Get user info from Google
	client := h.googleOAuthConfig.Client(r.Context(), token)

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://www.googleapis.com/oauth2/v2/userinfo", nil)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to build google user info request", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	resp, err := client.Do(req)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get google user info", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	defer func(ctx context.Context) {
		closeErr := resp.Body.Close()
		if closeErr != nil {
			slog.ErrorContext(ctx, "failed to close response body", "error", closeErr)
		}
	}(r.Context())

	if resp.StatusCode != http.StatusOK {
		slog.ErrorContext(r.Context(), "google user info request failed", "status", resp.StatusCode)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	userEmail, err := parseGoogleVerifiedEmail(resp.Body)
	if err != nil {
		slog.WarnContext(r.Context(), "google oauth verified email unavailable", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	// Authenticate or create user
	user, err := h.authService.AuthenticateOAuth(r.Context(), userEmail, "google")
	if err != nil {
		slog.ErrorContext(r.Context(), "oauth authentication failed", "error", err, "email", userEmail)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	if !h.startSession(w, r, user, "google oauth") {
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	slog.InfoContext(r.Context(), "user logged in with google oauth", "user_id", user.ID, "email", user.Email)

	// Check if user needs onboarding
	needsOnboarding, err := h.authService.NeedsOnboarding(r.Context(), user.ID)
	if err != nil {
		slog.WarnContext(r.Context(), "failed to check onboarding status", "error", err, "user_id", user.ID)
	}

	if needsOnboarding {
		http.Redirect(w, r, cfg.FrontendOnboardingPath, http.StatusSeeOther)
	} else {
		http.Redirect(w, r, cfg.FrontendAppPath, http.StatusSeeOther)
	}
}

func parseGoogleVerifiedEmail(reader io.Reader) (string, error) {
	var userInfo struct {
		Email         string `json:"email"`
		VerifiedEmail bool   `json:"verified_email"`
	}

	if err := json.NewDecoder(reader).Decode(&userInfo); err != nil {
		return "", fmt.Errorf("decode google user info: %w", err)
	}

	if !userInfo.VerifiedEmail {
		return "", ErrProviderVerifiedEmailMissing
	}

	normalized := strings.TrimSpace(strings.ToLower(userInfo.Email))
	if err := validation.Validate(struct {
		Email string `validate:"required,email,max=254"`
	}{Email: normalized}); err != nil {
		return "", fmt.Errorf("validate google email: %w", err)
	}

	return normalized, nil
}

// GitHubAuth redirects user to GitHub OAuth consent screen.
//
//	@Summary		Start GitHub OAuth
//	@Description	Stores an OAuth state cookie and redirects the browser to GitHub.
//	@Tags			auth,internal
//	@Produce		plain
//	@Success		307	"Redirect to GitHub OAuth"
//	@Failure		429	{object}	api.Problem
//	@Router			/auth/github [get]
func (h *authHandler) GitHubAuth(w http.ResponseWriter, r *http.Request) {
	// Generate secure state token for CSRF protection
	state := generateOAuthState()

	// Get config from context to determine if we're in production
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	isProduction := cfg != nil && cfg.IsProduction()

	// Store state in secure cookie
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   isProduction, // Secure flag based on APP_ENV (safer than r.TLS behind load balancers)
		SameSite: http.SameSiteLaxMode,
		MaxAge:   oauthStateCookieMaxAge,
	})

	url := h.githubOAuthConfig.AuthCodeURL(state, oauth2.AccessTypeOffline)
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

// GitHubCallback handles the OAuth callback from GitHub.
//
//	@Summary		Handle GitHub OAuth callback
//	@Description	Validates OAuth state, exchanges the provider code, starts a session, and redirects to the configured frontend path.
//	@Tags			auth,internal
//	@Produce		plain
//	@Param			state	query	string	true	"OAuth state"
//	@Param			code	query	string	true	"OAuth code"
//	@Success		303		"Redirect to frontend"
//	@Failure		303		"Redirect to frontend auth error"
//	@Failure		429		{string}	string	"Too many requests"
//	@Router			/auth/github/callback [get]
func (h *authHandler) GitHubCallback(w http.ResponseWriter, r *http.Request) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	var callback oauthCallbackQueryRequest
	if err := api.ParseQuery(r, &callback); err != nil {
		slog.WarnContext(r.Context(), "github oauth callback query parse failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	if err := api.Validate(callback); err != nil {
		slog.WarnContext(r.Context(), "github oauth callback validation failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	cookie, err := r.Cookie(oauthStateCookieName)
	if err != nil || cookie.Value != callback.State {
		slog.WarnContext(r.Context(), "github oauth state validation failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	// Clear state cookie
	http.SetCookie(w, &http.Cookie{
		Name:   oauthStateCookieName,
		Value:  "",
		Path:   "/",
		MaxAge: -1,
	})

	// Exchange code for token
	token, err := h.githubOAuthConfig.Exchange(r.Context(), callback.Code)
	if err != nil {
		slog.ErrorContext(r.Context(), "github oauth token exchange failed", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	client := h.githubOAuthConfig.Client(r.Context(), token)

	userEmail, err := fetchGitHubPrimaryEmail(r.Context(), client)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get verified github email", "error", err)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	// Authenticate or create user
	user, err := h.authService.AuthenticateOAuth(r.Context(), userEmail, "github")
	if err != nil {
		slog.ErrorContext(r.Context(), "oauth authentication failed", "error", err, "email", userEmail)
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	if !h.startSession(w, r, user, "github oauth") {
		http.Redirect(w, r, cfg.FrontendAuthErrorPath, http.StatusSeeOther)

		return
	}

	slog.InfoContext(r.Context(), "user logged in with github oauth", "user_id", user.ID, "email", user.Email)

	// Check if user needs onboarding
	needsOnboarding, err := h.authService.NeedsOnboarding(r.Context(), user.ID)
	if err != nil {
		slog.WarnContext(r.Context(), "failed to check onboarding status", "error", err, "user_id", user.ID)
	}

	if needsOnboarding {
		http.Redirect(w, r, cfg.FrontendOnboardingPath, http.StatusSeeOther)
	} else {
		http.Redirect(w, r, cfg.FrontendAppPath, http.StatusSeeOther)
	}
}

// generateOAuthState creates cryptographically secure random state token for OAuth CSRF protection
func generateOAuthState() string {
	bytes := make([]byte, oauthStateBytes)

	_, err := rand.Read(bytes)
	if err != nil {
		panic("failed to generate oauth state: " + err.Error())
	}

	return base64.RawURLEncoding.EncodeToString(bytes)
}

func fetchGitHubPrimaryEmail(ctx context.Context, client *http.Client) (string, error) {
	emailReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user/emails", nil)
	if err != nil {
		return "", fmt.Errorf("build github user emails request: %w", err)
	}

	emailResp, err := client.Do(emailReq)
	if err != nil {
		return "", fmt.Errorf("get github user emails: %w", err)
	}

	defer func() {
		closeErr := emailResp.Body.Close()
		if closeErr != nil {
			slog.ErrorContext(ctx, "failed to close email response body", "error", closeErr)
		}
	}()

	if emailResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: status %d", ErrProviderEmailRequestFailed, emailResp.StatusCode)
	}

	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}

	err = json.NewDecoder(emailResp.Body).Decode(&emails)
	if err != nil {
		return "", fmt.Errorf("decode github emails: %w", err)
	}

	for _, email := range emails {
		if email.Primary && email.Verified {
			normalized := strings.TrimSpace(strings.ToLower(email.Email))
			if err := validation.Validate(struct {
				Email string `validate:"required,email,max=254"`
			}{Email: normalized}); err != nil {
				return "", fmt.Errorf("validate github primary email: %w", err)
			}

			return normalized, nil
		}
	}

	return "", ErrProviderVerifiedEmailMissing
}

// APISendMagicLink sends a magic link for login or signup.
//
//	@Summary		Send magic link
//	@Description	Sends a magic link to an existing or new user email address.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiEmailRequest	true	"Magic link request"
//	@Security		CSRFToken
//	@Success		202	{object}	apiMagicLinkResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/magic-link [post]
func (h *authHandler) APISendMagicLink(w http.ResponseWriter, r *http.Request) error {
	var body apiEmailRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Email = strings.TrimSpace(strings.ToLower(body.Email))
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	start, err := h.authService.SendMagicLink(r.Context(), body.Email)
	if err != nil {
		slog.WarnContext(r.Context(), "api magic link send failed", "error", err, "email", body.Email)

		return fmt.Errorf("send magic link: %w", err)
	}

	h.authService.SetLoginAttemptCookie(w, start.LoginAttemptSecret, start.ExpiresAt)
	api.WriteJSON(r.Context(), w, http.StatusAccepted, apiMagicLinkResponse{
		Status:         "accepted",
		LoginAttemptID: start.LoginAttemptID,
		ExpiresAt:      start.ExpiresAt,
	})

	return nil
}

// APILoginAttempt returns a browser-bound magic-link login attempt status.
//
//	@Summary		Get login attempt status
//	@Description	Returns the status of a browser-bound magic-link login attempt. Requires the HttpOnly login attempt cookie set by the magic-link request.
//	@Tags			auth
//	@Produce		json
//	@Param			id	path		string	true	"Login attempt ID"
//	@Success		200	{object}	api.StatusResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/login-attempts/{id} [get]
func (h *authHandler) APILoginAttempt(w http.ResponseWriter, r *http.Request) error {
	secretCookie, err := r.Cookie(service.LoginAttemptCookieName)
	if err != nil || secretCookie.Value == "" {
		return api.Unauthorized() //nolint:wrapcheck
	}

	path := apiLoginAttemptPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	status, err := h.authService.LoginAttemptStatus(r.Context(), path.ID, secretCookie.Value)
	if err != nil {
		slog.WarnContext(r.Context(), "api login attempt status failed", "error", err, "login_attempt_id", path.ID)

		if errors.Is(err, service.ErrLoginAttemptMissing) {
			return api.Unauthorized() //nolint:wrapcheck
		}

		return fmt.Errorf("load login attempt status: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, api.StatusResponse{Status: status})

	return nil
}

// APICompleteLoginAttempt completes a browser-bound magic-link login attempt.
//
//	@Summary		Complete login attempt
//	@Description	Creates a server-side session for the original browser after its magic link has been approved on any device. Requires the HttpOnly login attempt cookie and a valid CSRF token.
//	@Tags			auth
//	@Produce		json
//	@Param			id	path	string	true	"Login attempt ID"
//	@Security		CSRFToken
//	@Success		200	{object}	sessionResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/login-attempts/{id}/complete [post]
func (h *authHandler) APICompleteLoginAttempt(w http.ResponseWriter, r *http.Request) error {
	secretCookie, err := r.Cookie(service.LoginAttemptCookieName)
	if err != nil || secretCookie.Value == "" {
		return api.Unauthorized() //nolint:wrapcheck
	}

	path := apiLoginAttemptPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	user, err := h.authService.CompleteLoginAttempt(r.Context(), path.ID, secretCookie.Value)
	if err != nil {
		slog.WarnContext(r.Context(), "api login attempt completion failed", "error", err, "login_attempt_id", path.ID)

		if errors.Is(err, service.ErrLoginAttemptMissing) {
			return api.Unauthorized() //nolint:wrapcheck
		}

		return fmt.Errorf("complete login attempt: %w", err)
	}

	if _, err := h.authService.CreateSession(w, r, user); err != nil {
		slog.ErrorContext(r.Context(), "api login attempt session create failed", "error", err, "user_id", user.ID)

		return fmt.Errorf("create login attempt session: %w", err)
	}

	h.authService.ClearLoginAttemptCookie(w)

	return h.apiSessionForUser(w, r, http.StatusOK, user.ID)
}

// APIPasswordAuth signs in with email and password.
//
//	@Summary		Password login
//	@Description	Authenticates a verified user with password credentials and sets a server-side session cookie.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiPasswordLoginRequest	true	"Password login request"
//	@Security		CSRFToken
//	@Success		200	{object}	sessionResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/password [post]
func (h *authHandler) APIPasswordAuth(w http.ResponseWriter, r *http.Request) error {
	var body apiPasswordLoginRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Email = strings.TrimSpace(strings.ToLower(body.Email))
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	user, err := h.authService.Login(r.Context(), body.Email, body.Password)
	if err != nil {
		slog.WarnContext(r.Context(), "api password login failed", "error", err, "email", body.Email)

		return mapPasswordLoginError(err)
	}

	if _, err := h.authService.CreateSession(w, r, user); err != nil {
		slog.ErrorContext(r.Context(), "api session create failed", "error", err, "user_id", user.ID)

		return fmt.Errorf("create password login session: %w", err)
	}

	return h.apiSessionForUser(w, r, http.StatusOK, user.ID)
}

func mapPasswordLoginError(err error) error {
	switch {
	case errors.Is(err, service.ErrInvalidCredentials),
		errors.Is(err, service.ErrEmailNotVerified),
		errors.Is(err, service.ErrPasswordlessAccount):
		return api.Error(http.StatusUnauthorized, "invalid_credentials", "Invalid credentials", "Email or password is incorrect.") //nolint:wrapcheck
	default:
		return fmt.Errorf("password login: %w", err)
	}
}

// APILogout revokes the current session.
//
//	@Summary		Logout
//	@Description	Revokes the active server-side session and clears the session cookie.
//	@Tags			auth
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Router			/api/v1/auth/logout [post]
func (h *authHandler) APILogout(w http.ResponseWriter, r *http.Request) error {
	h.authService.RevokeSessionFromRequest(w, r)
	api.WriteNoContent(w)

	return nil
}

// APICompleteOnboarding completes onboarding for the current user.
//
//	@Summary		Complete onboarding
//	@Description	Sets the current user's display name and returns updated session boot state.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiOnboardingRequest	true	"Onboarding request"
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	sessionResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/onboarding [post]
func (h *authHandler) APICompleteOnboarding(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	var body apiOnboardingRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Name = strings.TrimSpace(body.Name)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.authService.CompleteOnboarding(r.Context(), userID, body.Name); err != nil {
		slog.WarnContext(r.Context(), "api onboarding failed", "error", err, "user_id", userID)

		return fmt.Errorf("complete onboarding: %w", err)
	}

	return h.apiSessionForUser(w, r, http.StatusOK, userID)
}

// APIForgotPassword sends a password reset link.
//
//	@Summary		Send forgot password link
//	@Description	Sends a password reset link when possible and always returns accepted for valid email format.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiEmailRequest	true	"Forgot password request"
//	@Security		CSRFToken
//	@Success		202	{object}	api.StatusResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/forgot-password [post]
func (h *authHandler) APIForgotPassword(w http.ResponseWriter, r *http.Request) error {
	var body apiEmailRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Email = strings.TrimSpace(strings.ToLower(body.Email))
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.authService.SendForgotPasswordLink(r.Context(), body.Email); err != nil {
		slog.WarnContext(r.Context(), "api forgot password failed", "error", err, "email", body.Email)

		if errors.Is(err, service.ErrForgotPasswordUserNotFound) ||
			errors.Is(err, service.ErrForgotPasswordPasswordlessAccount) {
			api.WriteJSON(r.Context(), w, http.StatusAccepted, api.StatusResponse{Status: "accepted"})

			return nil
		}

		return fmt.Errorf("send forgot password link: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusAccepted, api.StatusResponse{Status: "accepted"})

	return nil
}

// APIResetPassword completes password recovery.
//
//	@Summary		Reset password
//	@Description	Replaces the password using the HttpOnly reset-grant cookie and creates a new server-side session.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiResetPasswordRequest	true	"Password reset request"
//	@Security		CSRFToken
//	@Success		200	{object}	sessionResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/reset-password [post]
func (h *authHandler) APIResetPassword(w http.ResponseWriter, r *http.Request) error {
	grantCookie, err := r.Cookie(service.PasswordResetCookieName)
	if err != nil || grantCookie.Value == "" {
		return api.Unauthorized() //nolint:wrapcheck
	}

	var body apiResetPasswordRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	user, err := h.authService.ResetPassword(w, r, grantCookie.Value, body.NewPassword)
	if err != nil {
		if errors.Is(err, service.ErrInvalidVerifyToken) {
			return api.Unauthorized() //nolint:wrapcheck
		}

		return fmt.Errorf("reset password: %w", err)
	}

	return h.apiSessionForUser(w, r, http.StatusOK, user.ID)
}

func (h *authHandler) startSession(w http.ResponseWriter, r *http.Request, user *model.User, source string) bool {
	if _, err := h.authService.CreateSession(w, r, user); err != nil {
		slog.ErrorContext(r.Context(), "failed to create session", "error", err, "user_id", user.ID, "source", source)

		return false
	}

	return true
}

func (h *authHandler) apiSessionForUser(w http.ResponseWriter, r *http.Request, status int, userID string) error {
	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load api session user: %w", err)
	}

	avatar, err := h.fileService.Avatar(r.Context(), user.ID, "user", user.ID)
	if err == nil {
		user.AvatarURL, err = h.fileService.URL(r.Context(), avatar)
		if err != nil {
			return fmt.Errorf("generate api session avatar URL: %w", err)
		}
	}

	profile, err := h.profileService.ByUserID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load api session profile: %w", err)
	}

	subscription, err := h.subscriptionService.Subscription(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load api session subscription: %w", err)
	}

	writeSessionResponse(r.Context(), w, status, ctxkeys.Get(r.Context(), ctxkeys.Config), user, profile, subscription, ctxkeys.Get(r.Context(), ctxkeys.CSRFToken))

	return nil
}
