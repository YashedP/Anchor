package httpcookie

import (
	"net/http"
	"time"

	"github.com/YashedP/go-boilerplate/internal/config"
)

const (
	sessionCookieName       = "session_id"
	loginAttemptCookieName  = "login_attempt_secret"
	passwordResetCookieName = "password_reset_grant"
	csrfCookieName          = "csrf_token"
	oauthStateCookieName    = "oauth_state"
)

type AuthCookies struct {
	secure bool
	prefix string
}

func NewAuthCookies(cfg *config.Config) *AuthCookies {
	prefix := cfg.CookiePrefix
	if cfg.IsProduction() {
		prefix = "__Host-" + prefix
	}

	return &AuthCookies{
		secure: cfg.IsProduction(),
		prefix: prefix,
	}
}

func (c *AuthCookies) SessionCookieName() string {
	return c.cookieName(sessionCookieName)
}

func (c *AuthCookies) CSRFCookieName() string {
	return c.cookieName(csrfCookieName)
}

func (c *AuthCookies) LoginAttemptCookieName() string {
	return c.cookieName(loginAttemptCookieName)
}

func (c *AuthCookies) PasswordResetCookieName() string {
	return c.cookieName(passwordResetCookieName)
}

func (c *AuthCookies) OAuthStateCookieName() string {
	return c.cookieName(oauthStateCookieName)
}

func (c *AuthCookies) SessionToken(r *http.Request) (string, bool) {
	return cookieValue(r, c.SessionCookieName())
}

func (c *AuthCookies) CSRFToken(r *http.Request) (string, bool) {
	return cookieValue(r, c.CSRFCookieName())
}

func (c *AuthCookies) LoginAttemptSecret(r *http.Request) (string, bool) {
	return cookieValue(r, c.LoginAttemptCookieName())
}

func (c *AuthCookies) PasswordResetSecret(r *http.Request) (string, bool) {
	return cookieValue(r, c.PasswordResetCookieName())
}

func (c *AuthCookies) OAuthState(r *http.Request) (string, bool) {
	return cookieValue(r, c.OAuthStateCookieName())
}

func (c *AuthCookies) SetSession(w http.ResponseWriter, token string, expiry time.Time) {
	cookie := c.authCookie(c.SessionCookieName(), token)
	cookie.Expires = expiry
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) ClearSession(w http.ResponseWriter) {
	cookie := c.authCookie(c.SessionCookieName(), "")
	cookie.Expires = time.Unix(0, 0)
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) SetCSRF(w http.ResponseWriter, token string, maxAge int) {
	cookie := c.authCookie(c.CSRFCookieName(), token)
	cookie.MaxAge = maxAge
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) SetLoginAttempt(w http.ResponseWriter, secret string, expiry time.Time) {
	cookie := c.authCookie(c.LoginAttemptCookieName(), secret)
	cookie.Expires = expiry
	http.SetCookie(w, cookie)
}

func (c *AuthCookies) ClearLoginAttempt(w http.ResponseWriter) {
	cookie := c.authCookie(c.LoginAttemptCookieName(), "")
	cookie.Expires = time.Unix(0, 0)
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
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

func cookieValue(r *http.Request, name string) (string, bool) {
	cookie, err := r.Cookie(name)
	if err != nil || cookie.Value == "" {
		return "", false
	}

	return cookie.Value, true
}
