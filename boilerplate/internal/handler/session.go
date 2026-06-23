package handler

import (
	"context"
	"fmt"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
)

type SessionHandler struct {
	userService         userReader
	profileService      profileReader
	subscriptionService subscriptionReader
	fileService         avatarURLService
}

func NewSessionHandler(userService userReader, profileService profileReader, subscriptionService subscriptionReader, fileService avatarURLService) *SessionHandler {
	return &SessionHandler{
		userService:         userService,
		profileService:      profileService,
		subscriptionService: subscriptionService,
		fileService:         fileService,
	}
}

type sessionResponse struct {
	Authenticated      bool                `json:"authenticated"`
	RequiresOnboarding bool                `json:"requires_onboarding"`
	CSRFToken          string              `json:"csrf_token"`
	User               *model.User         `json:"user,omitempty"`
	Profile            *model.Profile      `json:"profile,omitempty"`
	Subscription       *model.Subscription `json:"subscription,omitempty"`
	Entitlements       sessionEntitlements `json:"entitlements"`
	PublicConfig       sessionPublicConfig `json:"public_config"`
}

type sessionEntitlements struct {
	GoalLimit       int  `json:"goal_limit"`
	CanExport       bool `json:"can_export"`
	PrioritySupport bool `json:"priority_support"`
}

type sessionPublicConfig struct {
	AppName            string `json:"app_name"`
	AppEnv             string `json:"app_env"`
	AppURL             string `json:"app_url"`
	SupportEmail       string `json:"support_email"`
	GoogleOAuthEnabled bool   `json:"google_oauth_enabled"`
	GitHubOAuthEnabled bool   `json:"github_oauth_enabled"`
}

// Session returns the current frontend boot state.
//
//	@Summary		Get current session
//	@Description	Returns authenticated user, profile, subscription, entitlement, public config, and CSRF boot state.
//	@Tags			session
//	@Produce		json
//	@Success		200	{object}	sessionResponse
//	@Router			/api/v1/session [get]
func (h *SessionHandler) Session(w http.ResponseWriter, r *http.Request) error {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	csrfToken := ctxkeys.Get(r.Context(), ctxkeys.CSRFToken)

	if userID == "" {
		writeSessionResponse(r.Context(), w, http.StatusOK, cfg, nil, nil, nil, csrfToken)

		return nil
	}

	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load session user: %w", err)
	}

	avatar, err := h.fileService.Avatar(r.Context(), user.ID, "user", user.ID)
	if err == nil {
		user.AvatarURL, err = h.fileService.URL(r.Context(), avatar)
		if err != nil {
			return fmt.Errorf("generate session avatar URL: %w", err)
		}
	}

	profile, err := h.profileService.ByUserID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load session profile: %w", err)
	}

	subscription, err := h.subscriptionService.Subscription(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load session subscription: %w", err)
	}

	writeSessionResponse(r.Context(), w, http.StatusOK, cfg, user, profile, subscription, csrfToken)

	return nil
}

func writeSessionResponse(ctx context.Context, w http.ResponseWriter, status int, cfg *config.Config, user *model.User, profile *model.Profile, subscription *model.Subscription, csrfToken string) {
	response := sessionResponse{
		Authenticated: false,
		CSRFToken:     csrfToken,
		PublicConfig:  sessionPublicConfig{},
	}

	if cfg != nil {
		response.PublicConfig = sessionPublicConfig{
			AppName:            cfg.AppName,
			AppEnv:             cfg.AppEnv,
			AppURL:             cfg.AppURL,
			SupportEmail:       cfg.SupportEmail,
			GoogleOAuthEnabled: cfg.GoogleClientID != "",
			GitHubOAuthEnabled: cfg.GitHubClientID != "",
		}
	}

	if user != nil {
		response.Authenticated = true
		response.User = user.PrepareForResponse()
	}

	if profile != nil {
		response.Profile = profile
		response.RequiresOnboarding = profile.Name == ""
	}

	if subscription != nil {
		response.Subscription = subscription
		response.Entitlements = newSessionEntitlements(subscription)
	}

	api.WriteJSON(ctx, w, status, response)
}

func newSessionEntitlements(subscription *model.Subscription) sessionEntitlements {
	return sessionEntitlements{
		GoalLimit:       subscription.GetGoalLimit(),
		CanExport:       subscription.HasFeature(model.FeatureExport),
		PrioritySupport: subscription.HasFeature(model.FeaturePrioritySupport),
	}
}
