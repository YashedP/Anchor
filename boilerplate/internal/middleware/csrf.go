package middleware

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"log/slog"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

type csrfExemption func(request *http.Request) bool

const (
	csrfCookieName       = "csrf_token"
	csrfFormField        = "csrf_token"
	csrfHeader           = "X-Csrf-Token"
	csrfTokenLen         = 32
	csrfFormMaxBodyBytes = 1 << 20
	csrfCookieMaxAge     = 7 * 24 * 60 * 60
)

// CSRFProtection validates CSRF tokens on all state-changing requests
func CSRFProtection(resolver clientIPResolver, exempt csrfExemption) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Skip CSRF check for safe methods (GET, HEAD, OPTIONS)
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				token := getOrGenerateCSRFToken(w, r)
				ctx := ctxkeys.Set(r.Context(), ctxkeys.CSRFToken, token)
				next.ServeHTTP(w, r.WithContext(ctx))

				return
			}

			// Skip CSRF check for webhooks (external services)
			if exempt != nil && exempt(r) {
				next.ServeHTTP(w, r)

				return
			}

			// Validate CSRF token for state-changing methods (POST, PUT, PATCH, DELETE)
			token := getOrGenerateCSRFToken(w, r)
			ctx := ctxkeys.Set(r.Context(), ctxkeys.CSRFToken, token)

			// API clients must send the token in X-CSRF-Token. Legacy form
			// endpoints keep form-field compatibility until the frontend is removed.
			submittedToken := r.Header.Get(csrfHeader)
			if submittedToken == "" && !IsAPIRequest(r) {
				r.Body = http.MaxBytesReader(w, r.Body, csrfFormMaxBodyBytes)
				submittedToken = r.PostFormValue(csrfFormField)
			}

			// Validate token using constant-time comparison
			if !validCSRFToken(token, submittedToken) {
				slog.WarnContext(r.Context(), "csrf validation failed",
					"path", sanitizeRequestPath(r),
					"method", r.Method,
					"ip", resolver.Resolve(r),
				)

				if IsAPIRequest(r) {
					api.WriteError(
						w,
						r,
						api.Forbidden(
							"invalid_csrf_token",
							"A valid X-CSRF-Token header is required for this request.",
						),
					)

					return
				}

				http.Error(w, "Invalid CSRF token", http.StatusForbidden)

				return
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// getOrGenerateCSRFToken retrieves existing token or generates new one
func getOrGenerateCSRFToken(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie(csrfCookieName)
	if err == nil && cookie.Value != "" && len(cookie.Value) == base64.RawURLEncoding.EncodedLen(csrfTokenLen) {
		return cookie.Value
	}

	token := generateCSRFToken()

	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	isProduction := cfg != nil && cfg.IsProduction()

	// Set cookie with SameSite=Lax for CSRF protection
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isProduction, // Secure flag based on APP_ENV (safer than r.TLS behind load balancers)
		SameSite: http.SameSiteLaxMode,
		MaxAge:   csrfCookieMaxAge,
	})

	return token
}

// generateCSRFToken creates cryptographically secure random token
func generateCSRFToken() string {
	bytes := make([]byte, csrfTokenLen)

	_, err := rand.Read(bytes)
	if err != nil {
		panic("failed to generate csrf token: " + err.Error())
	}

	return base64.RawURLEncoding.EncodeToString(bytes)
}

// validCSRFToken performs constant-time comparison of tokens
func validCSRFToken(expected, actual string) bool {
	if expected == "" || actual == "" {
		return false
	}

	return subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) == 1
}
