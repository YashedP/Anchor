package handler

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/idtoken"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/authredirect"
	"github.com/YashedP/go-boilerplate/internal/clientip"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
	"github.com/YashedP/go-boilerplate/internal/validation"
)

const (
	oauthStateCookieMaxAge  = 10 * 60
	oauthStateBytes         = 32
	oauthStateCookieVersion = "v1"
	oauthStateAAD           = "oauth_state:v1"
	oauthModeSignIn         = "sign_in"
	oauthModeConnect        = "connect"
	oauthModeRecentAuth     = "recent_auth"
)

var (
	ErrProviderEmailRequestFailed   = errors.New("provider email request failed")
	ErrProviderIdentityUnavailable  = errors.New("provider identity unavailable")
	ErrProviderVerifiedEmailMissing = errors.New("provider verified email missing")
	errInvalidOAuthStateFormat      = errors.New("invalid oauth state cookie format")
	errInvalidOAuthStateNonceSize   = errors.New("invalid oauth state nonce size")
)

type authHandler struct {
	authService             authAuthService
	userService             userReader
	profileService          profileReader
	subscriptionService     subscriptionReader
	googleOAuthConfig       *oauth2.Config
	githubOAuthConfig       *oauth2.Config
	oauthStateEncryptionKey []byte
	clientIPResolver        authClientIPResolver
	authCookies             *httpcookie.AuthCookies
}

//nolint:interfacebloat
type authAuthService interface {
	VerifyMagicLink(ctx context.Context, token string) (*model.User, error)
	CompleteRecentAuthMagicLink(ctx context.Context, token string) error
	VerifyForgotPassword(ctx context.Context, token string) (*service.PasswordResetStart, error)
	SendMagicLink(ctx context.Context, email string) (*service.MagicLinkStart, error)
	SendRecentAuthMagicLink(ctx context.Context, userID, sessionID string) (*service.MagicLinkStart, error)
	VerifyEmailChange(ctx context.Context, userID, sessionID, token string) (*model.User, error)
	SendForgotPasswordLink(ctx context.Context, email string) error
	ResetPassword(ctx context.Context, grantSecret, newPassword string, info service.SessionRequestInfo) (*service.PasswordResetCompletion, error)
	ConfirmRecentAuthPassword(ctx context.Context, userID, sessionID, password string) error
	AuthenticateOAuth(ctx context.Context, input service.OAuthIdentityInput) (*model.User, error)
	StartRecentAuthOAuth(ctx context.Context, userID string, provider model.OAuthProvider) error
	CompleteRecentAuthOAuth(ctx context.Context, userID, sessionID string, input service.OAuthIdentityInput) error
	ConnectOAuthIdentity(ctx context.Context, userID, sessionID string, input service.OAuthIdentityInput) error
	DisconnectOAuthIdentity(ctx context.Context, userID string, provider model.OAuthProvider) error
	SignInMethods(ctx context.Context, userID string) (*model.SignInMethods, error)
	LoginAttemptStatus(ctx context.Context, id, secret string) (model.LoginAttemptStatus, error)
	CompleteLoginAttempt(ctx context.Context, id, secret, currentUserID, currentSessionID string) (*service.LoginAttemptCompletion, error)
	CreateSession(ctx context.Context, userID string, info service.SessionRequestInfo) (*service.SessionStart, error)
	RecentAuthState(ctx context.Context, sessionID string) (*model.RecentAuthState, error)
	RevokeSession(ctx context.Context, rawSessionToken string) error
	Login(ctx context.Context, email, password string) (*model.User, error)
	CompleteOnboarding(ctx context.Context, userID, name string) error
}

type authClientIPResolver interface {
	Resolve(request *http.Request) string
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

var (
	_ authAuthService      = (*service.AuthService)(nil)
	_ authClientIPResolver = (*clientip.Resolver)(nil)
	_ userReader           = (*service.UserService)(nil)
	_ profileReader        = (*service.ProfileService)(nil)
	_ subscriptionReader   = (*service.SubscriptionService)(nil)
)

func NewAuthHandler(
	authService authAuthService,
	userService userReader,
	profileService profileReader,
	subscriptionService subscriptionReader,
	cfg *config.Config,
	clientIPResolver authClientIPResolver,
	authCookies *httpcookie.AuthCookies,
) *authHandler {
	return &authHandler{
		authService:             authService,
		userService:             userService,
		profileService:          profileService,
		subscriptionService:     subscriptionService,
		oauthStateEncryptionKey: append([]byte(nil), cfg.OAuthStateEncryptionKey...),
		clientIPResolver:        clientIPResolver,
		authCookies:             authCookies,
		googleOAuthConfig: &oauth2.Config{
			ClientID:     cfg.GoogleClientID,
			ClientSecret: cfg.GoogleClientSecret,
			RedirectURL:  cfg.AppURL + "/auth/google/callback",
			Scopes:       []string{"openid", "email", "profile"},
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
	Status         string         `json:"status"`
	LoginAttemptID string         `json:"login_attempt_id"`
	ExpiresAt      timestamp.Time `json:"expires_at"`
}

type apiLoginAttemptPathRequest struct {
	ID string `json:"id" validate:"required,uuid4"`
}

type authTokenPathRequest struct {
	Token string `json:"token" validate:"required"`
}

func (r authTokenPathRequest) Validate() error {
	if !service.IsAuthLinkTokenFormat(r.Token) {
		return validation.Field("token", "Enter a valid token.") //nolint:wrapcheck
	}

	return nil
}

type apiEmailRequest struct {
	Email string `json:"email" validate:"required,email,max=254"`
}

type apiPasswordLoginRequest struct {
	Email    string `json:"email"    validate:"required,email,max=254"`
	Password string `json:"password" validate:"required"`
}

type apiRecentAuthPasswordRequest struct {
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

type oauthProviderPathRequest struct {
	Provider string `json:"provider" validate:"required,oneof=google github"`
}

type authRequestContextKey string

const (
	authEmailRequestKey      authRequestContextKey = "auth_email_request"
	authLoginBodyKey         authRequestContextKey = "auth_login_body"
	authRecentAuthBodyKey    authRequestContextKey = "auth_recent_auth_body"
	authResetBodyKey         authRequestContextKey = "auth_reset_body"
	authLoginAttemptPathKey  authRequestContextKey = "auth_login_attempt_path"
	authOAuthProviderPathKey authRequestContextKey = "auth_oauth_provider_path"
)

var errMissingDecodedAuthRequest = errors.New("missing decoded auth request")

func withAuthRequest[T any](r *http.Request, key authRequestContextKey, value T) *http.Request {
	ctx := context.WithValue(r.Context(), key, value)

	return r.WithContext(ctx)
}

func decodedEmailRequest(r *http.Request) (apiEmailRequest, error) {
	value, ok := r.Context().Value(authEmailRequestKey).(apiEmailRequest)
	if !ok {
		return apiEmailRequest{}, fmt.Errorf("%w: email", errMissingDecodedAuthRequest)
	}

	return value, nil
}

func decodedPasswordLoginRequest(r *http.Request) (apiPasswordLoginRequest, error) {
	value, ok := r.Context().Value(authLoginBodyKey).(apiPasswordLoginRequest)
	if !ok {
		return apiPasswordLoginRequest{}, fmt.Errorf("%w: credential login", errMissingDecodedAuthRequest)
	}

	return value, nil
}

func decodedRecentAuthPasswordRequest(r *http.Request) (apiRecentAuthPasswordRequest, error) {
	value, ok := r.Context().Value(authRecentAuthBodyKey).(apiRecentAuthPasswordRequest)
	if !ok {
		return apiRecentAuthPasswordRequest{}, fmt.Errorf("%w: recent credential", errMissingDecodedAuthRequest)
	}

	return value, nil
}

func decodedResetPasswordRequest(r *http.Request) (apiResetPasswordRequest, error) {
	value, ok := r.Context().Value(authResetBodyKey).(apiResetPasswordRequest)
	if !ok {
		return apiResetPasswordRequest{}, fmt.Errorf("%w: credential reset", errMissingDecodedAuthRequest)
	}

	return value, nil
}

func decodedLoginAttemptPath(r *http.Request) (apiLoginAttemptPathRequest, error) {
	value, ok := r.Context().Value(authLoginAttemptPathKey).(apiLoginAttemptPathRequest)
	if !ok {
		return apiLoginAttemptPathRequest{}, fmt.Errorf("%w: login attempt path", errMissingDecodedAuthRequest)
	}

	return value, nil
}

func decodedOAuthProviderPath(r *http.Request) (oauthProviderPathRequest, error) {
	value, ok := r.Context().Value(authOAuthProviderPathKey).(oauthProviderPathRequest)
	if !ok {
		return oauthProviderPathRequest{}, fmt.Errorf("%w: oauth provider path", errMissingDecodedAuthRequest)
	}

	return value, nil
}

func (h *authHandler) DecodeAPIEmailRequest(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		var body apiEmailRequest
		if err := api.DecodeJSON(r, &body); err != nil {
			return err //nolint:wrapcheck
		}

		body.Email = strings.TrimSpace(strings.ToLower(body.Email))
		if err := api.Validate(body); err != nil {
			return err //nolint:wrapcheck
		}

		ctx := ctxkeys.Set(r.Context(), ctxkeys.AuthRateLimitEmail, body.Email)
		r = r.WithContext(ctx)

		return next(w, withAuthRequest(r, authEmailRequestKey, body))
	}
}

func (h *authHandler) DecodeAPIPasswordLogin(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		var body apiPasswordLoginRequest
		if err := api.DecodeJSON(r, &body); err != nil {
			return err //nolint:wrapcheck
		}

		body.Email = strings.TrimSpace(strings.ToLower(body.Email))
		if err := api.Validate(body); err != nil {
			return err //nolint:wrapcheck
		}

		ctx := ctxkeys.Set(r.Context(), ctxkeys.AuthRateLimitEmail, body.Email)
		r = r.WithContext(ctx)

		return next(w, withAuthRequest(r, authLoginBodyKey, body))
	}
}

func (h *authHandler) DecodeAPIRecentAuthPassword(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		var body apiRecentAuthPasswordRequest
		if err := api.DecodeJSON(r, &body); err != nil {
			return err //nolint:wrapcheck
		}

		if err := api.Validate(body); err != nil {
			return err //nolint:wrapcheck
		}

		return next(w, withAuthRequest(r, authRecentAuthBodyKey, body))
	}
}

func (h *authHandler) DecodeAPIResetPassword(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		grantSecret, ok := h.authCookies.PasswordResetSecret(r)
		if !ok {
			return api.Unauthorized()
		}

		var body apiResetPasswordRequest
		if err := api.DecodeJSON(r, &body); err != nil {
			return err //nolint:wrapcheck
		}

		if err := api.Validate(body); err != nil {
			return err //nolint:wrapcheck
		}

		ctx := ctxkeys.Set(r.Context(), ctxkeys.AuthRateLimitGrant, grantSecret)
		r = r.WithContext(ctx)

		return next(w, withAuthRequest(r, authResetBodyKey, body))
	}
}

func (h *authHandler) DecodeAPILoginAttemptPath(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		path := apiLoginAttemptPathRequest{ID: r.PathValue("id")}
		if err := api.Validate(path); err != nil {
			return err //nolint:wrapcheck
		}

		ctx := ctxkeys.Set(r.Context(), ctxkeys.AuthRateLimitID, path.ID)
		r = r.WithContext(ctx)

		return next(w, withAuthRequest(r, authLoginAttemptPathKey, path))
	}
}

func (h *authHandler) DecodeAPIOAuthProviderPath(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		path := oauthProviderPathRequest{Provider: r.PathValue("provider")}
		if err := api.Validate(path); err != nil {
			return err //nolint:wrapcheck
		}

		return next(w, withAuthRequest(r, authOAuthProviderPathKey, path))
	}
}

type oauthConnectStartResponse struct {
	AuthorizationURL string `json:"authorization_url"`
}

type oauthStateEnvelope struct {
	State     string         `json:"state"`
	Provider  string         `json:"provider"`
	Mode      string         `json:"mode"`
	CSRFToken string         `json:"csrf_token,omitempty"`
	UserID    string         `json:"user_id,omitempty"`
	SessionID string         `json:"session_id,omitempty"`
	ExpiresAt timestamp.Time `json:"expires_at"`
}

type oauthCallbackStateValidation struct {
	Callback  oauthCallbackQueryRequest
	Envelope  oauthStateEnvelope
	Provider  string
	UserID    string
	SessionID string
	CSRFToken string
	Now       time.Time
}

func (v oauthCallbackStateValidation) Validate() error {
	switch {
	case v.Envelope.State != v.Callback.State:
		return validation.Field("state", "oauth state does not match callback") //nolint:wrapcheck
	case v.Envelope.Provider != v.Provider:
		return validation.Field("provider", "oauth provider does not match state") //nolint:wrapcheck
	case v.Envelope.ExpiresAt.Before(v.Now):
		return validation.Field("expires_at", "oauth state has expired") //nolint:wrapcheck
	}

	switch v.Envelope.Mode {
	case oauthModeSignIn:
		return nil
	case oauthModeConnect, oauthModeRecentAuth:
		switch {
		case v.UserID == "" || v.UserID != v.Envelope.UserID:
			return validation.Field("user_id", "oauth state user binding is invalid") //nolint:wrapcheck
		case v.SessionID == "" || v.SessionID != v.Envelope.SessionID:
			return validation.Field("session_id", "oauth state session binding is invalid") //nolint:wrapcheck
		case v.CSRFToken == "" || v.CSRFToken != v.Envelope.CSRFToken:
			return validation.Field("csrf_token", "oauth state csrf binding is invalid") //nolint:wrapcheck
		default:
			return nil
		}
	default:
		return validation.Field("mode", "oauth state mode is invalid") //nolint:wrapcheck
	}
}

// VerifyForgotPassword verifies a forgot-password token.
//
//	@Summary		Verify forgot password token
//	@Description	Consumes a forgot-password token, creates a short-lived reset grant, and redirects to the frontend reset form.
//	@Tags			auth
//	@Produce		plain
//	@Param			token	path	string	true	"64-character lowercase hex forgot password token"
//	@Success		303		"Redirect to frontend"
//	@Failure		303		"Redirect to frontend auth handoff error"
//	@Router			/auth/forgot-password/{token} [get]
func (h *authHandler) VerifyForgotPassword(w http.ResponseWriter, r *http.Request) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	path := authTokenPathRequest{Token: r.PathValue("token")}
	if err := api.Validate(path); err != nil {
		slog.WarnContext(r.Context(), "forgot password verification token rejected", "error", err)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorInvalidResetToken), http.StatusSeeOther)

		return
	}

	start, err := h.authService.VerifyForgotPassword(r.Context(), path.Token)
	if err != nil {
		slog.WarnContext(r.Context(), "forgot password verification failed", "error", err)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorInvalidResetToken), http.StatusSeeOther)

		return
	}

	h.authCookies.SetPasswordReset(w, start.GrantSecret, start.ExpiresAt.Time)
	http.Redirect(w, r, cfg.FrontendURLFor(cfg.FrontendResetPath), http.StatusSeeOther)
}

// VerifyEmailChange verifies an email-change token.
//
//	@Summary		Verify email change token
//	@Description	Consumes an email-change token from the same browser session that requested the change and redirects to the frontend auth handoff route.
//	@Tags			auth
//	@Produce		plain
//	@Param			token	path	string	true	"64-character lowercase hex email change token"
//	@Success		303		"Redirect to frontend auth handoff"
//	@Failure		303		"Redirect to frontend auth handoff error"
//	@Router			/auth/verify-email-change/{token} [get]
func (h *authHandler) VerifyEmailChange(w http.ResponseWriter, r *http.Request) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	path := authTokenPathRequest{Token: r.PathValue("token")}
	if err := api.Validate(path); err != nil {
		slog.WarnContext(r.Context(), "email change verification token rejected", "error", err)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorInvalidEmailChange), http.StatusSeeOther)

		return
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	user, err := h.authService.VerifyEmailChange(r.Context(), userID, sessionID, path.Token)
	if err != nil {
		slog.WarnContext(r.Context(), "email change verification failed", "error", err)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorInvalidEmailChange), http.StatusSeeOther)

		return
	}

	slog.InfoContext(r.Context(), "email changed", "user_id", user.ID, "new_email", user.PrimaryEmail)
	http.Redirect(w, r, authSuccessRedirectURL(cfg, authredirect.ResultEmailChange), http.StatusSeeOther)
}

// VerifyMagicLink verifies a magic-link token.
//
//	@Summary		Verify magic link token
//	@Description	Consumes a magic-link token, starts a session, and redirects to the frontend auth handoff route.
//	@Tags			auth
//	@Produce		plain
//	@Param			token	path	string	true	"64-character lowercase hex magic link token"
//	@Success		303		"Redirect to frontend auth handoff"
//	@Failure		303		"Redirect to frontend auth handoff error"
//	@Router			/auth/magic-link/{token} [get]
func (h *authHandler) VerifyMagicLink(w http.ResponseWriter, r *http.Request) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	path := authTokenPathRequest{Token: r.PathValue("token")}
	if err := api.Validate(path); err != nil {
		slog.WarnContext(r.Context(), "magic link verification token rejected", "error", err)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorInvalidMagicLink), http.StatusSeeOther)

		return
	}

	user, err := h.authService.VerifyMagicLink(r.Context(), path.Token)
	if err != nil {
		slog.WarnContext(r.Context(), "magic link verification failed", "error", err)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorInvalidMagicLink), http.StatusSeeOther)

		return
	}

	if !h.startSession(w, r, user.ID, "magic link") {
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorSessionFailed), http.StatusSeeOther)

		return
	}

	if user.RequiresOnboarding() {
		slog.InfoContext(r.Context(), "new user needs onboarding", "user_id", user.ID, "email", user.PrimaryEmail)
	} else {
		slog.InfoContext(r.Context(), "user logged in via magic link", "user_id", user.ID, "email", user.PrimaryEmail)
	}

	http.Redirect(w, r, authSuccessRedirectURL(cfg, authredirect.ResultMagicLink), http.StatusSeeOther)
}

// VerifyRecentAuthMagicLink verifies a session-bound recent-auth magic-link token.
//
//	@Summary		Verify recent-auth magic link
//	@Description	Consumes a session-bound recent-auth magic-link token and redirects to the frontend recent-auth handoff route.
//	@Tags			auth
//	@Produce		plain
//	@Param			token	path	string	true	"64-character lowercase hex recent-auth magic link token"
//	@Success		303		"Redirect to frontend recent-auth handoff"
//	@Failure		303		"Redirect to frontend recent-auth handoff error"
//	@Router			/auth/recent/magic-link/{token} [get]
func (h *authHandler) VerifyRecentAuthMagicLink(w http.ResponseWriter, r *http.Request) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	path := authTokenPathRequest{Token: r.PathValue("token")}
	if err := api.Validate(path); err != nil {
		slog.WarnContext(r.Context(), "recent auth magic link verification token rejected", "error", err)
		http.Redirect(w, r, recentAuthErrorRedirectURL(cfg, authredirect.ErrorInvalidMagicLink), http.StatusSeeOther)

		return
	}

	if err := h.authService.CompleteRecentAuthMagicLink(r.Context(), path.Token); err != nil {
		slog.WarnContext(r.Context(), "recent auth magic link verification failed", "error", err)
		http.Redirect(w, r, recentAuthErrorRedirectURL(cfg, authredirect.ErrorInvalidMagicLink), http.StatusSeeOther)

		return
	}

	http.Redirect(w, r, recentAuthSuccessRedirectURL(cfg, authredirect.ResultMagicLink), http.StatusSeeOther)
}

// GoogleAuth starts Google OAuth sign-in.
//
//	@Summary		Start Google OAuth sign-in
//	@Description	Starts a browser sign-in flow, stores an OAuth state cookie, and redirects the browser to Google. Use POST /api/v1/account/oauth/{provider}/connect to connect Google to an existing signed-in account.
//	@Tags			auth
//	@Produce		plain
//	@Success		307	"Redirect to Google OAuth sign-in"
//	@Failure		429	{object}	api.Problem
//	@Router			/auth/google [get]
func (h *authHandler) GoogleAuth(w http.ResponseWriter, r *http.Request) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	authorizationURL, err := h.startOAuth(w, r, model.OAuthProviderGoogle, oauthModeSignIn, "", "")
	if err != nil {
		slog.ErrorContext(r.Context(), "start google oauth failed", "error", err)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorOAuthStartFailed), http.StatusSeeOther)

		return
	}

	http.Redirect(w, r, authorizationURL, http.StatusTemporaryRedirect)
}

// GoogleCallback handles the OAuth callback from Google.
//
//	@Summary		Handle Google OAuth callback
//	@Description	Validates OAuth state, exchanges the provider code, and redirects to the appropriate frontend handoff route.
//	@Tags			auth
//	@Produce		plain
//	@Param			state	query	string	true	"OAuth state"
//	@Param			code	query	string	true	"OAuth code"
//	@Success		303		"Redirect to frontend handoff"
//	@Failure		303		"Redirect to frontend handoff error"
//	@Failure		429		{string}	string	"Too many requests"
//	@Router			/auth/google/callback [get]
func (h *authHandler) GoogleCallback(w http.ResponseWriter, r *http.Request) {
	h.oauthCallback(w, r, string(model.OAuthProviderGoogle), h.googleOAuthConfig, h.fetchGoogleIdentity)
}

// GitHubAuth starts GitHub OAuth sign-in.
//
//	@Summary		Start GitHub OAuth sign-in
//	@Description	Starts a browser sign-in flow, stores an OAuth state cookie, and redirects the browser to GitHub. Use POST /api/v1/account/oauth/{provider}/connect to connect GitHub to an existing signed-in account.
//	@Tags			auth
//	@Produce		plain
//	@Success		307	"Redirect to GitHub OAuth sign-in"
//	@Failure		429	{object}	api.Problem
//	@Router			/auth/github [get]
func (h *authHandler) GitHubAuth(w http.ResponseWriter, r *http.Request) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	authorizationURL, err := h.startOAuth(w, r, model.OAuthProviderGitHub, oauthModeSignIn, "", "")
	if err != nil {
		slog.ErrorContext(r.Context(), "start github oauth failed", "error", err)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorOAuthStartFailed), http.StatusSeeOther)

		return
	}

	http.Redirect(w, r, authorizationURL, http.StatusTemporaryRedirect)
}

// GitHubCallback handles the OAuth callback from GitHub.
//
//	@Summary		Handle GitHub OAuth callback
//	@Description	Validates OAuth state, exchanges the provider code, and redirects to the appropriate frontend handoff route.
//	@Tags			auth
//	@Produce		plain
//	@Param			state	query	string	true	"OAuth state"
//	@Param			code	query	string	true	"OAuth code"
//	@Success		303		"Redirect to frontend handoff"
//	@Failure		303		"Redirect to frontend handoff error"
//	@Failure		429		{string}	string	"Too many requests"
//	@Router			/auth/github/callback [get]
func (h *authHandler) GitHubCallback(w http.ResponseWriter, r *http.Request) {
	h.oauthCallback(w, r, string(model.OAuthProviderGitHub), h.githubOAuthConfig, h.fetchGitHubIdentity)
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

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) startOAuth(w http.ResponseWriter, r *http.Request, provider model.OAuthProvider, mode, userID, sessionID string) (string, error) {
	oauthConfig, err := h.oauthConfig(provider)
	if err != nil {
		return "", err
	}

	state := generateOAuthState()
	envelope := oauthStateEnvelope{
		State:     state,
		Provider:  string(provider),
		Mode:      mode,
		CSRFToken: ctxkeys.Get(r.Context(), ctxkeys.CSRFToken),
		UserID:    userID,
		SessionID: sessionID,
		ExpiresAt: timestamp.Now().Add(oauthStateCookieMaxAge * time.Second),
	}

	cookieValue, err := h.encodeOAuthState(envelope)
	if err != nil {
		return "", err
	}

	h.authCookies.SetOAuthState(w, cookieValue, oauthStateCookieMaxAge)

	return oauthConfig.AuthCodeURL(state), nil
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) oauthConfig(provider model.OAuthProvider) (*oauth2.Config, error) {
	switch provider {
	case model.OAuthProviderGoogle:
		return h.googleOAuthConfig, nil
	case model.OAuthProviderGitHub:
		return h.githubOAuthConfig, nil
	default:
		return nil, service.ErrUnsupportedOAuthProvider
	}
}

//nolint:funcorder // OAuth state helpers stay near the callback flow they protect.
func (h *authHandler) encodeOAuthState(envelope oauthStateEnvelope) (string, error) {
	data, err := json.Marshal(envelope)
	if err != nil {
		return "", fmt.Errorf("encode oauth state: %w", err)
	}

	block, err := aes.NewCipher(h.oauthStateEncryptionKey)
	if err != nil {
		return "", fmt.Errorf("create oauth state cipher: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create oauth state aead: %w", err)
	}

	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate oauth state nonce: %w", err)
	}

	ciphertext := aead.Seal(nil, nonce, data, []byte(oauthStateAAD))

	return strings.Join([]string{
		oauthStateCookieVersion,
		base64.RawURLEncoding.EncodeToString(nonce),
		base64.RawURLEncoding.EncodeToString(ciphertext),
	}, "."), nil
}

//nolint:funcorder // OAuth state helpers stay near the callback flow they protect.
func (h *authHandler) decodeOAuthState(value string) (oauthStateEnvelope, error) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 || parts[0] != oauthStateCookieVersion {
		return oauthStateEnvelope{}, errInvalidOAuthStateFormat
	}

	nonce, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return oauthStateEnvelope{}, fmt.Errorf("decode oauth state nonce: %w", err)
	}

	ciphertext, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return oauthStateEnvelope{}, fmt.Errorf("decode oauth state ciphertext: %w", err)
	}

	block, err := aes.NewCipher(h.oauthStateEncryptionKey)
	if err != nil {
		return oauthStateEnvelope{}, fmt.Errorf("create oauth state cipher: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return oauthStateEnvelope{}, fmt.Errorf("create oauth state aead: %w", err)
	}

	if len(nonce) != aead.NonceSize() {
		return oauthStateEnvelope{}, errInvalidOAuthStateNonceSize
	}

	data, err := aead.Open(nil, nonce, ciphertext, []byte(oauthStateAAD))
	if err != nil {
		return oauthStateEnvelope{}, fmt.Errorf("decrypt oauth state: %w", err)
	}

	var envelope oauthStateEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return oauthStateEnvelope{}, fmt.Errorf("parse oauth state: %w", err)
	}

	return envelope, nil
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) oauthCallback(
	w http.ResponseWriter,
	r *http.Request,
	provider string,
	oauthConfig *oauth2.Config,
	fetchIdentity func(context.Context, *oauth2.Token, *http.Client) (service.OAuthIdentityInput, error),
) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	callback, envelope, ok := h.validateOAuthCallback(w, r, provider)
	if !ok {
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorOAuthStateInvalid), http.StatusSeeOther)

		return
	}

	token, err := oauthConfig.Exchange(r.Context(), callback.Code)
	if err != nil {
		slog.ErrorContext(r.Context(), "oauth token exchange failed", "error", err, "provider", provider)
		http.Redirect(w, r, oauthCallbackErrorRedirectURL(cfg, envelope, authredirect.ErrorOAuthExchangeFailed), http.StatusSeeOther)

		return
	}

	input, err := fetchIdentity(r.Context(), token, oauthConfig.Client(r.Context(), token))
	if err != nil {
		slog.WarnContext(r.Context(), "oauth provider identity unavailable", "error", err, "provider", provider)
		http.Redirect(w, r, oauthCallbackErrorRedirectURL(cfg, envelope, oauthIdentityErrorCode(err)), http.StatusSeeOther)

		return
	}

	switch envelope.Mode {
	case oauthModeSignIn:
		h.completeOAuthSignIn(w, r, input)
	case oauthModeConnect:
		h.completeOAuthConnect(w, r, envelope, input)
	case oauthModeRecentAuth:
		h.completeOAuthRecentAuth(w, r, envelope, input)
	default:
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorOAuthStateInvalid), http.StatusSeeOther)
	}
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) validateOAuthCallback(
	w http.ResponseWriter,
	r *http.Request,
	provider string,
) (oauthCallbackQueryRequest, oauthStateEnvelope, bool) {
	var callback oauthCallbackQueryRequest
	if err := api.ParseQuery(r, &callback); err != nil {
		slog.WarnContext(r.Context(), "oauth callback query parse failed", "error", err, "provider", provider)

		return callback, oauthStateEnvelope{}, false
	}

	if err := api.Validate(callback); err != nil {
		slog.WarnContext(r.Context(), "oauth callback validation failed", "error", err, "provider", provider)

		return callback, oauthStateEnvelope{}, false
	}

	cookieValue, ok := h.authCookies.OAuthState(r)
	if !ok {
		slog.WarnContext(r.Context(), "oauth state cookie missing", "provider", provider, "cookie_name", h.authCookies.OAuthStateCookieName())

		return callback, oauthStateEnvelope{}, false
	}

	h.authCookies.ClearOAuthState(w)

	envelope, err := h.decodeOAuthState(cookieValue)
	if err != nil {
		slog.WarnContext(r.Context(), "oauth state validation failed", "error", err, "provider", provider)

		return callback, oauthStateEnvelope{}, false
	}

	err = api.Validate(oauthCallbackStateValidation{
		Callback:  callback,
		Envelope:  envelope,
		Provider:  provider,
		UserID:    ctxkeys.Get(r.Context(), ctxkeys.UserID),
		SessionID: ctxkeys.Get(r.Context(), ctxkeys.SessionID),
		CSRFToken: ctxkeys.Get(r.Context(), ctxkeys.CSRFToken),
		Now:       time.Now(),
	})
	if err != nil {
		slog.WarnContext(r.Context(), "oauth state validation failed", "error", err, "provider", provider)

		return callback, oauthStateEnvelope{}, false
	}

	return callback, envelope, true
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) completeOAuthSignIn(w http.ResponseWriter, r *http.Request, input service.OAuthIdentityInput) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	user, err := h.authService.AuthenticateOAuth(r.Context(), input)
	if err != nil {
		slog.WarnContext(r.Context(), "oauth authentication failed", "error", err, "provider", input.Provider)
		http.Redirect(w, r, authErrorRedirectURL(cfg, oauthErrorCode(err)), http.StatusSeeOther)

		return
	}

	if !h.startSession(w, r, user.ID, string(input.Provider)+" oauth") {
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorOAuthSessionFailed), http.StatusSeeOther)

		return
	}

	if user.RequiresOnboarding() {
		slog.InfoContext(r.Context(), "new user needs onboarding after oauth", "user_id", user.ID, "provider", input.Provider)
	}

	http.Redirect(w, r, authSuccessRedirectURL(cfg, authredirect.ResultOAuth), http.StatusSeeOther)
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) completeOAuthConnect(w http.ResponseWriter, r *http.Request, envelope oauthStateEnvelope, input service.OAuthIdentityInput) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	if err := h.authService.ConnectOAuthIdentity(r.Context(), envelope.UserID, envelope.SessionID, input); err != nil {
		slog.WarnContext(r.Context(), "oauth connect failed", "error", err, "user_id", envelope.UserID, "provider", input.Provider)
		http.Redirect(w, r, authErrorRedirectURL(cfg, oauthErrorCode(err)), http.StatusSeeOther)

		return
	}

	http.Redirect(w, r, authSuccessRedirectURL(cfg, authredirect.ResultOAuthConnect), http.StatusSeeOther)
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) completeOAuthRecentAuth(w http.ResponseWriter, r *http.Request, envelope oauthStateEnvelope, input service.OAuthIdentityInput) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	if err := h.authService.CompleteRecentAuthOAuth(r.Context(), envelope.UserID, envelope.SessionID, input); err != nil {
		slog.WarnContext(r.Context(), "oauth recent auth failed", "error", err, "user_id", envelope.UserID, "provider", input.Provider)
		http.Redirect(w, r, recentAuthErrorRedirectURL(cfg, oauthErrorCode(err)), http.StatusSeeOther)

		return
	}

	http.Redirect(w, r, recentAuthSuccessRedirectURL(cfg, authredirect.ResultOAuth), http.StatusSeeOther)
}

func authSuccessRedirectURL(cfg *config.Config, value authredirect.AuthResult) string {
	return authredirect.Success(cfg, value)
}

func authErrorRedirectURL(cfg *config.Config, code authredirect.ErrorCode) string {
	return authredirect.Error(cfg, code)
}

func recentAuthSuccessRedirectURL(cfg *config.Config, value authredirect.AuthResult) string {
	return authredirect.RecentSuccess(cfg, value)
}

func recentAuthErrorRedirectURL(cfg *config.Config, code authredirect.ErrorCode) string {
	return authredirect.RecentError(cfg, code)
}

func oauthCallbackErrorRedirectURL(cfg *config.Config, envelope oauthStateEnvelope, code authredirect.ErrorCode) string {
	if envelope.Mode == oauthModeRecentAuth {
		return recentAuthErrorRedirectURL(cfg, code)
	}

	return authErrorRedirectURL(cfg, code)
}

func oauthErrorCode(err error) authredirect.ErrorCode {
	switch {
	case errors.Is(err, service.ErrOAuthIdentityNotLinked),
		errors.Is(err, service.ErrEmailAlreadyLinked):
		return authredirect.ErrorOAuthIdentityNotLinked
	case errors.Is(err, service.ErrOAuthIdentityAlreadyLinked):
		return authredirect.ErrorOAuthIdentityAlreadyLinked
	case errors.Is(err, service.ErrOAuthProviderAlreadyConnected):
		return authredirect.ErrorOAuthProviderConnected
	case errors.Is(err, service.ErrRecentAuthRequired):
		return authredirect.ErrorRecentAuthRequired
	case errors.Is(err, service.ErrEmailNotVerified):
		return authredirect.ErrorEmailNotVerified
	default:
		return authredirect.ErrorOAuthFailed
	}
}

func oauthIdentityErrorCode(err error) authredirect.ErrorCode {
	if errors.Is(err, ErrProviderVerifiedEmailMissing) {
		return authredirect.ErrorEmailNotVerified
	}

	return authredirect.ErrorOAuthIdentityUnavailable
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) fetchGoogleIdentity(ctx context.Context, token *oauth2.Token, _ *http.Client) (service.OAuthIdentityInput, error) {
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || strings.TrimSpace(rawIDToken) == "" {
		return service.OAuthIdentityInput{}, ErrProviderIdentityUnavailable
	}

	payload, err := idtoken.Validate(ctx, rawIDToken, h.googleOAuthConfig.ClientID)
	if err != nil {
		return service.OAuthIdentityInput{}, fmt.Errorf("validate google id token: %w", err)
	}

	return googleIdentityFromIDTokenPayload(payload)
}

func googleIdentityFromIDTokenPayload(payload *idtoken.Payload) (service.OAuthIdentityInput, error) {
	subject := strings.TrimSpace(payload.Subject)
	if subject == "" {
		return service.OAuthIdentityInput{}, ErrProviderIdentityUnavailable
	}

	verified, err := googleIDTokenClaimBool(payload, "email_verified")
	if err != nil {
		return service.OAuthIdentityInput{}, err
	}

	normalizedEmail := ""

	if verified {
		email, err := googleIDTokenClaimString(payload, "email")
		if err != nil {
			return service.OAuthIdentityInput{}, err
		}

		normalizedEmail = strings.TrimSpace(strings.ToLower(email))
		if err := validateProviderEmail(normalizedEmail); err != nil {
			return service.OAuthIdentityInput{}, err
		}
	}

	return service.OAuthIdentityInput{
		Provider:              model.OAuthProviderGoogle,
		ProviderSubject:       subject,
		ProviderEmail:         normalizedEmail,
		ProviderEmailVerified: verified,
	}, nil
}

func googleIDTokenClaimString(payload *idtoken.Payload, key string) (string, error) {
	value, ok := payload.Claims[key]
	if !ok || value == nil {
		return "", nil
	}

	str, ok := value.(string)
	if !ok {
		return "", ErrProviderIdentityUnavailable
	}

	return str, nil
}

func googleIDTokenClaimBool(payload *idtoken.Payload, key string) (bool, error) {
	value, ok := payload.Claims[key]
	if !ok || value == nil {
		return false, nil
	}

	verified, ok := value.(bool)
	if !ok {
		return false, ErrProviderIdentityUnavailable
	}

	return verified, nil
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) fetchGitHubIdentity(ctx context.Context, _ *oauth2.Token, client *http.Client) (service.OAuthIdentityInput, error) {
	subject, err := fetchGitHubSubject(ctx, client)
	if err != nil {
		return service.OAuthIdentityInput{}, err
	}

	email, err := fetchGitHubPrimaryEmail(ctx, client)
	if err != nil {
		if errors.Is(err, ErrProviderVerifiedEmailMissing) {
			return service.OAuthIdentityInput{
				Provider:        model.OAuthProviderGitHub,
				ProviderSubject: subject,
			}, nil
		}

		return service.OAuthIdentityInput{}, err
	}

	return service.OAuthIdentityInput{
		Provider:              model.OAuthProviderGitHub,
		ProviderSubject:       subject,
		ProviderEmail:         email,
		ProviderEmailVerified: true,
	}, nil
}

func fetchGitHubSubject(ctx context.Context, client *http.Client) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return "", fmt.Errorf("build github user request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("get github user: %w", err)
	}

	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "failed to close github user response body", "error", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: status %d", ErrProviderEmailRequestFailed, resp.StatusCode)
	}

	var user struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&user); err != nil {
		return "", fmt.Errorf("decode github user: %w", err)
	}

	if user.ID <= 0 {
		return "", ErrProviderIdentityUnavailable
	}

	return strconv.FormatInt(user.ID, 10), nil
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
			if err := validateProviderEmail(normalized); err != nil {
				return "", err
			}

			return normalized, nil
		}
	}

	return "", ErrProviderVerifiedEmailMissing
}

func validateProviderEmail(email string) error {
	if err := validation.Validate(struct {
		Email string `validate:"required,email,max=254"`
	}{Email: email}); err != nil {
		return fmt.Errorf("validate provider email: %w", err)
	}

	return nil
}

// APISignInMethods returns the current account's configured sign-in methods.
//
//	@Summary		Get sign-in methods
//	@Description	Returns password, magic-link, and connected OAuth sign-in methods for the authenticated account.
//	@Tags			account
//	@Produce		json
//	@Security		SessionCookie
//	@Success		200	{object}	model.SignInMethods
//	@Failure		401	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/account/sign-in-methods [get]
func (h *authHandler) APISignInMethods(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	methods, err := h.authService.SignInMethods(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load sign-in methods: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, methods)

	return nil
}

// APIConfirmRecentAuthPassword confirms recent auth with the current account password.
//
//	@Summary		Confirm recent auth with password
//	@Description	Refreshes the current browser session's recent-auth window after verifying the current account password.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiRecentAuthPasswordRequest	true	"Recent auth password request"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/recent/password [post]
func (h *authHandler) APIConfirmRecentAuthPassword(w http.ResponseWriter, r *http.Request) error {
	body, err := decodedRecentAuthPasswordRequest(r)
	if err != nil {
		return err
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	if err := h.authService.ConfirmRecentAuthPassword(r.Context(), userID, sessionID, body.Password); err != nil {
		return mapRecentAuthError(err)
	}

	api.WriteNoContent(w)

	return nil
}

// APISendRecentAuthMagicLink sends a session-bound magic link for recent-auth confirmation.
//
//	@Summary		Send recent-auth magic link
//	@Description	Sends a magic link to the current account email and creates a browser-bound login attempt for polling recent-auth completion.
//	@Tags			auth
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Success		202	{object}	apiMagicLinkResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/recent/magic-link [post]
func (h *authHandler) APISendRecentAuthMagicLink(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	start, err := h.authService.SendRecentAuthMagicLink(r.Context(), userID, sessionID)
	if err != nil {
		return mapRecentAuthError(err)
	}

	h.authCookies.SetLoginAttempt(w, start.LoginAttemptSecret, start.ExpiresAt.Time)
	api.WriteJSON(r.Context(), w, http.StatusAccepted, apiMagicLinkResponse{
		Status:         "sent",
		LoginAttemptID: start.LoginAttemptID,
		ExpiresAt:      start.ExpiresAt,
	})

	return nil
}

// APIStartRecentAuthOAuth starts an authenticated OAuth recent-auth flow.
//
//	@Summary		Start OAuth recent auth
//	@Description	Creates a provider authorization URL for refreshing the current browser session's recent-auth window.
//	@Tags			auth
//	@Produce		json
//	@Param			provider	path	string	true	"OAuth provider"	Enums(google, github)
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	oauthConnectStartResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/recent/oauth/{provider} [post]
func (h *authHandler) APIStartRecentAuthOAuth(w http.ResponseWriter, r *http.Request) error {
	path, err := decodedOAuthProviderPath(r)
	if err != nil {
		return err
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	provider := model.OAuthProvider(path.Provider)

	if err := h.authService.StartRecentAuthOAuth(r.Context(), userID, provider); err != nil {
		return mapRecentAuthError(err)
	}

	authorizationURL, err := h.startOAuth(w, r, provider, oauthModeRecentAuth, userID, sessionID)
	if err != nil {
		return fmt.Errorf("start recent auth oauth: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, oauthConnectStartResponse{AuthorizationURL: authorizationURL})

	return nil
}

// APIStartOAuthConnect starts an authenticated OAuth connection flow.
//
//	@Summary		Start OAuth connect
//	@Description	Creates a provider authorization URL for connecting an OAuth identity to the current account.
//	@Tags			account
//	@Produce		json
//	@Param			provider	path	string	true	"OAuth provider"	Enums(google, github)
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	oauthConnectStartResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/account/oauth/{provider}/connect [post]
func (h *authHandler) APIStartOAuthConnect(w http.ResponseWriter, r *http.Request) error {
	path := oauthProviderPathRequest{Provider: r.PathValue("provider")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	authorizationURL, err := h.startOAuth(w, r, model.OAuthProvider(path.Provider), oauthModeConnect, userID, sessionID)
	if err != nil {
		return fmt.Errorf("start oauth connect: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, oauthConnectStartResponse{AuthorizationURL: authorizationURL})

	return nil
}

// APIDisconnectOAuth disconnects an OAuth identity from the current account.
//
//	@Summary		Disconnect OAuth identity
//	@Description	Removes the selected OAuth sign-in method from the authenticated account.
//	@Tags			account
//	@Produce		json
//	@Param			provider	path	string	true	"OAuth provider"	Enums(google, github)
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/account/oauth/{provider} [delete]
func (h *authHandler) APIDisconnectOAuth(w http.ResponseWriter, r *http.Request) error {
	path := oauthProviderPathRequest{Provider: r.PathValue("provider")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	if err := h.authService.DisconnectOAuthIdentity(r.Context(), userID, model.OAuthProvider(path.Provider)); err != nil {
		return mapAuthMethodMutationError(err)
	}

	api.WriteNoContent(w)

	return nil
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
	body, err := decodedEmailRequest(r)
	if err != nil {
		return err
	}

	start, err := h.authService.SendMagicLink(r.Context(), body.Email)
	if err != nil {
		slog.WarnContext(r.Context(), "api magic link send failed", "error", err, "email", body.Email)

		return fmt.Errorf("send magic link: %w", err)
	}

	h.authCookies.SetLoginAttempt(w, start.LoginAttemptSecret, start.ExpiresAt.Time)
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
//	@Param			id	path	string	true	"Login attempt ID"
//	@Success		200	{object}	api.StatusResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/login-attempts/{id} [get]
func (h *authHandler) APILoginAttempt(w http.ResponseWriter, r *http.Request) error {
	secret, ok := h.authCookies.LoginAttemptSecret(r)
	if !ok {
		return api.Unauthorized() //nolint:wrapcheck
	}

	path := apiLoginAttemptPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	status, err := h.authService.LoginAttemptStatus(r.Context(), path.ID, secret)
	if err != nil {
		slog.WarnContext(r.Context(), "api login attempt status failed", "error", err, "login_attempt_id", path.ID)

		if errors.Is(err, service.ErrLoginAttemptMissing) {
			return api.Unauthorized() //nolint:wrapcheck
		}

		return fmt.Errorf("load login attempt status: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, api.StatusResponse{Status: string(status)})

	return nil
}

// APICompleteLoginAttempt completes a browser-bound magic-link login attempt.
//
//	@Summary		Complete login attempt
//	@Description	Completes a browser-bound login attempt. Sign-in attempts create a session response; recent-auth attempts refresh recent-auth state and return no content.
//	@Tags			auth
//	@Produce		json
//	@Param			id	path		string	true	"Login attempt ID"
//	@Security		CSRFToken
//	@Success		200	{object}	model.SessionResponse
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/login-attempts/{id}/complete [post]
func (h *authHandler) APICompleteLoginAttempt(w http.ResponseWriter, r *http.Request) error {
	path, err := decodedLoginAttemptPath(r)
	if err != nil {
		return err
	}

	secret, ok := h.authCookies.LoginAttemptSecret(r)
	if !ok {
		return api.Unauthorized() //nolint:wrapcheck
	}

	currentUserID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	currentSessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	completion, err := h.authService.CompleteLoginAttempt(r.Context(), path.ID, secret, currentUserID, currentSessionID)
	if err != nil {
		slog.WarnContext(r.Context(), "api login attempt completion failed", "error", err, "login_attempt_id", path.ID)

		if errors.Is(err, service.ErrLoginAttemptMissing) {
			return api.Unauthorized() //nolint:wrapcheck
		}

		return fmt.Errorf("complete login attempt: %w", err)
	}

	h.authCookies.ClearLoginAttempt(w)

	if completion.Purpose == model.LoginAttemptPurposeRecentAuth {
		// The same endpoint completes both magic-link sign-in and recent-auth
		// handoff. Recent-auth has already refreshed the current session.
		api.WriteNoContent(w)

		return nil
	}

	sessionStart, err := h.authService.CreateSession(r.Context(), completion.UserID, h.sessionRequestInfo(r))
	if err != nil {
		slog.ErrorContext(r.Context(), "api login attempt session create failed", "error", err, "user_id", completion.UserID)

		return fmt.Errorf("create login attempt session: %w", err)
	}

	h.authCookies.SetSession(w, sessionStart.Token, sessionStart.Session.ExpiresAt.Time)

	return h.apiSessionForUser(w, r, http.StatusOK, completion.UserID, sessionStart.Session.ID)
}

// APIPasswordAuth signs in with email and password.
//
//	@Summary		Password login
//	@Description	Authenticates a verified user with password credentials and sets a server-side session cookie.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiPasswordLoginRequest	true	"Password login request"
//	@Security		CSRFToken
//	@Success		200	{object}	model.SessionResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/password [post]
func (h *authHandler) APIPasswordAuth(w http.ResponseWriter, r *http.Request) error {
	body, err := decodedPasswordLoginRequest(r)
	if err != nil {
		return err
	}

	user, err := h.authService.Login(r.Context(), body.Email, body.Password)
	if err != nil {
		slog.WarnContext(r.Context(), "api password login failed", "error", err, "email", body.Email)

		return mapPasswordLoginError(err)
	}

	sessionStart, err := h.authService.CreateSession(r.Context(), user.ID, h.sessionRequestInfo(r))
	if err != nil {
		slog.ErrorContext(r.Context(), "api session create failed", "error", err, "user_id", user.ID)

		return fmt.Errorf("create password login session: %w", err)
	}

	h.authCookies.SetSession(w, sessionStart.Token, sessionStart.Session.ExpiresAt.Time)

	return h.apiSessionForKnownUser(w, r, http.StatusOK, user, sessionStart.Session.ID)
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

func mapRecentAuthError(err error) error {
	switch {
	case errors.Is(err, service.ErrInvalidCredentials):
		return api.Error(http.StatusUnauthorized, "invalid_credentials", "Invalid credentials", "Password is incorrect.") //nolint:wrapcheck
	case errors.Is(err, service.ErrPasswordlessAccount):
		return api.Error(http.StatusUnprocessableEntity, "password_auth_unavailable", "Password auth unavailable", "This account does not have a password sign-in method.") //nolint:wrapcheck
	case errors.Is(err, service.ErrOAuthIdentityNotLinked):
		return api.Error(http.StatusUnprocessableEntity, "oauth_identity_not_linked", "OAuth identity not linked", "This provider is not connected to the current account.") //nolint:wrapcheck
	case errors.Is(err, service.ErrUnsupportedOAuthProvider):
		return api.Error(http.StatusUnprocessableEntity, "unsupported_oauth_provider", "Unsupported OAuth provider", "This OAuth provider is not supported.") //nolint:wrapcheck
	case errors.Is(err, service.ErrRecentAuthRequired):
		return api.Unauthorized() //nolint:wrapcheck
	default:
		return fmt.Errorf("recent auth: %w", err)
	}
}

func mapAuthMethodMutationError(err error) error {
	switch {
	case errors.Is(err, service.ErrRecentAuthRequired):
		return api.Error(http.StatusForbidden, "recent_auth_required", "Recent authentication required", "Sign in again before changing sign-in methods.") //nolint:wrapcheck
	case errors.Is(err, service.ErrOAuthIdentityAlreadyLinked):
		return api.Error(http.StatusUnprocessableEntity, "oauth_identity_already_linked", "OAuth identity already linked", "This provider account is already connected to another user.") //nolint:wrapcheck
	case errors.Is(err, service.ErrEmailAlreadyLinked):
		return api.Error(http.StatusUnprocessableEntity, "email_already_linked", "Email already linked", "This provider email is already linked to another account.") //nolint:wrapcheck
	case errors.Is(err, service.ErrOAuthProviderAlreadyConnected):
		return api.Error(http.StatusUnprocessableEntity, "oauth_provider_already_connected", "OAuth provider already connected", "This account already has an identity for that provider.") //nolint:wrapcheck
	default:
		return fmt.Errorf("auth method mutation: %w", err)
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
	sessionToken, _ := h.authCookies.SessionToken(r)
	if err := h.authService.RevokeSession(r.Context(), sessionToken); err != nil {
		slog.WarnContext(r.Context(), "failed to revoke session", "error", err)
	}

	h.authCookies.ClearSession(w)
	api.WriteNoContent(w)

	return nil
}

// APICompleteOnboarding completes onboarding for the current user.
//
//	@Summary		Complete onboarding
//	@Description	Sets the current user's display name and onboarding state.
//	@Tags			auth
//	@Param			request	body	apiOnboardingRequest	true	"Onboarding request"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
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

	api.WriteNoContent(w)

	return nil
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
	body, err := decodedEmailRequest(r)
	if err != nil {
		return err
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
//	@Success		200	{object}	model.SessionResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/auth/reset-password [post]
func (h *authHandler) APIResetPassword(w http.ResponseWriter, r *http.Request) error {
	body, err := decodedResetPasswordRequest(r)
	if err != nil {
		return err
	}

	grantSecret := ctxkeys.Get(r.Context(), ctxkeys.AuthRateLimitGrant)

	completion, err := h.authService.ResetPassword(r.Context(), grantSecret, body.NewPassword, h.sessionRequestInfo(r))
	if err != nil {
		if errors.Is(err, service.ErrInvalidVerifyToken) {
			return api.Unauthorized() //nolint:wrapcheck
		}

		return fmt.Errorf("reset password: %w", err)
	}

	h.authCookies.SetSession(w, completion.SessionStart.Token, completion.SessionStart.Session.ExpiresAt.Time)
	h.authCookies.ClearPasswordReset(w)

	return h.apiSessionForUser(w, r, http.StatusOK, completion.UserID, completion.SessionStart.Session.ID)
}

func (h *authHandler) startSession(w http.ResponseWriter, r *http.Request, userID string, source string) bool {
	sessionStart, err := h.authService.CreateSession(r.Context(), userID, h.sessionRequestInfo(r))
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to create session", "error", err, "user_id", userID, "source", source)

		return false
	}

	h.authCookies.SetSession(w, sessionStart.Token, sessionStart.Session.ExpiresAt.Time)

	return true
}

func (h *authHandler) sessionRequestInfo(r *http.Request) service.SessionRequestInfo {
	info := service.SessionRequestInfo{UserAgent: r.UserAgent()}
	info.IPAddress = h.clientIPResolver.Resolve(r)

	return info
}

func (h *authHandler) apiSessionForUser(w http.ResponseWriter, r *http.Request, status int, userID, sessionID string) error {
	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load api session user: %w", err)
	}

	return h.apiSessionForKnownUser(w, r, status, user, sessionID)
}

func (h *authHandler) apiSessionForKnownUser(w http.ResponseWriter, r *http.Request, status int, user *model.User, sessionID string) error {
	profile, err := h.profileService.ByUserID(r.Context(), user.ID)
	if err != nil {
		return fmt.Errorf("load api session profile: %w", err)
	}

	return h.apiSessionForKnownUserAndProfile(w, r, status, user, profile, sessionID)
}

func (h *authHandler) apiSessionForKnownUserAndProfile(w http.ResponseWriter, r *http.Request, status int, user *model.User, profile *model.Profile, sessionID string) error {
	subscription, err := h.subscriptionService.Subscription(r.Context(), user.ID)
	if err != nil {
		return fmt.Errorf("load api session subscription: %w", err)
	}

	recentAuth, err := h.authService.RecentAuthState(r.Context(), sessionID)
	if err != nil {
		return fmt.Errorf("load api recent auth state: %w", err)
	}

	writeSessionResponse(r.Context(), w, status, ctxkeys.Get(r.Context(), ctxkeys.Config), user, profile, subscription, ctxkeys.Get(r.Context(), ctxkeys.CSRFToken), recentAuth)

	return nil
}
