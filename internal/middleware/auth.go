package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type authSessionService interface {
	VerifySession(ctx context.Context, token string) (*model.Session, error)
}

type recentAuthService interface {
	RequireRecentAuth(ctx context.Context, sessionID string) error
}

var (
	_ authSessionService = (*service.AuthService)(nil)
	_ recentAuthService  = (*service.AuthService)(nil)
)

// AuthMiddleware checks for an opaque session cookie and adds the session principal to context if valid.
func AuthMiddleware(
	authService authSessionService,
	authCookies *httpcookie.AuthCookies,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ctxkeys.Get(r.Context(), ctxkeys.Principal).Kind == model.CredentialKindAPIKey {
				next.ServeHTTP(w, r)

				return
			}

			sessionToken, ok := authCookies.SessionToken(r)
			if !ok {
				// No cookie, continue without auth
				next.ServeHTTP(w, r)

				return
			}

			session, err := authService.VerifySession(r.Context(), sessionToken)
			if err != nil {
				if errors.Is(err, repository.ErrSessionNotFound) {
					authCookies.ClearSession(w)
					next.ServeHTTP(w, r)

					return
				}

				writeAuthInfrastructureError(w, r, err)

				return
			}

			ctx := ctxkeys.Set(r.Context(), ctxkeys.Principal, model.Principal{
				Subject:   session.UserID,
				Kind:      model.CredentialKindSession,
				SessionID: session.ID,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func writeAuthInfrastructureError(w http.ResponseWriter, r *http.Request, err error) {
	if IsAPIRequest(r) {
		api.WriteError(w, r, err)

		return
	}

	http.Error(w, "Internal server error", http.StatusInternalServerError)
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

// RequireAPIRecentAuth enforces a fresh session for sensitive account mutations.
func RequireAPIRecentAuth(authService recentAuthService, next api.HandlerFunc) api.HandlerFunc {
	return RequireAPISessionAuth(func(w http.ResponseWriter, r *http.Request) error {
		sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID
		if err := authService.RequireRecentAuth(r.Context(), sessionID); err != nil {
			if errors.Is(err, service.ErrRecentAuthRequired) {
				return api.Error(
					http.StatusForbidden,
					"recent_auth_required",
					"Recent authentication required",
					"Sign in again before changing sign-in methods.",
				)
			}

			return fmt.Errorf("require recent auth: %w", err)
		}

		ctx := ctxkeys.Set(r.Context(), ctxkeys.RecentAuthVerified, true)

		return next(w, r.WithContext(ctx))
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
