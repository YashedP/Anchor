package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type APIKeyHandler struct {
	apiKeyService apiKeyService
}

type apiKeyService interface {
	Create(ctx context.Context, input service.APIKeyCreateInput) (*service.APIKeyCreateResult, error)
	List(ctx context.Context, userID string, input service.APIKeyListInput) (*service.APIKeyListPage, error)
	ByID(ctx context.Context, userID, id string) (*model.APIKey, error)
	Update(ctx context.Context, input service.APIKeyUpdateInput) (*model.APIKey, error)
	Revoke(ctx context.Context, userID, id, reason string) error
}

var _ apiKeyService = (*service.APIKeyService)(nil)

func NewAPIKeyHandler(apiKeyService apiKeyService) *APIKeyHandler {
	return &APIKeyHandler{apiKeyService: apiKeyService}
}

type apiKeyCreateRequest struct {
	Name        string          `json:"name"                                                           validate:"required"`
	Actions     []string        `enums:"account:read,billing_subscription:read,goals:read,goals:write" json:"actions"      validate:"required,min=1,dive,oneof=account:read billing_subscription:read goals:read goals:write"`
	NotBefore   *timestamp.Time `json:"not_before,omitempty"`
	ExpiresAt   *timestamp.Time `json:"expires_at,omitempty"`
	IPAllowlist []string        `json:"ip_allowlist,omitempty"`
}

type apiKeyPatchRequest struct {
	Name        string          `json:"name"`
	NotBefore   *timestamp.Time `json:"not_before,omitempty"`
	ExpiresAt   *timestamp.Time `json:"expires_at,omitempty"`
	IPAllowlist []string        `json:"ip_allowlist,omitempty"`
}

type apiKeyListRequest struct {
	Limit        int    `query:"limit"        validate:"min=1,max=100"`
	Cursor       string `query:"cursor"`
	Status       string `query:"status"       validate:"omitempty,oneof=active revoked all"`
	Availability string `query:"availability" validate:"omitempty,oneof=active not_yet_valid expired suspended revoked all"`
	Search       string `query:"search"       validate:"max=120"`
	Sort         string `query:"sort"         validate:"oneof=created_at name last_used_at expires_at"`
	Direction    string `query:"direction"    validate:"oneof=asc desc"`
}

type apiKeyPathRequest struct {
	ID string `json:"id" validate:"required,uuid4"`
}

// APIKeys lists API keys for the current account.
//
//	@Summary		List API keys
//	@Description	Lists metadata for API keys owned by the authenticated user. Raw secrets and hashes are never returned.
//	@Tags			api-keys
//	@Produce		json
//	@Param			limit			query	int		false	"Page size"	default(25)	minimum(1)	maximum(100)
//	@Param			cursor			query	string	false	"Opaque pagination cursor"
//	@Param			status			query	string	false	"Stored lifecycle status filter"		Enums(active,revoked,all)
//	@Param			availability	query	string	false	"Effective availability filter"			Enums(active,not_yet_valid,expired,suspended,revoked,all)
//	@Param			search			query	string	false	"Name or safe key identifier search"	maxlength(120)
//	@Param			sort			query	string	false	"Sort field"							default(created_at)	Enums(created_at,name,last_used_at,expires_at)
//	@Param			direction		query	string	false	"Sort direction"						default(desc)		Enums(asc,desc)
//	@Security		SessionCookie
//	@Success		200	{object}	model.APIKeyListResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/api-keys [get]
func (h *APIKeyHandler) APIKeys(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	request := apiKeyListRequest{
		Limit:     api.DefaultLimit,
		Sort:      "created_at",
		Direction: "desc",
	}
	if err := api.ParseQuery(r, &request); err != nil {
		return err //nolint:wrapcheck
	}

	request.Search = strings.TrimSpace(request.Search)
	if request.Status == "" && request.Availability == "" {
		request.Status = string(model.APIKeyStatusActive)
	} else if request.Status == "" {
		request.Status = service.APIKeyListStatusAll
	}

	if request.Availability == "" {
		request.Availability = service.APIKeyListStatusAll
	}

	if err := api.Validate(request); err != nil {
		return err //nolint:wrapcheck
	}

	page, err := h.apiKeyService.List(r.Context(), userID, service.APIKeyListInput{
		Status:       request.Status,
		Availability: request.Availability,
		Search:       request.Search,
		Sort:         request.Sort,
		Direction:    request.Direction,
		Limit:        request.Limit,
		Cursor:       request.Cursor,
		EvaluatedAt:  timestamp.Now(),
	})
	if err != nil {
		return mapAPIKeyError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, model.APIKeyListResponse{
		Items:          page.Items,
		Limit:          page.Limit,
		TotalCount:     page.TotalCount,
		PageStart:      page.PageStart,
		NextCursor:     page.NextCursor,
		PreviousCursor: page.PreviousCursor,
	})

	return nil
}

// APICreate creates an API key and returns its raw secret exactly once.
//
//	@Summary		Create API key
//	@Description	Creates an account-owned API key. The raw secret is returned only in this response.
//	@Tags			api-keys
//	@Produce		json
//	@Param			request	body	apiKeyCreateRequest	true	"API key request"
//	@Security		SessionCookie && CSRFToken
//	@Success		201	{object}	model.APIKeyCreateResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/api-keys [post]
func (h *APIKeyHandler) APICreate(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	var body apiKeyCreateRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Name = strings.TrimSpace(body.Name)

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	result, err := h.apiKeyService.Create(r.Context(), service.APIKeyCreateInput{
		UserID:      userID,
		Name:        body.Name,
		Actions:     body.Actions,
		NotBefore:   body.NotBefore,
		ExpiresAt:   body.ExpiresAt,
		IPAllowlist: body.IPAllowlist,
	})
	if err != nil {
		return mapAPIKeyError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusCreated, model.APIKeyCreateResponse{
		APIKey: result.APIKey,
		Secret: result.Secret,
	})

	return nil
}

// APIUpdate updates mutable API-key metadata.
//
//	@Summary		Update API key
//	@Description	Updates API-key metadata with an RFC 7396 merge patch. Raw secrets and hashes are never returned.
//	@Tags			api-keys
//	@Accept			application/merge-patch+json
//	@Produce		json
//	@Param			id		path	string				true	"API key ID"
//	@Param			request	body	apiKeyPatchRequest	true	"API key merge patch"
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	model.APIKey
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/api-keys/{id} [patch]
func (h *APIKeyHandler) APIUpdate(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	path := apiKeyPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	current, err := h.apiKeyService.ByID(r.Context(), userID, path.ID)
	if err != nil {
		return mapAPIKeyError(err)
	}

	if current.Status == model.APIKeyStatusRevoked {
		return mapAPIKeyError(service.ErrAPIKeyRevoked)
	}

	currentRequest := apiKeyPatchRequest{
		Name:        current.Name,
		NotBefore:   current.NotBefore,
		ExpiresAt:   current.ExpiresAt,
		IPAllowlist: current.IPAllowlist.Strings(),
	}

	_, body, err := api.MergePatch[apiKeyPatchRequest, apiKeyPatchRequest](r, currentRequest)
	if err != nil {
		return err
	}

	body.Name = strings.TrimSpace(body.Name)

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	updated, err := h.apiKeyService.Update(r.Context(), service.APIKeyUpdateInput{
		ID:          path.ID,
		UserID:      userID,
		Name:        body.Name,
		NotBefore:   body.NotBefore,
		ExpiresAt:   body.ExpiresAt,
		IPAllowlist: body.IPAllowlist,
	})
	if err != nil {
		return mapAPIKeyError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, updated)

	return nil
}

// APIRevoke revokes an API key.
//
//	@Summary		Revoke API key
//	@Description	Soft-revokes an API key owned by the authenticated user.
//	@Tags			api-keys
//	@Param			id	path	string	true	"API key ID"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/api-keys/{id} [delete]
func (h *APIKeyHandler) APIRevoke(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	path := apiKeyPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.apiKeyService.Revoke(r.Context(), userID, path.ID, "user_revoked"); err != nil {
		return mapAPIKeyError(err)
	}

	api.WriteNoContent(w)

	return nil
}

func mapAPIKeyError(err error) error {
	switch {
	case errors.Is(err, repository.ErrAPIKeyNotFound):
		return api.Error(http.StatusNotFound, "api_key_not_found", "API key not found", "The requested API key was not found.") //nolint:wrapcheck
	case errors.Is(err, service.ErrAPIKeyNameRequired):
		return api.Validation(map[string]string{"name": "Name is required."}) //nolint:wrapcheck
	case errors.Is(err, service.ErrAPIKeyActionsInvalid):
		return api.Validation(map[string]string{"actions": "Actions must contain at least one valid API action."}) //nolint:wrapcheck
	case errors.Is(err, service.ErrAPIKeyIPAllowlistInvalid):
		return api.Validation(map[string]string{"ip_allowlist": "IP allowlist must contain valid CIDR values."}) //nolint:wrapcheck
	case errors.Is(err, service.ErrAPIKeyRevoked):
		return api.Error(http.StatusConflict, "api_key_revoked", "API key revoked", "Revoked API keys cannot be modified.") //nolint:wrapcheck
	case errors.Is(err, service.ErrInvalidAPIKeyCursor):
		return api.Validation(map[string]string{"cursor": "Cursor is invalid for this API key view."}) //nolint:wrapcheck
	default:
		return err
	}
}
