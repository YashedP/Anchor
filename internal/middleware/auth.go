package middleware

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/authtoken"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/logger/logtext"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/telemetry"
)

type accessTokenVerifier interface {
	Verify(token string) (authtoken.Claims, error)
}

type recentAuthService interface {
	RequireRecentAuth(ctx context.Context, userID, sessionID string) error
}

type currentSessionReader interface {
	CurrentSession(ctx context.Context, userID, sessionID string) (*model.Session, error)
}

var (
	_ accessTokenVerifier  = (*authtoken.Service)(nil)
	_ recentAuthService    = (*identity.Service)(nil)
	_ currentSessionReader = (*identity.Service)(nil)
)

// AuthMiddleware verifies the access-token cookie by signature and claims
// alone, with no database read, and adds the session principal to context. An
// invalid, expired, or missing token leaves the request anonymous. The public
// /.well-known/ documents skip authentication entirely and ignore credentials.
func AuthMiddleware(
	verifier accessTokenVerifier,
	authCookies *httpcookie.AuthCookies,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isWellKnownPath(r) || ctxkeys.Get(r.Context(), ctxkeys.Principal).Kind == model.CredentialKindAPIKey {
				next.ServeHTTP(w, r)

				return
			}

			accessToken, ok := authCookies.AccessToken(r)
			if !ok {
				next.ServeHTTP(w, r)

				return
			}

			claims, err := verifier.Verify(accessToken)
			if err != nil {
				decision.Record(r.Context(), accessTokenRefusal(err))
				next.ServeHTTP(w, r)

				return
			}

			principal := model.Principal{
				Subject:   claims.Subject,
				Kind:      model.CredentialKindSession,
				SessionID: claims.SessionID,
			}
			tracePrincipal(r.Context(), principal)

			ctx := ctxkeys.Set(r.Context(), ctxkeys.Principal, principal)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// accessTokenRefusal says why an access token was not accepted. The request goes
// on as anonymous, and no answer tells the reason.
func accessTokenRefusal(err error) decision.Note {
	switch {
	case errors.Is(err, authtoken.ErrTokenExpired):
		return decision.New(decision.CredentialRejected, "access_token_expired")
	case errors.Is(err, authtoken.ErrUnknownKey):
		return decision.New(decision.CredentialRejected, "access_token_unknown_key")
	default:
		return decision.New(decision.CredentialRejected, "access_token_invalid")
	}
}

// EndedSessionGuard turns an unexpected failure on an access-token request
// into 401 when the token's session row no longer exists. Ordinary routes
// trust a valid access token without a database read, so a token can outlive
// its deleted session or user by up to its lifetime; this keeps such requests
// from surfacing as 500s. It reads the session row only on that error path.
func EndedSessionGuard(sessions currentSessionReader, authCookies *httpcookie.AuthCookies) func(api.HandlerFunc) api.HandlerFunc {
	return func(next api.HandlerFunc) api.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) error {
			err := next(w, r)
			if err == nil {
				return nil
			}

			if _, ok := errors.AsType[*api.ProblemError](err); ok {
				return err
			}

			principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)
			if !principal.HasSession() {
				return err
			}

			if _, sessionErr := sessions.CurrentSession(r.Context(), principal.Subject, principal.SessionID); errors.Is(sessionErr, identity.ErrSessionNotActive) {
				// The 401 replaces the handler's error, so record it: it may be
				// a real fault rather than the ended session. Only internal IDs
				// are logged, never the token or a cookie.
				slog.WarnContext(r.Context(), "request failed after its session ended; answering 401",
					"error", logtext.Error(err),
					"request_id", ctxkeys.Get(r.Context(), ctxkeys.RequestID),
					"user_id", principal.Subject,
					"session_id", principal.SessionID,
				)
				decision.Record(r.Context(), decision.New(decision.AnswerReclassified, "failed_after_session_ended",
					decision.Name("error_kind", telemetry.ErrorKind(err))).LoggedElsewhere())
				authCookies.ClearAuthTokens(w)

				return api.Unauthorized()
			}

			return err
		}
	}
}

// RequireGuest ensures the user is not authenticated
func RequireGuest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)

		if ctxkeys.Get(r.Context(), ctxkeys.Principal).Authenticated() {
			http.Redirect(w, r, cfg.FrontendURLFor(cfg.FrontendAppPath), http.StatusSeeOther)

			return
		}

		next.ServeHTTP(w, r)
	}
}

// RequireAPIAuth ensures API clients receive JSON Problem Details instead of redirects.
func RequireAPIAuth(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if !ctxkeys.Get(r.Context(), ctxkeys.Principal).Authenticated() {
			return api.Unauthorized()
		}

		setPrivateResponseCachePolicy(w, r)

		return next(w, r)
	}
}

// RequireBearerScope enforces the route's required scope on bearer-credential
// principals; session principals pass through to the route's own checks.
func RequireBearerScope(requiredScope model.APIAction, next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)
		if principal.Kind != model.CredentialKindAPIKey {
			return next(w, r)
		}

		if !model.APIActionAllows(principal.Scopes, requiredScope) {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)

			return api.Forbidden("insufficient_scope", "The API key does not have access to this resource.")
		}

		return next(w, r)
	}
}

// RequireAPIRecentAuth enforces a fresh session for sensitive account
// mutations. It reads the session row, so a revoked session is rejected with
// 401 and its auth cookies are cleared even while its access token is valid.
func RequireAPIRecentAuth(authService recentAuthService, authCookies *httpcookie.AuthCookies, next api.HandlerFunc) api.HandlerFunc {
	return RequireAPISessionAuth(func(w http.ResponseWriter, r *http.Request) error {
		principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)
		if err := authService.RequireRecentAuth(r.Context(), principal.Subject, principal.SessionID); err != nil {
			switch {
			case errors.Is(err, identity.ErrSessionNotActive):
				decision.Record(r.Context(), decision.New(decision.SessionEnded, "session_row_gone"))
				authCookies.ClearAuthTokens(w)

				return api.Unauthorized()
			case errors.Is(err, identity.ErrRecentAuthRequired):
				return api.Error(
					http.StatusForbidden,
					"recent_auth_required",
					"Recent authentication required",
					"Sign in again before changing sign-in methods.",
				)
			default:
				return fmt.Errorf("require recent auth: %w", err)
			}
		}

		ctx := ctxkeys.Set(r.Context(), ctxkeys.RecentAuthVerified, true)

		return next(w, r.WithContext(ctx))
	})
}

// RequireAPIRecentSessionOrAPIKey preserves recent-auth checks for browser
// sessions while treating a verified, route-scoped API key as sufficient
// machine authentication.
func RequireAPIRecentSessionOrAPIKey(authService recentAuthService, authCookies *httpcookie.AuthCookies, next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if ctxkeys.Get(r.Context(), ctxkeys.Principal).Kind == model.CredentialKindAPIKey {
			return RequireAPIAuth(next)(w, r)
		}

		return RequireAPIRecentAuth(authService, authCookies, next)(w, r)
	}
}

// RequireAPIActiveSession requires a browser session whose row still exists,
// for routes whose effect outlives the access token (such as a Stripe Checkout
// or Portal session). A revoked or expired session is rejected with 401 and its
// auth cookies are cleared even while its access token is valid.
func RequireAPIActiveSession(sessions currentSessionReader, authCookies *httpcookie.AuthCookies, next api.HandlerFunc) api.HandlerFunc {
	return RequireAPISessionAuth(func(w http.ResponseWriter, r *http.Request) error {
		principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)

		_, err := sessions.CurrentSession(r.Context(), principal.Subject, principal.SessionID)

		switch {
		case errors.Is(err, identity.ErrSessionNotActive):
			decision.Record(r.Context(), decision.New(decision.SessionEnded, "session_row_gone"))
			authCookies.ClearAuthTokens(w)

			return api.Unauthorized()
		case err != nil:
			return fmt.Errorf("require active session: %w", err)
		}

		return next(w, r)
	})
}

func IsAPIRequest(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/v1/")
}

// RequireAPISessionAuth ensures the caller is authenticated through a browser session, not an API key.
func RequireAPISessionAuth(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if !ctxkeys.Get(r.Context(), ctxkeys.Principal).HasSession() {
			return api.Unauthorized()
		}

		setPrivateResponseCachePolicy(w, r)

		return next(w, r)
	}
}

func setPrivateResponseCachePolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Pragma", "no-cache")

	switch ctxkeys.Get(r.Context(), ctxkeys.Principal).Kind {
	case model.CredentialKindSession:
		addVary(w.Header(), "Cookie")
	case model.CredentialKindAPIKey:
		addVary(w.Header(), "Authorization")
	}
}
