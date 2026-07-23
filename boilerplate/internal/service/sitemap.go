package service

import (
	"encoding/xml"
	"fmt"
	"strings"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
)

// publicRoutes defines backend-owned public routes that should be included in the sitemap.
//
//nolint:gochecknoglobals // Immutable public sitemap route table.
var publicRoutes = []struct {
	Path       string
	Priority   string
	ChangeFreq string
}{
	{"/docs/api/", "0.3", "monthly"},
}

type SitemapService struct {
	baseURL string
}

// NewSitemapService creates a new sitemap service
func NewSitemapService(baseURL string) *SitemapService {
	// Ensure baseURL doesn't have trailing slash
	baseURL = strings.TrimSuffix(baseURL, "/")

	return &SitemapService{
		baseURL: baseURL,
	}
}

// GenerateSitemap generates a sitemap for backend-owned public routes.
func (s *SitemapService) GenerateSitemap() ([]byte, error) {
	sitemap := model.Sitemap{
		XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs:  []model.SitemapURL{},
	}

	// Add static routes
	sitemap.URLs = append(sitemap.URLs, s.getStaticRoutes()...)

	// Generate XML
	output, err := xml.MarshalIndent(sitemap, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal sitemap XML: %w", err)
	}

	// Add XML header
	result := xml.Header + string(output)

	return []byte(result), nil
}

// getStaticRoutes returns the static routes of the application
func (s *SitemapService) getStaticRoutes() []model.SitemapURL {
	today := time.Now().Format("2006-01-02")
	urls := make([]model.SitemapURL, 0, len(publicRoutes))

	for _, route := range publicRoutes {
		urls = append(urls, model.SitemapURL{
			Loc:        s.baseURL + route.Path,
			LastMod:    today,
			ChangeFreq: route.ChangeFreq,
			Priority:   route.Priority,
		})
	}

	return urls
}
