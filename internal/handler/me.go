package handler

import (
	"fmt"
	"net/http"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/model"
)

type MeHandler struct {
	userService    userReader
	profileService profileReader
}

func NewMeHandler(userService userReader, profileService profileReader) *MeHandler {
	return &MeHandler{
		userService:    userService,
		profileService: profileService,
	}
}

// APIGet returns machine-safe account information for the current authenticated user.
//
//	@Summary		Get current account
//	@Description	Returns stable user and profile data for browser sessions or API keys with account:read access.
//	@Tags			account
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Success		200	{object}	model.MeResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/me [get]
func (h *MeHandler) APIGet(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load me user: %w", err)
	}

	profile, err := h.profileService.ByUserID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load me profile: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, model.MeResponse{
		User:    model.NewUserResponse(user),
		Profile: profile,
	})

	return nil
}
