package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type LegalHandler struct {
	legalService legalService
}

type legalService interface {
	LoadPages(ctx context.Context) error
	Page(ctx context.Context, slug string) (*model.LegalPage, error)
}

var _ legalService = (*service.LegalService)(nil)

func NewLegalHandler(legalService legalService) *LegalHandler {
	handler := &LegalHandler{
		legalService: legalService,
	}

	// Load legal pages on initialization
	err := handler.legalService.LoadPages(context.Background())
	if err != nil {
		// Continue: pages might be added later.
		slog.Warn("content not loaded", "content", "legal", "error", err)
	}

	return handler
}

// APIShowPage returns one legal page.
//
//	@Summary		Get legal page
//	@Description	Returns one parsed legal markdown page.
//	@Tags			content
//	@Produce		json
//	@Param			page	path		string	true	"Legal page slug"
//	@Success		200		{object}	model.LegalPage
//	@Failure		404		{object}	api.Problem
//	@Failure		422		{object}	api.Problem
//	@Failure		500		{object}	api.Problem
//	@Router			/v1/content/legal/{page} [get]
func (h *LegalHandler) APIShowPage(w http.ResponseWriter, r *http.Request) error {
	slug := r.PathValue("page")

	path := model.PathRequest{Path: slug}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	page, err := h.legalService.Page(r.Context(), path.Path)
	if err != nil {
		if errors.Is(err, service.ErrLegalPageNotFound) {
			return api.Error(http.StatusNotFound, "legal_page_not_found", "Legal page not found", "The requested legal page was not found.") //nolint:wrapcheck
		}

		return fmt.Errorf("load legal page: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, page)

	return nil
}
