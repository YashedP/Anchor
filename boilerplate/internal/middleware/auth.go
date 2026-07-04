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

type authProfileService interface {
	ByUserID(ctx context.Context, userID string) (*model.Profile, error)
}

type recentAuthService interface {
	RequireRecentAuth(ctx context.Context, sessionID string) error
}

// AuthMiddleware checks for an opaque session cookie and adds the auth snapshot to context if valid.
func AuthMiddleware(
	authService authSessionService,
	profileService authProfileService,
	authCookies *httpcookie.AuthCookies,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

			profile, err := profileService.ByUserID(r.Context(), session.UserID)
			if err != nil {
				if errors.Is(err, repository.ErrProfileNotFound) {
					authCookies.ClearSession(w)
					next.ServeHTTP(w, r)

					return
				}

				writeAuthInfrastructureError(w, r, err)

				return
			}

			ctx := ctxkeys.Set(r.Context(), ctxkeys.SessionID, session.ID)
			ctx = ctxkeys.Set(ctx, ctxkeys.UserID, session.UserID)
			ctx = ctxkeys.Set(ctx, ctxkeys.RequiresOnboarding, profile.Name == "")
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

// RequireAPIAuth ensures API clients receive JSON Problem Details instead of redirects.
func RequireAPIAuth(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
		if userID == "" {
			return api.Unauthorized()
		}

		return next(w, r)
	}
}

// RequireAPIRecentAuth enforces a fresh session for sensitive account mutations.
func RequireAPIRecentAuth(authService recentAuthService, next api.HandlerFunc) api.HandlerFunc {
	return RequireAPIAuth(func(w http.ResponseWriter, r *http.Request) error {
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

// RequireAPIOnboarding enforces onboarding for protected API resources.
func RequireAPIOnboarding(next api.HandlerFunc) api.HandlerFunc {
	return RequireAPIAuth(func(w http.ResponseWriter, r *http.Request) error {
		requiresOnboarding := ctxkeys.Get(r.Context(), ctxkeys.RequiresOnboarding)
		if requiresOnboarding {
			return api.Forbidden("onboarding_required", "Complete onboarding before accessing this resource.")
		}

		return next(w, r)
	})
}

func IsAPIRequest(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/")
}
