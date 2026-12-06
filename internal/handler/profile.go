package handler

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type ProfileHandler struct {
	profileService profileService
}

type profileService interface {
	ByUserID(ctx context.Context, userID string) (*model.Profile, error)
	UpdateName(ctx context.Context, userID, name string) (*model.Profile, error)
}

var _ profileService = (*service.ProfileService)(nil)

func NewProfileHandler(profileService profileService) *ProfileHandler {
	return &ProfileHandler{
		profileService: profileService,
	}
}

type apiNameRequest struct {
	Name string `json:"name" validate:"required,max=100"`
}

// APIUpdateName updates the current user's profile name.
//
//	@Summary		Update profile name
//	@Description	Updates the authenticated user's display name with an RFC 7396 merge patch. Requires Content-Type: application/merge-patch+json.
//	@Tags			profile
//	@Accept			application/merge-patch+json
//	@Produce		json
//	@Param			request	body	apiNameRequest	true	"Profile name merge patch"
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	model.Profile
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/profile/name [patch]
func (h *ProfileHandler) APIUpdateName(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	profile, err := h.profileService.ByUserID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load api profile: %w", err)
	}

	profile, body, err := api.MergePatch[*model.Profile, apiNameRequest](r, profile)
	if err != nil {
		return err
	}

	body.Name = strings.TrimSpace(body.Name)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	profile.Name = body.Name

	profile, err = h.profileService.UpdateName(r.Context(), userID, profile.Name)
	if err != nil {
		return fmt.Errorf("update profile name: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, profile)

	return nil
}
