package handler

import (
	"context"
	"fmt"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type MeHandler struct {
	userService         meUserReader
	profileService      meProfileReader
	subscriptionService meSubscriptionReader
}

type meUserReader interface {
	ByID(ctx context.Context, id string) (*model.User, error)
}

type meProfileReader interface {
	ByUserID(ctx context.Context, userID string) (*model.Profile, error)
}

type meSubscriptionReader interface {
	Subscription(ctx context.Context, userID string) (*model.Subscription, error)
}

var (
	_ meUserReader         = (*service.UserService)(nil)
	_ meProfileReader      = (*service.ProfileService)(nil)
	_ meSubscriptionReader = (*service.SubscriptionService)(nil)
)

func NewMeHandler(userService meUserReader, profileService meProfileReader, subscriptionService meSubscriptionReader) *MeHandler {
	return &MeHandler{
		userService:         userService,
		profileService:      profileService,
		subscriptionService: subscriptionService,
	}
}

// APIGet returns machine-safe account information for the current authenticated user.
//
//	@Summary		Get current account
//	@Description	Returns stable user, profile, subscription, and entitlement data for browser sessions or API keys with account:read access.
//	@Tags			account
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Success		200	{object}	model.MeResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/me [get]
func (h *MeHandler) APIGet(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load me user: %w", err)
	}

	profile, err := h.profileService.ByUserID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load me profile: %w", err)
	}

	subscription, err := h.subscriptionService.Subscription(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load me subscription: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, model.MeResponse{
		User:         model.NewUserResponse(user),
		Profile:      profile,
		Subscription: subscription,
		Entitlements: newSessionEntitlements(subscription),
	})

	return nil
}
