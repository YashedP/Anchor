package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/authredirect"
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

// AuthMiddleware checks for an opaque session cookie and adds the auth snapshot to context if valid.
func AuthMiddleware(
	authService authSessionService,
	authCookies *httpcookie.AuthCookies,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ctxkeys.Get(r.Context(), ctxkeys.AuthKind) == model.AuthKindAPIKey {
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

			ctx := ctxkeys.Set(r.Context(), ctxkeys.AuthKind, model.AuthKindSession)
			ctx = ctxkeys.Set(ctx, ctxkeys.SessionID, session.ID)
			ctx = ctxkeys.Set(ctx, ctxkeys.UserID, session.UserID)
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
		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

		if userID != "" {
			http.Redirect(w, r, cfg.FrontendURLFor(cfg.FrontendAppPath), http.StatusSeeOther)

			return
		}

		next.ServeHTTP(w, r)
	}
}

// RequireBrowserSessionAuth redirects browser callback routes when no session is present.
func RequireBrowserSessionAuth(authErrorCode authredirect.ErrorCode, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ctxkeys.Get(r.Context(), ctxkeys.AuthKind) != model.AuthKindSession ||
			ctxkeys.Get(r.Context(), ctxkeys.SessionID) == "" {
			cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
			http.Redirect(w, r, authredirect.Error(cfg, authErrorCode), http.StatusSeeOther)

			return
		}

		next(w, r)
	}
}

// RequireAPIAuth ensures API clients receive JSON Problem Details instead of redirects.
func RequireAPIAuth(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
		if userID == "" {
			return api.Unauthorized()
		}

		setPrivateResponseCachePolicy(w, r)

		return next(w, r)
	}
}

func RequireAPIAccess(requiredAction model.APIAction, next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if ctxkeys.Get(r.Context(), ctxkeys.AuthKind) != model.AuthKindAPIKey {
			return next(w, r)
		}

		actions := ctxkeys.Get(r.Context(), ctxkeys.APIKeyActions)
		if !model.APIActionAllows(actions, requiredAction) {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)

			return api.Forbidden("insufficient_scope", "The API key does not have access to this resource.")
		}

		return next(w, r)
	}
}

// RequireAPIRecentAuth enforces a fresh session for sensitive account mutations.
func RequireAPIRecentAuth(authService recentAuthService, next api.HandlerFunc) api.HandlerFunc {
	return RequireAPISessionAuth(func(w http.ResponseWriter, r *http.Request) error {
		sessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)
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
	return strings.HasPrefix(r.URL.Path, "/api/")
}

// RequireAPISessionAuth ensures the caller is authenticated through a browser session, not an API key.
func RequireAPISessionAuth(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if ctxkeys.Get(r.Context(), ctxkeys.AuthKind) != model.AuthKindSession ||
			ctxkeys.Get(r.Context(), ctxkeys.SessionID) == "" {
			return api.Unauthorized()
		}

		setPrivateResponseCachePolicy(w, r)

		return next(w, r)
	}
}

func setPrivateResponseCachePolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Pragma", "no-cache")

	switch ctxkeys.Get(r.Context(), ctxkeys.AuthKind) {
	case model.AuthKindSession:
		addVary(w.Header(), "Cookie")
	case model.AuthKindAPIKey:
		addVary(w.Header(), "Authorization")
	}
}
