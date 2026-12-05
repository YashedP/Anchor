package httpcookie

import (
	"net/http"
	"time"

	"github.com/YashedP/go-boilerplate/internal/config"
)

const (
	accessTokenCookieName  = "access_token"
	refreshTokenCookieName = "refresh_token"
	// legacySessionCookieName is the opaque-session cookie from before signed
	// access tokens. It is never accepted; AuthMiddleware clears it when seen.
	legacySessionCookieName          = "session_id"
	emailSignInChallengeCookieName   = "email_sign_in_challenge_secret"
	recentEmailChallengeCookieName   = "recent_auth_email_challenge_secret"
	passwordResetChallengeCookieName = "password_reset_email_challenge_secret"
	emailChangeChallengeCookieName   = "email_change_challenge_secret"
	passwordResetCookieName          = "password_reset_grant"
	csrfCookieName                   = "csrf_token"
	oauthStateCookieName             = "oauth_state"
)

type AuthCookies struct {
	secure bool
	prefix string
}

func NewAuthCookies(cfg *config.Config) *AuthCookies {
	prefix := ""
	if cfg.IsProduction() {
		prefix = "__Host-"
	}

	return &AuthCookies{
		secure: cfg.IsProduction(),
		prefix: prefix,
	}
}

func (c *AuthCookies) AccessTokenCookieName() string {
	return c.cookieName(accessTokenCookieName)
}

func (c *AuthCookies) RefreshTokenCookieName() string {
	return c.cookieName(refreshTokenCookieName)
}

func (c *AuthCookies) LegacySessionCookieName() string {
	return c.cookieName(legacySessionCookieName)
}

func (c *AuthCookies) CSRFCookieName() string {
	return c.cookieName(csrfCookieName)
}

func (c *AuthCookies) EmailSignInChallengeCookieName() string {
	return c.cookieName(emailSignInChallengeCookieName)
}

func (c *AuthCookies) RecentEmailChallengeCookieName() string {
	return c.cookieName(recentEmailChallengeCookieName)
}

func (c *AuthCookies) PasswordResetChallengeCookieName() string {
	return c.cookieName(passwordResetChallengeCookieName)
}

func (c *AuthCookies) EmailChangeChallengeCookieName() string {
	return c.cookieName(emailChangeChallengeCookieName)
}

func (c *AuthCookies) PasswordResetCookieName() string {
	return c.cookieName(passwordResetCookieName)
}

func (c *AuthCookies) OAuthStateCookieName() string {
	return c.cookieName(oauthStateCookieName)
}

func (c *AuthCookies) AccessToken(r *http.Request) (string, bool) {
	return cookieValue(r, c.AccessTokenCookieName())
}

func (c *AuthCookies) RefreshToken(r *http.Request) (string, bool) {
	return cookieValue(r, c.RefreshTokenCookieName())
}

// HasLegacySession reports whether the request still carries a pre-JWT
// session cookie, empty or not, so it can be cleared.
func (c *AuthCookies) HasLegacySession(r *http.Request) bool {
	_, err := r.Cookie(c.LegacySessionCookieName())

	return err == nil
}

func (c *AuthCookies) CSRFToken(r *http.Request) (string, bool) {
	return cookieValue(r, c.CSRFCookieName())
}

func (c *AuthCookies) EmailSignInChallengeSecret(r *http.Request) (string, bool) {
	return cookieValue(r, c.EmailSignInChallengeCookieName())
}

func (c *AuthCookies) RecentEmailChallengeSecret(r *http.Request) (string, bool) {
	return cookieValue(r, c.RecentEmailChallengeCookieName())
}

func (c *AuthCookies) PasswordResetChallengeSecret(r *http.Request) (string, bool) {
	return cookieValue(r, c.PasswordResetChallengeCookieName())
}

func (c *AuthCookies) EmailChangeChallengeSecret(r *http.Request) (string, bool) {
	return cookieValue(r, c.EmailChangeChallengeCookieName())
}

func (c *AuthCookies) PasswordResetSecret(r *http.Request) (string, bool) {
	return cookieValue(r, c.PasswordResetCookieName())
}

func (c *AuthCookies) OAuthState(r *http.Request) (string, bool) {
	return cookieValue(r, c.OAuthStateCookieName())
}

// SetAccessToken stores a signed access token until the token itself expires.
func (c *AuthCookies) SetAccessToken(w http.ResponseWriter, token string, expiry time.Time) {
	c.setExpiringSecret(w, c.AccessTokenCookieName(), token, expiry)
}

// SetRefreshToken stores the opaque refresh token until the session expires.
func (c *AuthCookies) SetRefreshToken(w http.ResponseWriter, token string, expiry time.Time) {
	c.setExpiringSecret(w, c.RefreshTokenCookieName(), token, expiry)
}

// ClearAuthTokens removes both the access-token and refresh-token cookies.
func (c *AuthCookies) ClearAuthTokens(w http.ResponseWriter) {
	c.clear(w, c.AccessTokenCookieName())
	c.clear(w, c.RefreshTokenCookieName())
}

func (c *AuthCookies) ClearLegacySession(w http.ResponseWriter) {
	c.clear(w, c.LegacySessionCookieName())
}

func (c *AuthCookies) SetCSRF(w http.ResponseWriter, token string, maxAge int) {
	cookie := c.authCookie(c.CSRFCookieName(), token)
	cookie.MaxAge = maxAge
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) SetEmailSignInChallenge(w http.ResponseWriter, secret string, expiry time.Time) {
	c.setExpiringSecret(w, c.EmailSignInChallengeCookieName(), secret, expiry)
}

func (c *AuthCookies) ClearEmailSignInChallenge(w http.ResponseWriter) {
	c.clear(w, c.EmailSignInChallengeCookieName())
}

func (c *AuthCookies) SetRecentEmailChallenge(w http.ResponseWriter, secret string, expiry time.Time) {
	c.setExpiringSecret(w, c.RecentEmailChallengeCookieName(), secret, expiry)
}

func (c *AuthCookies) ClearRecentEmailChallenge(w http.ResponseWriter) {
	c.clear(w, c.RecentEmailChallengeCookieName())
}

func (c *AuthCookies) SetPasswordResetChallenge(w http.ResponseWriter, secret string, expiry time.Time) {
	c.setExpiringSecret(w, c.PasswordResetChallengeCookieName(), secret, expiry)
}

func (c *AuthCookies) ClearPasswordResetChallenge(w http.ResponseWriter) {
	c.clear(w, c.PasswordResetChallengeCookieName())
}

func (c *AuthCookies) SetEmailChangeChallenge(w http.ResponseWriter, secret string, expiry time.Time) {
	c.setExpiringSecret(w, c.EmailChangeChallengeCookieName(), secret, expiry)
}

func (c *AuthCookies) ClearEmailChangeChallenge(w http.ResponseWriter) {
	c.clear(w, c.EmailChangeChallengeCookieName())
}

func (c *AuthCookies) SetPasswordReset(w http.ResponseWriter, secret string, expiry time.Time) {
	cookie := c.authCookie(c.PasswordResetCookieName(), secret)
	cookie.Expires = expiry
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) ClearPasswordReset(w http.ResponseWriter) {
	cookie := c.authCookie(c.PasswordResetCookieName(), "")
	cookie.Expires = time.Unix(0, 0)
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) SetOAuthState(w http.ResponseWriter, value string, maxAge int) {
	cookie := c.authCookie(c.OAuthStateCookieName(), value)
	cookie.MaxAge = maxAge
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) ClearOAuthState(w http.ResponseWriter) {
	cookie := c.authCookie(c.OAuthStateCookieName(), "")
	cookie.Expires = time.Unix(0, 0)
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) authCookie(name, value string) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   c.secure,
		SameSite: http.SameSiteLaxMode,
	}
}

func (c *AuthCookies) cookieName(name string) string {
	return c.prefix + name
}

func (c *AuthCookies) setExpiringSecret(w http.ResponseWriter, name, value string, expiry time.Time) {
	cookie := c.authCookie(name, value)
	cookie.Expires = expiry
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) clear(w http.ResponseWriter, name string) {
	cookie := c.authCookie(name, "")
	cookie.Expires = time.Unix(0, 0)
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
}

func cookieValue(r *http.Request, name string) (string, bool) {
	cookie, err := r.Cookie(name)
	if err != nil || cookie.Value == "" {
		return "", false
	}

	return cookie.Value, true
}
