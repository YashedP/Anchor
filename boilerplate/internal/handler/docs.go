package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type DocsHandler struct {
	docsService docsService
}

type docsService interface {
	BuildDocsTree() error
	DocPage(slug string) (*model.DocPage, error)
	DocsTree() (*model.DocPage, error)
	PrevNextPages(currentPage *model.DocPage) (prev, next *model.DocPage)
}

type docsResponse struct {
	Tree     *model.DocPage `json:"tree"`
	Page     *model.DocPage `json:"page"`
	PrevPage *model.DocPage `json:"prev_page,omitempty"`
	NextPage *model.DocPage `json:"next_page,omitempty"`
}

func NewDocsHandler(docsService docsService) *DocsHandler {
	handler := &DocsHandler{
		docsService: docsService,
	}

	// Build the docs tree on initialization
	err := handler.docsService.BuildDocsTree()
	if err != nil {
		// Silently continue - docs might be added later
		_ = err
	}

	return handler
}

// APIDocs returns the default docs page and docs tree.
//
//	@Summary		Get default docs page
//	@Description	Returns the docs navigation tree, default docs page, and adjacent pages.
//	@Tags			content
//	@Produce		json
//	@Success		200	{object}	docsResponse
//	@Failure		404	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/content/docs [get]
func (h *DocsHandler) APIDocs(w http.ResponseWriter, r *http.Request) error {
	return h.apiDocsPage(r.Context(), w, "")
}

// APIDocsPage returns a docs page by path.
//
//	@Summary		Get docs page
//	@Description	Returns a docs page by slash-separated path with the docs navigation tree and adjacent pages. The runtime route accepts nested paths such as guides/best-practices through Go's {path...} wildcard. OpenAPI represents this as {path}, so generated clients may not preserve embedded slashes.
//	@Tags			content
//	@Produce		json
//
//	@Param			path	path		string	true	"Slash-separated docs page path; nested values are supported"
//	@Success		200		{object}	docsResponse
//	@Failure		404		{object}	api.Problem
//	@Failure		422		{object}	api.Problem
//	@Failure		500		{object}	api.Problem
//	@Router			/api/v1/content/docs/{path} [get]
//
//nolint:dupword // Swagger path parameter syntax requires both parameter name and location.
func (h *DocsHandler) APIDocsPage(w http.ResponseWriter, r *http.Request) error {
	pathString := strings.TrimSuffix(r.PathValue("path"), "/")

	path := model.PathRequest{Path: pathString}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	return h.apiDocsPage(r.Context(), w, path.Path)
}

func (h *DocsHandler) apiDocsPage(ctx context.Context, w http.ResponseWriter, slug string) error {
	page, err := h.docsService.DocPage(slug)
	if err != nil {
		if errors.Is(err, service.ErrDocumentationPageNotFound) {
			return api.Error(http.StatusNotFound, "docs_page_not_found", "Docs page not found", "The requested documentation page was not found.") //nolint:wrapcheck
		}

		return fmt.Errorf("load docs page: %w", err)
	}

	docsTree, err := h.docsService.DocsTree()
	if err != nil {
		return fmt.Errorf("load docs tree: %w", err)
	}

	prevPage, nextPage := h.docsService.PrevNextPages(page)

	api.WriteJSON(ctx, w, http.StatusOK, docsResponse{
		Tree:     docsTree,
		Page:     page,
		PrevPage: prevPage,
		NextPage: nextPage,
	})

	return nil
}
