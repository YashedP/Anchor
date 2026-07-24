//nolint:wsl_v5 // Handler validation, service reads, and response assembly stay linear.
package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/service"
)

type DocsHandler struct {
	service docsService
}

type docsService interface {
	DocPage(slug string) (*model.DocPage, error)
	DocsTree() (*model.DocPage, error)
	PrevNextPages(current *model.DocPage) (previous, next *model.DocPage)
}

var _ docsService = (*service.DocsService)(nil)

type docsResponse struct {
	Tree     *model.DocPage `json:"tree"`
	Page     *model.DocPage `json:"page"`
	PrevPage *model.DocPage `json:"prev_page,omitempty"`
	NextPage *model.DocPage `json:"next_page,omitempty"`
}

func NewDocsHandler(service docsService) *DocsHandler {
	return &DocsHandler{service: service}
}

// APIDocs returns the default product documentation page and navigation tree.
//
//	@Summary		Get default product documentation
//	@Description	Returns the product documentation navigation tree, default page, and adjacent pages.
//	@Tags			content
//	@Produce		json
//	@Success		200	{object}	docsResponse
//	@Failure		404	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/content/docs [get]
func (h *DocsHandler) APIDocs(w http.ResponseWriter, r *http.Request) error {
	return h.writePage(r.Context(), w, "")
}

// APIDocsPage returns one product documentation page.
//
//	@Summary		Get product documentation page
//	@Description	Returns one product documentation page, the navigation tree, and adjacent pages.
//	@Tags			content
//	@Produce		json
//	@Param			path	path		string	true	"Documentation page path"
//	@Success		200		{object}	docsResponse
//	@Failure		404		{object}	api.Problem
//	@Failure		422		{object}	api.Problem
//	@Failure		500		{object}	api.Problem
//	@Router			/v1/content/docs/{path} [get]
//
//nolint:dupword // Swagger path parameter syntax repeats the parameter name and location.
func (h *DocsHandler) APIDocsPage(w http.ResponseWriter, r *http.Request) error {
	path := model.PathRequest{Path: strings.TrimSuffix(r.PathValue("path"), "/")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	return h.writePage(r.Context(), w, path.Path)
}

func (h *DocsHandler) writePage(ctx context.Context, w http.ResponseWriter, slug string) error {
	page, err := h.service.DocPage(slug)
	if err != nil {
		if errors.Is(err, service.ErrDocumentationPageNotFound) {
			return api.Error(http.StatusNotFound, "docs_page_not_found", "Docs page not found", "The requested documentation page was not found.") //nolint:wrapcheck
		}

		return fmt.Errorf("load docs page: %w", err)
	}
	tree, err := h.service.DocsTree()
	if err != nil {
		return fmt.Errorf("load docs tree: %w", err)
	}
	previous, next := h.service.PrevNextPages(page)
	api.WriteJSON(ctx, w, http.StatusOK, docsResponse{Tree: tree, Page: page, PrevPage: previous, NextPage: next})

	return nil
}
