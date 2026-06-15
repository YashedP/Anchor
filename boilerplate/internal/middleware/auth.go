package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type authSessionService interface {
	VerifySession(ctx context.Context, token string) (*model.Session, error)
	ClearSessionCookie(w http.ResponseWriter)
}

type authProfileService interface {
	ByUserID(ctx context.Context, userID string) (*model.Profile, error)
}

// AuthMiddleware checks for an opaque session cookie and adds the auth snapshot to context if valid.
func AuthMiddleware(authService authSessionService, profileService authProfileService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cookie, err := r.Cookie(service.SessionCookieName)
			if err != nil {
				// No cookie, continue without auth
				next.ServeHTTP(w, r)

				return
			}

			session, err := authService.VerifySession(r.Context(), cookie.Value)
			if err != nil {
				// Invalid session, clear cookie and continue
				authService.ClearSessionCookie(w)
				next.ServeHTTP(w, r)

				return
			}

			profile, err := profileService.ByUserID(r.Context(), session.UserID)
			if err != nil {
				// Profile not found - this shouldn't happen but handle gracefully
				authService.ClearSessionCookie(w)
				next.ServeHTTP(w, r)

				return
			}

			ctx := ctxkeys.Set(r.Context(), ctxkeys.SessionID, session.ID)
			ctx = ctxkeys.Set(ctx, ctxkeys.UserID, session.UserID)
			ctx = ctxkeys.Set(ctx, ctxkeys.RequiresOnboarding, profile.Name == "")
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireAuth ensures the user is authenticated and has completed onboarding
func RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
		requiresOnboarding := ctxkeys.Get(r.Context(), ctxkeys.RequiresOnboarding)

		if userID == "" {
			http.Redirect(w, r, cfg.FrontendAuthPath, http.StatusSeeOther)

			return
		}

		if requiresOnboarding && r.URL.Path != cfg.FrontendOnboardingPath {
			http.Redirect(w, r, cfg.FrontendOnboardingPath, http.StatusSeeOther)

			return
		}

		next.ServeHTTP(w, r)
	}
}

// RequireGuest ensures the user is not authenticated
func RequireGuest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

		if userID != "" {
			http.Redirect(w, r, cfg.FrontendAppPath, http.StatusSeeOther)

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
