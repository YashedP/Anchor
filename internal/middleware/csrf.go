package middleware

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"log/slog"
	"net/http"
	"strings"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/telemetry"
)

const (
	csrfHeader          = "X-Csrf-Token"
	csrfTokenLen        = 32
	csrfCookieMaxAge    = 7 * 24 * 60 * 60
	wellKnownPathPrefix = "/.well-known/"
)

// CSRFProtection validates CSRF tokens on all state-changing requests
func CSRFProtection(resolver clientIPResolver, authCookies *httpcookie.AuthCookies) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Skip CSRF check for safe methods (GET, HEAD, OPTIONS)
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				// Publicly cacheable discovery documents must not carry a
				// per-browser Set-Cookie that a shared cache could replay.
				if isWellKnownPath(r) {
					next.ServeHTTP(w, r)

					return
				}

				token := getOrGenerateCSRFToken(w, r, authCookies)
				ctx := ctxkeys.Set(r.Context(), ctxkeys.CSRFToken, token)
				next.ServeHTTP(w, r.WithContext(ctx))

				return
			}

			// Skip CSRF check for webhooks (external services)
			if strings.HasPrefix(r.URL.Path, "/webhooks/") {
				next.ServeHTTP(w, r)

				return
			}

			// Notification response routes authenticate a narrow capability in a
			// dedicated header and intentionally do not require a browser session.
			if strings.HasPrefix(r.URL.Path, "/v1/notification-responses/") {
				next.ServeHTTP(w, r)

				return
			}

			if ctxkeys.Get(r.Context(), ctxkeys.Principal).Kind == model.CredentialKindAPIKey {
				next.ServeHTTP(w, r)

				return
			}

			// Validate CSRF token for state-changing methods (POST, PUT, PATCH, DELETE)
			token := getOrGenerateCSRFToken(w, r, authCookies)
			ctx := ctxkeys.Set(r.Context(), ctxkeys.CSRFToken, token)

			// Every client sends the token in the X-CSRF-Token header.
			submittedToken := r.Header.Get(csrfHeader)

			// Validate token using constant-time comparison
			if !validCSRFToken(token, submittedToken) {
				refusal := csrfRefusal(r, submittedToken, authCookies)
				slog.WarnContext(r.Context(), "csrf validation failed",
					append(routeAttributes(r), "method", r.Method, "remote_addr", resolver.Resolve(r), "reason", string(refusal.Reason))...)
				decision.Record(r.Context(), refusal.LoggedElsewhere())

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

				telemetry.RecordProblem(r.Context(), "invalid_csrf_token")
				http.Error(w, "Invalid CSRF token", http.StatusForbidden)

				return
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// csrfRefusal says what was wrong with a request's CSRF token, and nothing of it:
// the header was not sent, the browser sent no cookie to compare it with, or the
// two differ. The answer is the same for all three.
func csrfRefusal(r *http.Request, submitted string, authCookies *httpcookie.AuthCookies) decision.Note {
	_, hasCookie := authCookies.CSRFToken(r)

	switch {
	case submitted == "":
		return decision.New(decision.Blocked, "csrf_token_missing")
	case !hasCookie:
		return decision.New(decision.Blocked, "csrf_cookie_missing")
	default:
		return decision.New(decision.Blocked, "csrf_token_mismatch")
	}
}

// getOrGenerateCSRFToken retrieves existing token or generates new one
func getOrGenerateCSRFToken(w http.ResponseWriter, r *http.Request, authCookies *httpcookie.AuthCookies) string {
	token, ok := authCookies.CSRFToken(r)
	if ok && len(token) == base64.RawURLEncoding.EncodedLen(csrfTokenLen) {
		return token
	}

	token = generateCSRFToken()
	authCookies.SetCSRF(w, token, csrfCookieMaxAge)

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
