package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/model"
)

type SessionHandler struct {
	userService    userReader
	profileService profileReader
	sessionService currentSessionService
	authCookies    *httpcookie.AuthCookies
}

type currentSessionService interface {
	CurrentSession(ctx context.Context, userID, sessionID string) (*model.Session, error)
	RecentAuthStateOf(session *model.Session) *model.RecentAuthState
}

var _ currentSessionService = (*identity.Service)(nil)

func NewSessionHandler(
	userService userReader,
	profileService profileReader,
	sessionService currentSessionService,
	authCookies *httpcookie.AuthCookies,
) *SessionHandler {
	return &SessionHandler{
		userService:    userService,
		profileService: profileService,
		sessionService: sessionService,
		authCookies:    authCookies,
	}
}

// Session returns the current frontend boot state.
//
//	@Summary		Get current session
//	@Description	Returns authenticated user, profile, public config, recent-auth, and CSRF boot state. A valid access-token cookie is checked against its session row; if the row is gone the response is unauthenticated and both auth cookies are cleared. refresh_required is true when no valid access token was sent but a refresh-token cookie was: call POST /v1/auth/refresh, then request the session again.
//	@Tags			session
//	@Produce		json
//	@Success		200	{object}	model.SessionResponse
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/session [get]
func (h *SessionHandler) Session(w http.ResponseWriter, r *http.Request) error {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)
	csrfToken := ctxkeys.Get(r.Context(), ctxkeys.CSRFToken)

	if !principal.HasSession() {
		_, hasRefreshToken := h.authCookies.RefreshToken(r)
		writeSessionResponse(r.Context(), w, http.StatusOK, cfg, sessionResponseState{
			csrfToken:       csrfToken,
			refreshRequired: hasRefreshToken,
		})

		return nil
	}

	session, err := h.sessionService.CurrentSession(r.Context(), principal.Subject, principal.SessionID)
	if errors.Is(err, identity.ErrSessionNotActive) {
		decision.Record(r.Context(), decision.New(decision.SessionEnded, "session_row_gone"))
		h.writeEndedSession(w, r, cfg, csrfToken)

		return nil
	}

	if err != nil {
		return fmt.Errorf("load current session: %w", err)
	}

	user, err := h.userService.ByID(r.Context(), principal.Subject)
	if errors.Is(err, identity.ErrUserNotFound) {
		decision.Record(r.Context(), decision.New(decision.SessionEnded, "user_gone"))
		h.writeEndedSession(w, r, cfg, csrfToken)

		return nil
	}

	if err != nil {
		return fmt.Errorf("load session user: %w", err)
	}

	profile, err := h.profileService.ByUserID(r.Context(), principal.Subject)
	if err != nil {
		return fmt.Errorf("load session profile: %w", err)
	}

	writeSessionResponse(r.Context(), w, http.StatusOK, cfg, sessionResponseState{
		user:       user,
		profile:    profile,
		csrfToken:  csrfToken,
		recentAuth: h.sessionService.RecentAuthStateOf(session),
	})

	return nil
}

// writeEndedSession reports a revoked session as signed out. Its refresh
// token died with the row, so no refresh is required.
func (h *SessionHandler) writeEndedSession(w http.ResponseWriter, r *http.Request, cfg *config.Config, csrfToken string) {
	h.authCookies.ClearAuthTokens(w)
	writeSessionResponse(r.Context(), w, http.StatusOK, cfg, sessionResponseState{csrfToken: csrfToken})
}

// sessionResponseState is the authenticated state behind a session response;
// the zero value describes a signed-out browser.
type sessionResponseState struct {
	user            *model.User
	profile         *model.Profile
	csrfToken       string
	recentAuth      *model.RecentAuthState
	refreshRequired bool
}

func writeSessionResponse(ctx context.Context, w http.ResponseWriter, status int, cfg *config.Config, state sessionResponseState) {
	// Session responses contain user-specific auth and CSRF state. Prevent browser
	// and shared-cache storage, retain legacy cache compatibility, and separate any
	// erroneously cached representation by its request cookie.
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Add("Vary", "Cookie")

	response := model.SessionResponse{
		Authenticated:   false,
		RefreshRequired: state.refreshRequired,
		CSRFToken:       state.csrfToken,
		PublicConfig:    model.SessionPublicConfig{},
		RecentAuth:      model.RecentAuthState{},
	}

	if cfg != nil {
		response.PublicConfig = model.SessionPublicConfig{
			AppName:            cfg.AppName,
			AppEnv:             cfg.AppEnv,
			AppURL:             cfg.AppURL,
			SupportEmail:       cfg.SupportEmail,
			GoogleOAuthEnabled: cfg.GoogleClientID != "",
			GitHubOAuthEnabled: cfg.GitHubClientID != "",
		}
	}

	if state.user != nil {
		response.Authenticated = true
		response.RefreshRequired = false
		response.RequiresOnboarding = state.profile.RequiresOnboarding()
		response.User = model.NewUserResponse(state.user)
	}

	if state.profile != nil {
		response.Profile = state.profile
	}

	if state.recentAuth != nil {
		response.RecentAuth = *state.recentAuth
	}

	api.WriteJSON(ctx, w, status, response)
}
