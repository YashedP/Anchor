package handler

import (
	"context"
	"fmt"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type SessionHandler struct {
	userService         userReader
	profileService      profileReader
	subscriptionService subscriptionReader
	recentAuthService   recentAuthReader
}

type recentAuthReader interface {
	RecentAuthState(ctx context.Context, sessionID string) (*model.RecentAuthState, error)
}

var _ recentAuthReader = (*service.AuthService)(nil)

func NewSessionHandler(userService userReader, profileService profileReader, subscriptionService subscriptionReader, recentAuthService recentAuthReader) *SessionHandler {
	return &SessionHandler{
		userService:         userService,
		profileService:      profileService,
		subscriptionService: subscriptionService,
		recentAuthService:   recentAuthService,
	}
}

// Session returns the current frontend boot state.
//
//	@Summary		Get current session
//	@Description	Returns authenticated user, profile, subscription, entitlement, public config, and CSRF boot state.
//	@Tags			session
//	@Produce		json
//	@Success		200	{object}	model.SessionResponse
//	@Router			/v1/session [get]
func (h *SessionHandler) Session(w http.ResponseWriter, r *http.Request) error {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID
	csrfToken := ctxkeys.Get(r.Context(), ctxkeys.CSRFToken)

	if userID == "" {
		writeSessionResponse(r.Context(), w, http.StatusOK, cfg, nil, nil, nil, csrfToken, nil)

		return nil
	}

	recentAuth, err := h.recentAuthState(r.Context(), sessionID)
	if err != nil {
		return err
	}

	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load session user: %w", err)
	}

	profile, err := h.profileService.ByUserID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load session profile: %w", err)
	}

	subscription, err := h.subscriptionService.Subscription(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load session subscription: %w", err)
	}

	writeSessionResponse(r.Context(), w, http.StatusOK, cfg, user, profile, subscription, csrfToken, recentAuth)

	return nil
}

func (h *SessionHandler) recentAuthState(ctx context.Context, sessionID string) (*model.RecentAuthState, error) {
	state, err := h.recentAuthService.RecentAuthState(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("load recent auth state: %w", err)
	}

	return state, nil
}

func writeSessionResponse(ctx context.Context, w http.ResponseWriter, status int, cfg *config.Config, user *model.User, profile *model.Profile, subscription *model.Subscription, csrfToken string, recentAuth *model.RecentAuthState) {
	// Session responses contain user-specific auth and CSRF state. Prevent browser
	// and shared-cache storage, retain legacy cache compatibility, and separate any
	// erroneously cached representation by its request cookie.
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Add("Vary", "Cookie")

	response := model.SessionResponse{
		Authenticated: false,
		CSRFToken:     csrfToken,
		PublicConfig:  model.SessionPublicConfig{},
		RecentAuth:    model.RecentAuthState{},
	}

	if cfg != nil {
		response.PublicConfig = model.SessionPublicConfig{
			AppName:            cfg.AppName,
			AppEnv:             cfg.AppEnv,
			AppURL:             cfg.AppURL,
			SupportEmail:       cfg.SupportEmail,
			BillingEnabled:     cfg.BillingEnabled,
			GoogleOAuthEnabled: cfg.GoogleClientID != "",
			GitHubOAuthEnabled: cfg.GitHubClientID != "",
		}
	}

	if user != nil {
		response.Authenticated = true
		response.RequiresOnboarding = user.RequiresOnboarding()
		response.User = model.NewUserResponse(user)
	}

	if profile != nil {
		response.Profile = profile
	}

	if subscription != nil {
		response.Subscription = subscription
		response.Entitlements = newSessionEntitlements(subscription)
	}

	if recentAuth != nil {
		response.RecentAuth = *recentAuth
	}

	api.WriteJSON(ctx, w, status, response)
}

func newSessionEntitlements(subscription *model.Subscription) model.SessionEntitlements {
	return model.SessionEntitlements{
		GoalLimit:       subscription.GetGoalLimit(),
		CanExport:       subscription.HasFeature(model.FeatureExport),
		PrioritySupport: subscription.HasFeature(model.FeaturePrioritySupport),
	}
}
