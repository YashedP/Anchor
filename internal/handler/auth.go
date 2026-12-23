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

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/authredirect"
	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/clientip"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/metrics"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/oidcverify"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
	"github.com/YashedP/go-boilerplate/internal/validation"
)

const (
	oauthStateCookieMaxAge  = 10 * 60
	oauthStateBytes         = 32
	oauthStateCookieVersion = "v2"
	oauthStateAAD           = "oauth_state:v2"
	forgotPasswordMinDelay  = time.Second
	forgotPasswordMaxJitter = 250 * time.Millisecond
	maxRandomByte           = 255
	oauthModeSignIn         = "sign_in"
	oauthModeConnect        = "connect"
	oauthModeRecentAuth     = "recent_auth"
	emailAuthCodeLength     = 8
	// oauthProviderTimeout bounds each outbound provider step of a callback:
	// the code exchange, and the identity lookup (ID-token verification or the
	// GitHub API calls), so a slow provider cannot hold a request open.
	oauthProviderTimeout = 10 * time.Second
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
	googleIDTokens          idTokenVerifier
	githubOAuthConfig       *oauth2.Config
	oauthStateEncryptionKey []byte
	clientIPResolver        authClientIPResolver
	authCookies             *httpcookie.AuthCookies
	logoutLimiter           unmatchedLogoutLimiter
	providerClient          *http.Client
	providerTimeout         time.Duration
}

//nolint:interfacebloat
type authAuthService interface {
	StartEmailSignIn(ctx context.Context, email string) (*identity.EmailAuthChallengeStart, error)
	StartRecentEmailAuth(ctx context.Context, userID, sessionID string) (*identity.EmailAuthChallengeStart, error)
	StartPasswordReset(ctx context.Context, email string) (*identity.EmailAuthChallengeStart, error)
	CompleteEmailSignIn(ctx context.Context, challengeID, browserSecret, code string, info identity.SessionRequestInfo) (*identity.EmailSignInCompletion, error)
	CompleteRecentEmailAuth(ctx context.Context, challengeID, browserSecret, code, userID, sessionID string) (authtoken.Token, error)
	CompletePasswordResetChallenge(ctx context.Context, challengeID, browserSecret, code string) (*identity.PasswordResetStart, error)
	ResetPassword(ctx context.Context, grantSecret, newPassword string, info identity.SessionRequestInfo) (*identity.PasswordResetCompletion, error)
	ConfirmRecentAuthPassword(ctx context.Context, userID, sessionID, password string) (authtoken.Token, error)
	AuthenticateOAuth(ctx context.Context, input identity.OAuthIdentityInput) (*model.User, error)
	StartRecentAuthOAuth(ctx context.Context, userID string, provider model.OAuthProvider) error
	CompleteRecentAuthOAuth(ctx context.Context, userID, sessionID string, input identity.OAuthIdentityInput) (authtoken.Token, error)
	ConnectOAuthIdentity(ctx context.Context, userID, sessionID string, input identity.OAuthIdentityInput) error
	DisconnectOAuthIdentity(ctx context.Context, userID string, provider model.OAuthProvider) error
	SignInMethods(ctx context.Context, userID string) (*model.SignInMethods, error)
	CreateSession(ctx context.Context, userID string, info identity.SessionRequestInfo) (*identity.SessionStart, error)
	RecentAuthStateOf(session *model.Session) *model.RecentAuthState
	Refresh(ctx context.Context, refreshToken string) (*identity.RefreshResult, error)
	RefreshTokenOwner(ctx context.Context, refreshToken string) (identity.RefreshTokenOwner, error)
	Logout(ctx context.Context, userID, sessionID, refreshToken string) (identity.LogoutResult, error)
	Login(ctx context.Context, email, password string) (*model.User, error)
}

// idTokenVerifier checks an OIDC ID token's signature, issuer, audience,
// expiry, and nonce. It is provider-neutral; Google is one configured issuer.
type idTokenVerifier interface {
	Verify(ctx context.Context, rawIDToken, expectedNonce string) (oidcverify.Claims, error)
}

type authClientIPResolver interface {
	Resolve(request *http.Request) string
}

// unmatchedLogoutLimiter limits, per client, logouts whose refresh-token
// cookie matched no session. It writes the 429 response and returns true once
// the client is over the limit.
type unmatchedLogoutLimiter interface {
	LimitUnmatchedLogout(w http.ResponseWriter, r *http.Request) bool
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
	_ authAuthService      = (*identity.Service)(nil)
	_ authClientIPResolver = (*clientip.Resolver)(nil)
	_ idTokenVerifier      = (*oidcverify.Verifier)(nil)
	_ userReader           = (*identity.Service)(nil)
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
	logoutLimiter unmatchedLogoutLimiter,
) *authHandler {
	return &authHandler{
		authService:             authService,
		userService:             userService,
		profileService:          profileService,
		subscriptionService:     subscriptionService,
		oauthStateEncryptionKey: append([]byte(nil), cfg.OAuthStateEncryptionKey...),
		clientIPResolver:        clientIPResolver,
		authCookies:             authCookies,
		logoutLimiter:           logoutLimiter,
		providerTimeout:         oauthProviderTimeout,
		providerClient:          &http.Client{Transport: telemetry.ExternalHTTPTransport(nil)},
		googleOAuthConfig: &oauth2.Config{
			ClientID:     cfg.GoogleClientID,
			ClientSecret: cfg.GoogleClientSecret,
			RedirectURL:  cfg.AppURL + "/auth/google/callback",
			Scopes:       []string{"openid", "email", "profile"},
			Endpoint:     google.Endpoint,
		},
		// Discovery and JWKS load on the first callback, never at startup.
		googleIDTokens: oidcverify.New(oidcverify.GoogleIssuer, cfg.GoogleClientID),
		githubOAuthConfig: &oauth2.Config{
			ClientID:     cfg.GitHubClientID,
			ClientSecret: cfg.GitHubClientSecret,
			RedirectURL:  cfg.AppURL + "/auth/github/callback",
			Scopes:       []string{"user:email"},
			Endpoint:     github.Endpoint,
		},
	}
}

type apiEmailChallengePathRequest struct {
	ID string `json:"id" validate:"required,uuid4"`
}

type apiEmailCodeVerifyRequest struct {
	Code string `json:"code" validate:"required"`
}

func (r apiEmailCodeVerifyRequest) Validate() error {
	return validateEmailCode(r.Code)
}

func validateEmailCode(code string) error {
	if len(code) != emailAuthCodeLength {
		return validation.Field("code", "Enter a valid email code.") //nolint:wrapcheck
	}

	for _, character := range code {
		if !strings.ContainsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", character) {
			return validation.Field("code", "Enter a valid email code.") //nolint:wrapcheck
		}
	}

	return nil
}

func normalizeEmailCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	code = strings.ReplaceAll(code, "-", "")

	return strings.ReplaceAll(code, " ", "")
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
	NewPassword     string `json:"new_password"     validate:"required,min=12"`
	ConfirmPassword string `json:"confirm_password" validate:"required,eqfield=NewPassword"`
}

func (r apiResetPasswordRequest) Validate() error {
	return validateNewPassword(r.NewPassword)
}

type oauthCallbackQueryRequest struct {
	State string `query:"state" validate:"required"`
	Code  string `query:"code"  validate:"required"`
}

type oauthProviderPathRequest struct {
	Provider string `json:"provider" validate:"required,oneof=google github"`
}

type oauthConnectStartResponse struct {
	AuthorizationURL string `json:"authorization_url"`
}

type oauthStateEnvelope struct {
	State        string         `json:"state"`
	Provider     string         `json:"provider"`
	Mode         string         `json:"mode"`
	CSRFToken    string         `json:"csrf_token,omitempty"`
	UserID       string         `json:"user_id,omitempty"`
	SessionID    string         `json:"session_id,omitempty"`
	PKCEVerifier string         `json:"pkce_verifier"`
	OIDCNonce    string         `json:"oidc_nonce,omitempty"`
	ExpiresAt    timestamp.Time `json:"expires_at"`
}

type oauthCallbackStateValidation struct {
	Callback  oauthCallbackQueryRequest
	Envelope  oauthStateEnvelope
	Provider  string
	UserID    string
	SessionID string
	CSRFToken string
	// RefreshOwner is the session that issued the browser's refresh cookie,
	// or nil when the browser sent none or it matches no unexpired session.
	RefreshOwner *identity.RefreshTokenOwner
	Now          time.Time
}

func (v oauthCallbackStateValidation) Validate() error {
	switch {
	case v.Envelope.State != v.Callback.State:
		return validation.Field("state", "OAuth state does not match callback") //nolint:wrapcheck
	case v.Envelope.Provider != v.Provider:
		return validation.Field("provider", "OAuth provider does not match state") //nolint:wrapcheck
	case v.Envelope.PKCEVerifier == "":
		return validation.Field("pkce_verifier", "OAuth PKCE verifier is missing") //nolint:wrapcheck
	case v.Provider == string(model.OAuthProviderGoogle) && v.Envelope.OIDCNonce == "":
		return validation.Field("oidc_nonce", "OAuth OIDC nonce is missing") //nolint:wrapcheck
	case v.Envelope.ExpiresAt.Before(v.Now):
		return validation.Field("expires_at", "OAuth state has expired") //nolint:wrapcheck
	}

	switch v.Envelope.Mode {
	case oauthModeSignIn:
		return nil
	case oauthModeConnect, oauthModeRecentAuth:
		return v.validateSessionBinding()
	default:
		return validation.Field("mode", "OAuth state mode is invalid") //nolint:wrapcheck
	}
}

// validateSessionBinding requires the browser finishing a connect or
// recent-auth flow to hold the session bound in the state. The access token
// can expire during the provider round trip, so either credential proves it:
// a valid access token for that session, or a refresh cookie that is that
// session's current or previous token. A credential for any other session is
// rejected even when the other credential matches, and a browser with no
// credential for the session (such as one where another person has since
// signed in) cannot finish the flow.
func (v oauthCallbackStateValidation) validateSessionBinding() error {
	accessToken := v.UserID != "" || v.SessionID != ""
	accessTokenBound := accessToken && v.UserID == v.Envelope.UserID && v.SessionID == v.Envelope.SessionID
	refreshBound := v.RefreshOwner != nil &&
		v.RefreshOwner.UserID == v.Envelope.UserID && v.RefreshOwner.SessionID == v.Envelope.SessionID

	switch {
	case v.Envelope.UserID == "" || (accessToken && v.UserID != v.Envelope.UserID):
		return validation.Field("user_id", "OAuth state user binding is invalid") //nolint:wrapcheck
	case v.Envelope.SessionID == "" || (accessToken && v.SessionID != v.Envelope.SessionID):
		return validation.Field("session_id", "OAuth state session binding is invalid") //nolint:wrapcheck
	case v.RefreshOwner != nil && !refreshBound:
		return validation.Field("refresh_token", "OAuth state session binding is invalid") //nolint:wrapcheck
	case !accessTokenBound && (!refreshBound || !v.RefreshOwner.Live):
		return validation.Field("session_id", "OAuth state requires a credential for its session") //nolint:wrapcheck
	case v.CSRFToken == "" || v.CSRFToken != v.Envelope.CSRFToken:
		return validation.Field("csrf_token", "OAuth state csrf binding is invalid") //nolint:wrapcheck
	default:
		return nil
	}
}

// GoogleAuth starts Google OAuth sign-in.
//
//	@Summary		Start Google OAuth sign-in
//	@Description	Starts a browser sign-in flow, stores an OAuth state cookie, and redirects the browser to Google. Use POST /v1/account/oauth/{provider}/connect to connect Google to an existing signed-in account.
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

	http.Redirect(w, r, authorizationURL, http.StatusTemporaryRedirect) //nolint:gosec // G710: startOAuth builds the URL from configured provider endpoints.
}

// GoogleCallback handles the OAuth callback from Google.
//
//	@Summary		Handle Google OAuth callback
//	@Description	Clears the OAuth state cookie on every outcome, including a cancel or error at the provider, then validates the state, exchanges the provider code, and redirects to the appropriate frontend handoff route. A connect or recent-auth flow completes only when the browser presents a credential for the session the flow started in: a valid access-token cookie for it, or a refresh-token cookie that is its current or previous token; a credential for any other session, or none, hands off oauth_state_invalid. Provider calls are bounded by a timeout. Failed callbacks are limited per client IP.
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
//	@Description	Starts a browser sign-in flow, stores an OAuth state cookie, and redirects the browser to GitHub. Use POST /v1/account/oauth/{provider}/connect to connect GitHub to an existing signed-in account.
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

	http.Redirect(w, r, authorizationURL, http.StatusTemporaryRedirect) //nolint:gosec // G710: startOAuth builds the URL from configured provider endpoints.
}

// GitHubCallback handles the OAuth callback from GitHub.
//
//	@Summary		Handle GitHub OAuth callback
//	@Description	Clears the OAuth state cookie on every outcome, including a cancel or error at the provider, then validates the state, exchanges the provider code, and redirects to the appropriate frontend handoff route. A connect or recent-auth flow completes only when the browser presents a credential for the session the flow started in: a valid access-token cookie for it, or a refresh-token cookie that is its current or previous token; a credential for any other session, or none, hands off oauth_state_invalid. Provider calls are bounded by a timeout. Failed callbacks are limited per client IP.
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

// generateOAuthRandomToken creates a cryptographically secure token for OAuth state or an OIDC nonce.
func generateOAuthRandomToken() string {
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

	state := generateOAuthRandomToken()
	verifier := oauth2.GenerateVerifier()
	envelope := oauthStateEnvelope{
		State:        state,
		Provider:     string(provider),
		Mode:         mode,
		CSRFToken:    ctxkeys.Get(r.Context(), ctxkeys.CSRFToken),
		UserID:       userID,
		SessionID:    sessionID,
		PKCEVerifier: verifier,
		ExpiresAt:    timestamp.Now().Add(oauthStateCookieMaxAge * time.Second),
	}
	authOptions := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}

	if provider == model.OAuthProviderGoogle {
		envelope.OIDCNonce = generateOAuthRandomToken()
		authOptions = append(authOptions, oauth2.SetAuthURLParam("nonce", envelope.OIDCNonce))
	}

	cookieValue, err := h.encodeOAuthState(envelope)
	if err != nil {
		return "", err
	}

	h.authCookies.SetOAuthState(w, cookieValue, oauthStateCookieMaxAge)

	return oauthConfig.AuthCodeURL(state, authOptions...), nil
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) oauthConfig(provider model.OAuthProvider) (*oauth2.Config, error) {
	switch provider {
	case model.OAuthProviderGoogle:
		return h.googleOAuthConfig, nil
	case model.OAuthProviderGitHub:
		return h.githubOAuthConfig, nil
	default:
		return nil, identity.ErrUnsupportedOAuthProvider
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
	fetchIdentity func(context.Context, *oauth2.Token, *http.Client, string) (identity.OAuthIdentityInput, error),
) {
	// The state is single use whatever the outcome, including a cancel or
	// error at the provider that arrives without a code.
	h.authCookies.ClearOAuthState(w)

	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	callback, envelope, ok := h.validateOAuthCallback(r, provider)
	if !ok {
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorOAuthStateInvalid), http.StatusSeeOther)

		return
	}

	providerCtx := h.withProviderClient(r.Context())

	token, err := h.exchangeOAuthCode(providerCtx, oauthConfig, callback.Code, envelope.PKCEVerifier)
	if err != nil {
		slog.WarnContext(r.Context(), "oauth token exchange failed", "error", logtext.Error(err), "provider", provider)
		countOAuthSignIn(r.Context(), envelope, provider, metrics.AuthFailed)
		http.Redirect(w, r, oauthCallbackErrorRedirectURL(cfg, envelope, authredirect.ErrorOAuthExchangeFailed), http.StatusSeeOther)

		return
	}

	identityCtx, cancel := context.WithTimeout(providerCtx, h.oauthTimeout())
	input, err := fetchIdentity(identityCtx, token, oauthConfig.Client(identityCtx, token), envelope.OIDCNonce)

	cancel()

	if err != nil {
		// An issuer that cannot be reached stops every sign-in through it, so
		// it is an error someone should look at; one caller's bad identity is
		// the outside world misbehaving.
		issuerUnreachable := errors.Is(err, oidcverify.ErrIssuerUnavailable)

		level := slog.LevelWarn
		if issuerUnreachable {
			level = slog.LevelError
		}

		slog.Log(r.Context(), level, "oauth provider identity unavailable",
			"error", logtext.Error(err),
			"provider", provider,
			"issuer_unreachable", issuerUnreachable,
		)
		countOAuthSignIn(r.Context(), envelope, provider, metrics.AuthFailed)

		if issuerUnreachable {
			decision.Record(r.Context(), decision.New(decision.AnswerReclassified, "issuer_unreachable",
				decision.Name("provider", provider)).LoggedElsewhere())
		}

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

// withProviderClient makes the oauth2 package send its requests through the
// client whose calls to the provider are traced.
//
//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) withProviderClient(ctx context.Context) context.Context {
	if h.providerClient == nil {
		return ctx
	}

	return context.WithValue(ctx, oauth2.HTTPClient, h.providerClient)
}

// oauthTimeout is the bound on each outbound provider step of a callback.
//
//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) oauthTimeout() time.Duration {
	if h.providerTimeout > 0 {
		return h.providerTimeout
	}

	return oauthProviderTimeout
}

// exchangeOAuthCode redeems the authorization code within the provider timeout.
//
//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) exchangeOAuthCode(ctx context.Context, oauthConfig *oauth2.Config, code, verifier string) (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(ctx, h.oauthTimeout())
	defer cancel()

	token, err := oauthConfig.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("exchange oauth code: %w", err)
	}

	return token, nil
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) validateOAuthCallback(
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

		if callback.Code == "" {
			decision.Record(r.Context(), decision.New(decision.CredentialRejected, "oauth_code_missing",
				decision.Name("provider", provider), decision.Name("provider_error", knownOAuthError(r.URL.Query().Get("error")))))
		}

		return callback, oauthStateEnvelope{}, false
	}

	cookieValue, ok := h.authCookies.OAuthState(r)
	if !ok {
		slog.WarnContext(r.Context(), "oauth state cookie missing", "provider", provider, "cookie_name", h.authCookies.OAuthStateCookieName())

		return callback, oauthStateEnvelope{}, false
	}

	envelope, err := h.decodeOAuthState(cookieValue)
	if err != nil {
		slog.WarnContext(r.Context(), "oauth state validation failed", "error", err, "provider", provider)

		return callback, oauthStateEnvelope{}, false
	}

	refreshOwner, ok := h.oauthRefreshOwner(r, envelope, provider)
	if !ok {
		return callback, oauthStateEnvelope{}, false
	}

	principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)

	err = api.Validate(oauthCallbackStateValidation{
		Callback:     callback,
		Envelope:     envelope,
		Provider:     provider,
		UserID:       principal.Subject,
		SessionID:    principal.SessionID,
		CSRFToken:    ctxkeys.Get(r.Context(), ctxkeys.CSRFToken),
		RefreshOwner: refreshOwner,
		Now:          time.Now(),
	})
	if err != nil {
		slog.WarnContext(r.Context(), "oauth state validation failed", "error", err, "provider", provider)

		return callback, oauthStateEnvelope{}, false
	}

	return callback, envelope, true
}

// oauthRefreshOwner resolves the session behind the browser's refresh cookie
// for flows bound to a session (connect and recent auth); sign-in needs none.
// It returns nil when there is no cookie or it matches no session, and false
// when the lookup failed, so the callback fails closed. It only reads.
//
//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) oauthRefreshOwner(r *http.Request, envelope oauthStateEnvelope, provider string) (*identity.RefreshTokenOwner, bool) {
	if envelope.Mode != oauthModeConnect && envelope.Mode != oauthModeRecentAuth {
		return nil, true
	}

	refreshToken, ok := h.authCookies.RefreshToken(r)
	if !ok {
		return nil, true
	}

	owner, err := h.authService.RefreshTokenOwner(r.Context(), refreshToken)

	switch {
	case err == nil:
		return &owner, true
	case errors.Is(err, identity.ErrRefreshTokenInvalid):
		return nil, true
	default:
		slog.ErrorContext(r.Context(), "oauth callback refresh-token lookup failed", "error", err, "provider", provider)

		return nil, false
	}
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) completeOAuthSignIn(w http.ResponseWriter, r *http.Request, input identity.OAuthIdentityInput) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	user, err := h.authService.AuthenticateOAuth(r.Context(), input)
	if err != nil {
		slog.Log(r.Context(), oauthFailureLevel(r.Context(), err), "oauth authentication failed", "error", err, "provider", input.Provider)

		outcome := metrics.AuthRefused
		if oauthErrorCode(err) == authredirect.ErrorOAuthFailed {
			outcome = metrics.AuthFailed
		}

		metrics.AuthAttempt(r.Context(), oauthMethod(string(input.Provider)), outcome)
		http.Redirect(w, r, authErrorRedirectURL(cfg, oauthErrorCode(err)), http.StatusSeeOther)

		return
	}

	if !h.startSession(w, r, user.ID, string(input.Provider)+" oauth") {
		metrics.AuthAttempt(r.Context(), oauthMethod(string(input.Provider)), metrics.AuthFailed)
		http.Redirect(w, r, authErrorRedirectURL(cfg, authredirect.ErrorOAuthSessionFailed), http.StatusSeeOther)

		return
	}

	metrics.AuthAttempt(r.Context(), oauthMethod(string(input.Provider)), metrics.AuthOK)
	http.Redirect(w, r, authSuccessRedirectURL(cfg, authredirect.ResultOAuth), http.StatusSeeOther)
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) completeOAuthConnect(w http.ResponseWriter, r *http.Request, envelope oauthStateEnvelope, input identity.OAuthIdentityInput) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	if err := h.authService.ConnectOAuthIdentity(r.Context(), envelope.UserID, envelope.SessionID, input); err != nil {
		slog.Log(r.Context(), oauthFailureLevel(r.Context(), err), "oauth connect failed", "error", err, "user_id", envelope.UserID, "provider", input.Provider)
		http.Redirect(w, r, authErrorRedirectURL(cfg, oauthErrorCode(err)), http.StatusSeeOther)

		return
	}

	http.Redirect(w, r, authSuccessRedirectURL(cfg, authredirect.ResultOAuthConnect), http.StatusSeeOther)
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) completeOAuthRecentAuth(w http.ResponseWriter, r *http.Request, envelope oauthStateEnvelope, input identity.OAuthIdentityInput) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

	accessToken, err := h.authService.CompleteRecentAuthOAuth(r.Context(), envelope.UserID, envelope.SessionID, input)
	if err != nil {
		slog.Log(r.Context(), oauthFailureLevel(r.Context(), err), "oauth recent auth failed", "error", err, "user_id", envelope.UserID, "provider", input.Provider)
		http.Redirect(w, r, recentAuthErrorRedirectURL(cfg, oauthErrorCode(err)), http.StatusSeeOther)

		return
	}

	h.authCookies.SetAccessToken(w, accessToken.Value, accessToken.ExpiresAt)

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
	case errors.Is(err, identity.ErrOAuthIdentityNotLinked):
		return authredirect.ErrorOAuthIdentityNotLinked
	case errors.Is(err, identity.ErrOAuthIdentityAlreadyLinked):
		return authredirect.ErrorOAuthIdentityAlreadyLinked
	case errors.Is(err, identity.ErrOAuthProviderAlreadyConnected):
		return authredirect.ErrorOAuthProviderConnected
	case errors.Is(err, identity.ErrRecentAuthRequired), errors.Is(err, identity.ErrSessionNotActive):
		return authredirect.ErrorRecentAuthRequired
	case errors.Is(err, identity.ErrEmailNotVerified):
		return authredirect.ErrorEmailNotVerified
	default:
		return authredirect.ErrorOAuthFailed
	}
}

// oauthFailureLevel is error for a failure of ours, warn for a refusal the
// browser is told the reason of, and info when the caller went away.
func oauthFailureLevel(ctx context.Context, err error) slog.Level {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return slog.LevelInfo
	case oauthErrorCode(err) == authredirect.ErrorOAuthFailed:
		return slog.LevelError
	default:
		return slog.LevelWarn
	}
}

// logRefusal logs why a request was refused, when answer is what the caller is
// told. Any other error is unexpected and api.WriteError logs it, once.
func logRefusal(ctx context.Context, answer error, message string, attributes ...any) {
	if _, ok := errors.AsType[*api.ProblemError](answer); ok {
		slog.WarnContext(ctx, message, attributes...)
	}
}

func oauthIdentityErrorCode(err error) authredirect.ErrorCode {
	if errors.Is(err, ErrProviderVerifiedEmailMissing) {
		return authredirect.ErrorEmailNotVerified
	}

	return authredirect.ErrorOAuthIdentityUnavailable
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) fetchGoogleIdentity(ctx context.Context, token *oauth2.Token, _ *http.Client, expectedNonce string) (identity.OAuthIdentityInput, error) {
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || strings.TrimSpace(rawIDToken) == "" {
		return identity.OAuthIdentityInput{}, ErrProviderIdentityUnavailable
	}

	claims, err := h.googleIDTokens.Verify(ctx, rawIDToken, expectedNonce)
	if err != nil {
		return identity.OAuthIdentityInput{}, fmt.Errorf("%w: verify google id token: %w", ErrProviderIdentityUnavailable, err)
	}

	if !claims.EmailVerified {
		recordEmailUnverified(ctx, model.OAuthProviderGoogle)
	}

	return oidcIdentityInput(model.OAuthProviderGoogle, claims)
}

// oidcIdentityInput maps verified ID-token claims to the service's identity
// input. An unverified email is dropped so only the subject reaches policy.
func oidcIdentityInput(provider model.OAuthProvider, claims oidcverify.Claims) (identity.OAuthIdentityInput, error) {
	normalizedEmail := ""

	if claims.EmailVerified {
		normalizedEmail = strings.TrimSpace(strings.ToLower(claims.Email))
		if err := validateProviderEmail(normalizedEmail); err != nil {
			return identity.OAuthIdentityInput{}, err
		}
	}

	return identity.OAuthIdentityInput{
		Provider:              provider,
		ProviderSubject:       claims.Subject,
		ProviderEmail:         normalizedEmail,
		ProviderEmailVerified: claims.EmailVerified,
	}, nil
}

//nolint:funcorder // OAuth helpers stay beside provider callbacks so the state flow is readable.
func (h *authHandler) fetchGitHubIdentity(ctx context.Context, _ *oauth2.Token, client *http.Client, _ string) (identity.OAuthIdentityInput, error) {
	subject, err := fetchGitHubSubject(ctx, client)
	if err != nil {
		return identity.OAuthIdentityInput{}, err
	}

	email, err := fetchGitHubPrimaryEmail(ctx, client)
	if err != nil {
		if errors.Is(err, ErrProviderVerifiedEmailMissing) {
			recordEmailUnverified(ctx, model.OAuthProviderGitHub)

			return identity.OAuthIdentityInput{
				Provider:        model.OAuthProviderGitHub,
				ProviderSubject: subject,
			}, nil
		}

		return identity.OAuthIdentityInput{}, err
	}

	return identity.OAuthIdentityInput{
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
			slog.WarnContext(ctx, "failed to close github user response body", "error", closeErr)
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
			slog.WarnContext(ctx, "failed to close email response body", "error", closeErr)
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
//	@Description	Returns password, email-code, and connected OAuth sign-in methods for the authenticated account.
//	@Tags			account
//	@Produce		json
//	@Security		SessionCookie
//	@Success		200	{object}	model.SignInMethods
//	@Failure		401	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/sign-in-methods [get]
func (h *authHandler) APISignInMethods(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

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
//	@Description	Refreshes the current browser session's recent-auth window after verifying the current account password and reissues the access-token cookie with a current auth_time.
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
//	@Router			/v1/auth/recent/password [post]
func (h *authHandler) APIConfirmRecentAuthPassword(w http.ResponseWriter, r *http.Request) error {
	var body apiRecentAuthPasswordRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	accessToken, err := h.authService.ConfirmRecentAuthPassword(r.Context(), userID, sessionID, body.Password)
	if err != nil {
		return h.recentAuthError(r.Context(), w, err)
	}

	h.authCookies.SetAccessToken(w, accessToken.Value, accessToken.ExpiresAt)
	api.WriteNoContent(w)

	return nil
}

// APIStartRecentEmailChallenge sends a browser-bound code for recent-auth confirmation.
//
//	@Summary		Start recent-auth email challenge
//	@Description	Sends a code to the current account email and binds it to this browser and session.
//	@Tags			auth
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Success		202	{object}	model.EmailChallengeResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/auth/recent/email-challenges [post]
func (h *authHandler) APIStartRecentEmailChallenge(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	start, err := h.authService.StartRecentEmailAuth(r.Context(), userID, sessionID)
	if err != nil {
		return h.recentAuthError(r.Context(), w, err)
	}

	h.authCookies.SetRecentEmailChallenge(w, start.BrowserSecret, start.ExpiresAt.Time)
	api.WriteJSON(r.Context(), w, http.StatusAccepted, model.EmailChallengeResponse{
		Status:      "accepted",
		ChallengeID: start.ChallengeID,
		ExpiresAt:   start.ExpiresAt,
	})

	return nil
}

// APIVerifyRecentEmailChallenge verifies a browser- and session-bound recent-auth code.
//
//	@Summary	Verify recent-auth email challenge
//	@Tags		auth
//	@Accept		json
//	@Security	SessionCookie && CSRFToken
//	@Param		id		path	string						true	"Email challenge ID"
//	@Param		request	body	apiEmailCodeVerifyRequest	true	"Recent-auth email code"
//	@Success	204
//	@Failure	401	{object}	api.Problem
//	@Failure	403	{object}	api.Problem
//	@Failure	422	{object}	api.Problem
//	@Failure	429	{object}	api.Problem
//	@Router		/v1/auth/recent/email-challenges/{id}/verify [post]
func (h *authHandler) APIVerifyRecentEmailChallenge(w http.ResponseWriter, r *http.Request) error {
	path := apiEmailChallengePathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	var body apiEmailCodeVerifyRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Code = normalizeEmailCode(body.Code)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	secret, ok := h.authCookies.RecentEmailChallengeSecret(r)
	if !ok {
		recordChallengeCookieMissing(r.Context(), path.ID, model.EmailAuthChallengePurposeRecentAuth)
		h.authCookies.ClearRecentEmailChallenge(w)

		return invalidEmailCodeError()
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	accessToken, err := h.authService.CompleteRecentEmailAuth(r.Context(), path.ID, secret, body.Code, userID, sessionID)
	if err != nil {
		if errors.Is(err, identity.ErrEmailAuthChallengeInvalid) {
			h.authCookies.ClearRecentEmailChallenge(w)
		}

		if errors.Is(err, identity.ErrEmailAuthCodeInvalid) || errors.Is(err, identity.ErrEmailAuthChallengeInvalid) {
			return invalidEmailCodeError()
		}

		return fmt.Errorf("verify recent email challenge: %w", err)
	}

	h.authCookies.ClearRecentEmailChallenge(w)
	h.authCookies.SetAccessToken(w, accessToken.Value, accessToken.ExpiresAt)
	api.WriteNoContent(w)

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
//	@Router			/v1/auth/recent/oauth/{provider} [post]
func (h *authHandler) APIStartRecentAuthOAuth(w http.ResponseWriter, r *http.Request) error {
	path := oauthProviderPathRequest{Provider: r.PathValue("provider")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	provider := model.OAuthProvider(path.Provider)

	if err := h.authService.StartRecentAuthOAuth(r.Context(), userID, provider); err != nil {
		return h.recentAuthError(r.Context(), w, err)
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
//	@Router			/v1/account/oauth/{provider}/connect [post]
func (h *authHandler) APIStartOAuthConnect(w http.ResponseWriter, r *http.Request) error {
	path := oauthProviderPathRequest{Provider: r.PathValue("provider")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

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
//	@Router			/v1/account/oauth/{provider} [delete]
func (h *authHandler) APIDisconnectOAuth(w http.ResponseWriter, r *http.Request) error {
	path := oauthProviderPathRequest{Provider: r.PathValue("provider")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	if err := h.authService.DisconnectOAuthIdentity(r.Context(), userID, model.OAuthProvider(path.Provider)); err != nil {
		return mapAuthMethodMutationError(err)
	}

	api.WriteNoContent(w)

	return nil
}

// APIStartEmailChallenge sends a browser-bound code for sign-in or sign-up.
//
//	@Summary		Start email sign-in challenge
//	@Description	Sends a code to an email address without revealing whether an account exists.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiEmailRequest	true	"Email challenge request"
//	@Security		CSRFToken
//	@Success		202	{object}	model.EmailChallengeResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/auth/email-challenges [post]
func (h *authHandler) APIStartEmailChallenge(w http.ResponseWriter, r *http.Request) error {
	var body apiEmailRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Email = strings.TrimSpace(strings.ToLower(body.Email))
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	start, err := h.authService.StartEmailSignIn(r.Context(), body.Email)
	if err != nil {
		return fmt.Errorf("start email challenge: %w", err)
	}

	h.authCookies.SetEmailSignInChallenge(w, start.BrowserSecret, start.ExpiresAt.Time)
	api.WriteJSON(r.Context(), w, http.StatusAccepted, model.EmailChallengeResponse{
		Status:      "accepted",
		ChallengeID: start.ChallengeID,
		ExpiresAt:   start.ExpiresAt,
	})

	return nil
}

// APIVerifyEmailChallenge verifies a browser-bound sign-in code.
//
//	@Summary		Verify email sign-in challenge
//	@Description	Consumes the code and browser proof, provisions an unknown account if necessary, creates a session, and sets the access-token and refresh-token cookies.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			id		path	string						true	"Email challenge ID"
//	@Param			request	body	apiEmailCodeVerifyRequest	true	"Sign-in email code"
//	@Security		CSRFToken
//	@Success		200	{object}	model.SessionResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/auth/email-challenges/{id}/verify [post]
func (h *authHandler) APIVerifyEmailChallenge(w http.ResponseWriter, r *http.Request) error {
	path := apiEmailChallengePathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	var body apiEmailCodeVerifyRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Code = normalizeEmailCode(body.Code)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	secret, ok := h.authCookies.EmailSignInChallengeSecret(r)
	if !ok {
		recordChallengeCookieMissing(r.Context(), path.ID, model.EmailAuthChallengePurposeSignIn)
		metrics.AuthAttempt(r.Context(), metrics.AuthEmailCode, metrics.AuthRefused)
		h.authCookies.ClearEmailSignInChallenge(w)

		return invalidEmailCodeError()
	}

	completion, err := h.authService.CompleteEmailSignIn(r.Context(), path.ID, secret, body.Code, h.sessionRequestInfo(r))
	if err != nil {
		if errors.Is(err, identity.ErrEmailAuthChallengeInvalid) {
			h.authCookies.ClearEmailSignInChallenge(w)
		}

		if errors.Is(err, identity.ErrEmailAuthCodeInvalid) || errors.Is(err, identity.ErrEmailAuthChallengeInvalid) {
			metrics.AuthAttempt(r.Context(), metrics.AuthEmailCode, metrics.AuthRefused)

			return invalidEmailCodeError()
		}

		metrics.AuthAttempt(r.Context(), metrics.AuthEmailCode, metrics.AuthFailed)

		return fmt.Errorf("verify email challenge: %w", err)
	}

	metrics.AuthAttempt(r.Context(), metrics.AuthEmailCode, metrics.AuthOK)
	h.authCookies.ClearEmailSignInChallenge(w)
	h.setSessionCookies(w, completion.SessionStart)

	return h.apiSessionForKnownUser(w, r, http.StatusOK, completion.User, completion.SessionStart.Session)
}

// APIPasswordAuth signs in with email and password.
//
//	@Summary		Password login
//	@Description	Authenticates a verified user with password credentials, creates a session, and sets the access-token and refresh-token cookies.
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
//	@Router			/v1/auth/password [post]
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
		answer := mapPasswordLoginError(err)
		logRefusal(r.Context(), answer, "api password login failed", "error", err, "email", body.Email)
		metrics.AuthAttempt(r.Context(), metrics.AuthPassword, refusedOrFailed(answer))

		return answer
	}

	sessionStart, err := h.authService.CreateSession(r.Context(), user.ID, h.sessionRequestInfo(r))
	if err != nil {
		metrics.AuthAttempt(r.Context(), metrics.AuthPassword, metrics.AuthFailed)

		return fmt.Errorf("create password login session: %w", err)
	}

	metrics.AuthAttempt(r.Context(), metrics.AuthPassword, metrics.AuthOK)

	slog.InfoContext(r.Context(), "user authenticated via password", "user_id", user.ID, "session_id", sessionStart.Session.ID)

	h.setSessionCookies(w, sessionStart)

	return h.apiSessionForKnownUser(w, r, http.StatusOK, user, sessionStart.Session)
}

func invalidEmailCodeError() error {
	return api.Error( //nolint:wrapcheck
		http.StatusUnauthorized,
		"invalid_email_code",
		"Invalid email code",
		"The email code or challenge is invalid or expired.",
	)
}

func mapPasswordLoginError(err error) error {
	switch {
	case errors.Is(err, identity.ErrInvalidCredentials),
		errors.Is(err, identity.ErrEmailNotVerified),
		errors.Is(err, identity.ErrPasswordlessAccount):
		return api.Error(http.StatusUnauthorized, "invalid_credentials", "Invalid credentials", "Email or password is incorrect.") //nolint:wrapcheck
	default:
		return fmt.Errorf("password login: %w", err)
	}
}

func mapRecentAuthError(err error) error {
	switch {
	case errors.Is(err, identity.ErrInvalidCredentials):
		return api.Error(http.StatusUnauthorized, "invalid_credentials", "Invalid credentials", "Password is incorrect.") //nolint:wrapcheck
	case errors.Is(err, identity.ErrPasswordlessAccount):
		return api.Error(http.StatusUnprocessableEntity, "password_auth_unavailable", "Password auth unavailable", "This account does not have a password sign-in method.") //nolint:wrapcheck
	case errors.Is(err, identity.ErrOAuthIdentityNotLinked):
		return api.Error(http.StatusUnprocessableEntity, "oauth_identity_not_linked", "OAuth identity not linked", "This provider is not connected to the current account.") //nolint:wrapcheck
	case errors.Is(err, identity.ErrUnsupportedOAuthProvider):
		return api.Error(http.StatusUnprocessableEntity, "unsupported_oauth_provider", "Unsupported OAuth provider", "This OAuth provider is not supported.") //nolint:wrapcheck
	case errors.Is(err, identity.ErrRecentAuthRequired):
		return api.Unauthorized() //nolint:wrapcheck
	default:
		return fmt.Errorf("recent auth: %w", err)
	}
}

func mapAuthMethodMutationError(err error) error {
	switch {
	case errors.Is(err, identity.ErrRecentAuthRequired):
		return api.Error(http.StatusForbidden, "recent_auth_required", "Recent authentication required", "Sign in again before changing sign-in methods.") //nolint:wrapcheck
	case errors.Is(err, identity.ErrOAuthIdentityAlreadyLinked):
		return api.Error(http.StatusUnprocessableEntity, "oauth_identity_already_linked", "OAuth identity already linked", "This provider account is already connected to another user.") //nolint:wrapcheck
	case errors.Is(err, identity.ErrOAuthProviderAlreadyConnected):
		return api.Error(http.StatusUnprocessableEntity, "oauth_provider_already_connected", "OAuth provider already connected", "This account already has an identity for that provider.") //nolint:wrapcheck
	default:
		return fmt.Errorf("auth method mutation: %w", err)
	}
}

// APILogout ends the current browser session.
//
//	@Summary		Logout
//	@Description	Ends the browser session identified by either credential the browser holds: a valid access-token cookie, or a refresh-token cookie that is the session's current token or any token it has superseded, so logout works after the access token has expired and after another party rotated the session. Always clears both auth cookies and any OAuth state cookie left by an abandoned provider flow. Returns 204, also when no session matched. A request whose refresh-token cookie matched no session and that ended no session counts toward a per-IP limit; past it, such a request receives 429 rate_limited with Retry-After instead of 204, still clearing both auth cookies. A logout that ends a session is never limited. Other services may accept a remaining access token until it expires.
//	@Tags			auth
//	@Produce		json
//	@Security		CSRFToken
//	@Success		204
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/auth/logout [post]
func (h *authHandler) APILogout(w http.ResponseWriter, r *http.Request) error {
	principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)
	refreshToken, _ := h.authCookies.RefreshToken(r)

	userID, sessionID := "", ""
	if principal.HasSession() {
		userID, sessionID = principal.Subject, principal.SessionID
	}

	result, err := h.authService.Logout(r.Context(), userID, sessionID, refreshToken)
	if err != nil {
		return fmt.Errorf("logout: %w", err)
	}

	if result.RefreshTokenUnmatched {
		decision.Record(r.Context(), decision.New(decision.TreatedAsEmpty, "logout_matched_no_session"))
	}

	h.authCookies.ClearAuthTokens(w)
	h.authCookies.ClearOAuthState(w)
	setNoStore(w)

	if result.RefreshTokenUnmatched && h.logoutLimiter.LimitUnmatchedLogout(w, r) {
		return nil
	}

	api.WriteNoContent(w)

	return nil
}

// APIRefresh exchanges the refresh-token cookie for new session cookies.
//
//	@Summary		Refresh session tokens
//	@Description	Reads only the HttpOnly refresh-token cookie. Returns 204 and sets a new access-token cookie in every success case. A current refresh token rotates and a new refresh-token cookie is also set. A superseded refresh token presented within 30 seconds of its grace timestamp (when it was superseded, or when a lost-response recovery consumed it) sets only the access-token cookie and leaves the refresh-token cookie untouched; concurrent requests from one browser take this path. The immediately preceding refresh token, presented more than 30 seconds and at most the recovery window (the access-token lifetime plus 60 seconds) after it was superseded, while its replacement has never been presented, means the rotating response was lost: the session rotates again, both cookies are set, and the presented token is consumed so it can never recover again. Any other superseded refresh token is reuse: the session ends. A session that has superseded its maximum number of refresh tokens also ends. Reuse, an unknown token, an expired or ended session, or the per-session limit returns 401 invalid_refresh_token and clears both auth cookies; a request without a refresh-token cookie returns 401 invalid_refresh_token and sets no cookies. Only requests that present an invalid refresh token count toward the per-IP failure limit; past it they receive 429 rate_limited with Retry-After instead of 401, still clearing both auth cookies, and a valid refresh token is never limited.
//	@Tags			auth
//	@Produce		json
//	@Security		CSRFToken
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/auth/refresh [post]
func (h *authHandler) APIRefresh(w http.ResponseWriter, r *http.Request) error {
	setNoStore(w)

	refreshToken, ok := h.authCookies.RefreshToken(r)
	if !ok {
		decision.Record(r.Context(), decision.New(decision.CredentialRejected, "refresh_cookie_missing"))

		return invalidRefreshTokenError()
	}

	result, err := h.authService.Refresh(r.Context(), refreshToken)
	if err != nil {
		if errors.Is(err, identity.ErrRefreshTokenInvalid) {
			metrics.AuthAttempt(r.Context(), metrics.AuthRefresh, metrics.AuthRefused)
			h.authCookies.ClearAuthTokens(w)

			return invalidRefreshTokenError()
		}

		metrics.AuthAttempt(r.Context(), metrics.AuthRefresh, metrics.AuthFailed)

		return fmt.Errorf("refresh session tokens: %w", err)
	}

	metrics.AuthAttempt(r.Context(), metrics.AuthRefresh, metrics.AuthOK)

	h.authCookies.SetAccessToken(w, result.AccessToken.Value, result.AccessToken.ExpiresAt)

	if result.RefreshToken != "" {
		h.authCookies.SetRefreshToken(w, result.RefreshToken, result.Session.ExpiresAt.Time)
	}

	api.WriteNoContent(w)

	return nil
}

// APIStartPasswordResetChallenge sends a browser-bound password reset code.
//
//	@Summary		Start password reset email challenge
//	@Description	Sends a browser-bound password reset code without revealing whether the account exists.
//	@Tags			auth
//	@Produce		json
//	@Param			request	body	apiEmailRequest	true	"Password reset challenge request"
//	@Security		CSRFToken
//	@Success		202	{object}	model.EmailChallengeResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		429	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/auth/password-reset/email-challenges [post]
func (h *authHandler) APIStartPasswordResetChallenge(w http.ResponseWriter, r *http.Request) error {
	var body apiEmailRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Email = strings.TrimSpace(strings.ToLower(body.Email))
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	startedAt := time.Now()
	defer paceForgotPasswordResponse(r.Context(), startedAt)

	start, err := h.authService.StartPasswordReset(r.Context(), body.Email)
	if err != nil && !errors.Is(err, identity.ErrForgotPasswordDelivery) {
		return fmt.Errorf("start password reset challenge: %w", err)
	}

	if err != nil {
		slog.WarnContext(r.Context(), "password reset code delivery failed", "email_challenge_id", start.ChallengeID, "error", logtext.Error(err))
		decision.Record(r.Context(), decision.New(decision.FollowupSkipped, "reset_code_not_delivered",
			decision.ID("challenge_id", start.ChallengeID)).LoggedElsewhere())
	}

	h.authCookies.SetPasswordResetChallenge(w, start.BrowserSecret, start.ExpiresAt.Time)
	api.WriteJSON(r.Context(), w, http.StatusAccepted, model.EmailChallengeResponse{
		Status:      "accepted",
		ChallengeID: start.ChallengeID,
		ExpiresAt:   start.ExpiresAt,
	})

	return nil
}

// APIVerifyPasswordResetChallenge verifies a browser-bound password reset code.
//
//	@Summary	Verify password reset email challenge
//	@Tags		auth
//	@Accept		json
//	@Param		id		path	string						true	"Email challenge ID"
//	@Param		request	body	apiEmailCodeVerifyRequest	true	"Password reset email code"
//	@Security	CSRFToken
//	@Success	204
//	@Failure	401	{object}	api.Problem
//	@Failure	422	{object}	api.Problem
//	@Failure	429	{object}	api.Problem
//	@Failure	500	{object}	api.Problem
//	@Router		/v1/auth/password-reset/email-challenges/{id}/verify [post]
func (h *authHandler) APIVerifyPasswordResetChallenge(w http.ResponseWriter, r *http.Request) error {
	path := apiEmailChallengePathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	var body apiEmailCodeVerifyRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Code = normalizeEmailCode(body.Code)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	secret, ok := h.authCookies.PasswordResetChallengeSecret(r)
	if !ok {
		recordChallengeCookieMissing(r.Context(), path.ID, model.EmailAuthChallengePurposePasswordReset)
		h.authCookies.ClearPasswordResetChallenge(w)

		return invalidEmailCodeError()
	}

	start, err := h.authService.CompletePasswordResetChallenge(r.Context(), path.ID, secret, body.Code)
	if err != nil {
		if errors.Is(err, identity.ErrEmailAuthChallengeInvalid) {
			h.authCookies.ClearPasswordResetChallenge(w)
		}

		if errors.Is(err, identity.ErrEmailAuthCodeInvalid) || errors.Is(err, identity.ErrEmailAuthChallengeInvalid) {
			return invalidEmailCodeError()
		}

		return fmt.Errorf("verify password reset challenge: %w", err)
	}

	h.authCookies.ClearPasswordResetChallenge(w)
	h.authCookies.SetPasswordReset(w, start.GrantSecret, start.ExpiresAt.Time)
	api.WriteNoContent(w)

	return nil
}

// waitConstantTimeAnswer is the deliberate delay that keeps an answer's time from
// telling whether the account exists.
const waitConstantTimeAnswer telemetry.WaitReason = "constant_time_answer"

func paceForgotPasswordResponse(ctx context.Context, startedAt time.Time) {
	var (
		randomByte [1]byte
		jitter     time.Duration
	)

	if _, err := rand.Read(randomByte[:]); err == nil {
		jitter = time.Duration(randomByte[0]) * forgotPasswordMaxJitter / maxRandomByte
	}

	wait := forgotPasswordMinDelay + jitter - time.Since(startedAt)
	if wait <= 0 {
		return
	}

	pause := telemetry.StartWait(ctx, waitConstantTimeAnswer)
	defer func() { pause.End(ctx.Err() != nil) }()

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// APIResetPassword completes password recovery.
//
//	@Summary		Reset password
//	@Description	Replaces the password using the HttpOnly reset-grant cookie, ends every existing session, creates a new session, and sets the access-token and refresh-token cookies.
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
//	@Router			/v1/auth/reset-password [post]
func (h *authHandler) APIResetPassword(w http.ResponseWriter, r *http.Request) error {
	grantSecret, ok := h.authCookies.PasswordResetSecret(r)
	if !ok {
		decision.Record(r.Context(), decision.New(decision.CredentialRejected, "reset_grant_missing"))

		return api.Unauthorized() //nolint:wrapcheck
	}

	var body apiResetPasswordRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	completion, err := h.authService.ResetPassword(r.Context(), grantSecret, body.NewPassword, h.sessionRequestInfo(r))
	if err != nil {
		if errors.Is(err, identity.ErrInvalidVerifyToken) {
			return api.Unauthorized() //nolint:wrapcheck
		}

		return fmt.Errorf("reset password: %w", err)
	}

	h.setSessionCookies(w, completion.SessionStart)
	h.authCookies.ClearPasswordReset(w)

	return h.apiSessionForUser(w, r, http.StatusOK, completion.UserID, completion.SessionStart.Session)
}

// recentAuthError maps recent-auth failures. A session row that is gone
// behind a still-valid access token is unauthenticated: clear its cookies.
func (h *authHandler) recentAuthError(ctx context.Context, w http.ResponseWriter, err error) error {
	if errors.Is(err, identity.ErrSessionNotActive) {
		decision.Record(ctx, decision.New(decision.SessionEnded, "session_row_gone"))
		h.authCookies.ClearAuthTokens(w)

		return api.Unauthorized() //nolint:wrapcheck
	}

	return mapRecentAuthError(err)
}

func invalidRefreshTokenError() error {
	return api.Error( //nolint:wrapcheck
		http.StatusUnauthorized,
		"invalid_refresh_token",
		"Session expired",
		"The refresh token is missing, invalid, or expired. Sign in again.",
	)
}

func setNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Pragma", "no-cache")
}

func (h *authHandler) startSession(w http.ResponseWriter, r *http.Request, userID string, source string) bool {
	sessionStart, err := h.authService.CreateSession(r.Context(), userID, h.sessionRequestInfo(r))
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to create session", "error", err, "user_id", userID, "source", source)

		return false
	}

	h.setSessionCookies(w, sessionStart)

	return true
}

// setSessionCookies stores a new session's access and refresh tokens. The
// access cookie expires with its token; the refresh cookie with the session.
// Every sign-in also clears any OAuth state an earlier, abandoned flow left in
// this browser, so it cannot be finished under the new session.
func (h *authHandler) setSessionCookies(w http.ResponseWriter, start *identity.SessionStart) {
	h.authCookies.SetAccessToken(w, start.AccessToken.Value, start.AccessToken.ExpiresAt)
	h.authCookies.SetRefreshToken(w, start.RefreshToken, start.Session.ExpiresAt.Time)
	h.authCookies.ClearOAuthState(w)
}

func (h *authHandler) sessionRequestInfo(r *http.Request) identity.SessionRequestInfo {
	info := identity.SessionRequestInfo{UserAgent: r.UserAgent()}
	info.IPAddress = h.clientIPResolver.Resolve(r)

	return info
}

func (h *authHandler) apiSessionForUser(w http.ResponseWriter, r *http.Request, status int, userID string, session *model.Session) error {
	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load api session user: %w", err)
	}

	return h.apiSessionForKnownUser(w, r, status, user, session)
}

func (h *authHandler) apiSessionForKnownUser(w http.ResponseWriter, r *http.Request, status int, user *model.User, session *model.Session) error {
	profile, err := h.profileService.ByUserID(r.Context(), user.ID)
	if err != nil {
		return fmt.Errorf("load api session profile: %w", err)
	}

	subscription, err := h.subscriptionService.Subscription(r.Context(), user.ID)
	if err != nil {
		return fmt.Errorf("load api session subscription: %w", err)
	}

	writeSessionResponse(r.Context(), w, status, ctxkeys.Get(r.Context(), ctxkeys.Config), sessionResponseState{
		user:         user,
		profile:      profile,
		subscription: subscription,
		csrfToken:    ctxkeys.Get(r.Context(), ctxkeys.CSRFToken),
		recentAuth:   h.authService.RecentAuthStateOf(session),
	})

	return nil
}
