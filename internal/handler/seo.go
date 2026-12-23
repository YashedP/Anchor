package handler

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"

	"github.com/YashedP/go-boilerplate/internal/service"
)

type SEOHandler struct {
	sitemapService seoSitemapService
}

type seoSitemapService interface {
	GenerateSitemap() ([]byte, error)
}

var _ seoSitemapService = (*service.SitemapService)(nil)

// NewSEOHandler creates a new SEO handler
func NewSEOHandler(sitemapService seoSitemapService) *SEOHandler {
	return &SEOHandler{
		sitemapService: sitemapService,
	}
}

// Robots serves the robots.txt file.
//
//	@Summary		Get robots.txt
//	@Description	Returns robots.txt content from static files or a default fallback.
//	@Tags			seo
//	@Produce		plain
//	@Success		200	{string}	string	"robots.txt"
//	@Router			/robots.txt [get]
func (h *SEOHandler) Robots(w http.ResponseWriter, r *http.Request) {
	// Try to serve from static directory
	robotsPath := filepath.Join("static", "robots.txt")

	content, err := os.ReadFile(robotsPath)
	if err != nil {
		// Fallback to a simple default robots.txt
		content = []byte(`User-agent: *
Allow: /
Sitemap: /sitemap.xml`)
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(content)
}

// Sitemap generates and serves the sitemap.xml dynamically.
//
//	@Summary		Get sitemap.xml
//	@Description	Returns a dynamically generated sitemap.
//	@Tags			seo
//	@Produce		xml
//	@Success		200	{string}	string	"sitemap.xml"
//	@Failure		500	{string}	string	"Failed to generate sitemap"
//	@Router			/sitemap.xml [get]
func (h *SEOHandler) Sitemap(w http.ResponseWriter, r *http.Request) {
	sitemap, err := h.sitemapService.GenerateSitemap()
	if err != nil {
		slog.ErrorContext(r.Context(), "sitemap not generated", "error", err)
		http.Error(w, "Failed to generate sitemap", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write(sitemap)
}
