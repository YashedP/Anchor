//nolint:wsl_v5,nlreturn // Legal file validation, parsing, and metadata fallback are one linear operation.
package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/YashedP/Anchor/internal/markdown"
	"github.com/YashedP/Anchor/internal/model"
)

var ErrLegalPageNotFound = errors.New("legal page not found")

type LegalService struct {
	contentDir string
	parser     *markdown.Parser
}

func NewLegalService(contentDir string) *LegalService {
	return &LegalService{contentDir: filepath.Join(contentDir, "legal"), parser: markdown.NewParser()}
}

func (s *LegalService) Page(slug string) (*model.LegalPage, error) {
	if slug != "terms" && slug != "privacy" && slug != "cookies" {
		return nil, fmt.Errorf("%w: %s", ErrLegalPageNotFound, slug)
	}
	path := filepath.Join(s.contentDir, slug+".md")
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrLegalPageNotFound, slug)
		}
		return nil, fmt.Errorf("read legal page: %w", err)
	}
	html, metadata, err := s.parser.ParseWithFrontmatter(content)
	if err != nil {
		return nil, fmt.Errorf("parse legal page: %w", err)
	}
	title, _ := metadata["title"].(string)
	if title == "" {
		title = cases.Title(language.English).String(slug)
	}
	lastUpdated := parseLegalDate(metadata["lastUpdated"])
	if lastUpdated == "" {
		info, statErr := os.Stat(path)
		if statErr != nil {
			return nil, fmt.Errorf("stat legal page: %w", statErr)
		}
		lastUpdated = info.ModTime().Format("January 2, 2006")
	}
	return &model.LegalPage{Title: title, Slug: slug, Content: string(html), LastUpdated: lastUpdated}, nil
}

func parseLegalDate(value any) string {
	if date, ok := value.(time.Time); ok {
		return date.Format("January 2, 2006")
	}
	dateString, ok := value.(string)
	if !ok {
		return ""
	}
	for _, format := range []string{"2006-01-02", time.RFC3339, "January 2, 2006"} {
		if date, err := time.Parse(format, dateString); err == nil {
			return date.Format("January 2, 2006")
		}
	}
	return strings.TrimSpace(dateString)
}
