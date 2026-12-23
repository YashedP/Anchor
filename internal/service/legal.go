package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/YashedP/go-boilerplate/internal/markdown"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

var ErrLegalPageNotFound = errors.New("legal page not found")

const legalContentDirMode = 0o755

type LegalService struct {
	contentDir string
	mu         sync.RWMutex
	pages      map[string]*model.LegalPage
	log        contentLog
}

func NewLegalService(contentDir string) *LegalService {
	return &LegalService{
		contentDir: filepath.Join(contentDir, "legal"),
		pages:      make(map[string]*model.LegalPage),
	}
}

func (s *LegalService) LoadPages(ctx context.Context) error {
	pages := make(map[string]*model.LegalPage)

	files, err := os.ReadDir(s.contentDir)
	if err != nil {
		if os.IsNotExist(err) {
			// Create directory if it doesn't exist
			err = os.MkdirAll(s.contentDir, legalContentDirMode)
			if err != nil {
				return fmt.Errorf("failed to create legal directory: %w", err)
			}

			s.replacePages(pages)

			return nil
		}

		return fmt.Errorf("failed to read legal directory: %w", err)
	}

	var problems contentProblems

	// Every request reads and renders the files again.
	err = telemetry.Phase(ctx, "load legal pages", func(context.Context) error {
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".md") {
				continue
			}

			slug := strings.TrimSuffix(file.Name(), ".md")

			page, err := s.loadPage(slug, &problems)
			if err != nil {
				return fmt.Errorf("failed to load page %s: %w", slug, err)
			}

			pages[slug] = page
		}

		return nil
	})
	if err != nil {
		return err //nolint:wrapcheck // The step's own error.
	}

	problems.record(ctx, "legal")
	s.log.write(ctx, "legal", problems)
	s.replacePages(pages)

	return nil
}

func (s *LegalService) Page(ctx context.Context, slug string) (*model.LegalPage, error) {
	// Reload to get latest content in development
	err := s.LoadPages(ctx)
	if err != nil {
		return nil, err
	}

	s.mu.RLock()
	page, ok := s.pages[slug]
	s.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrLegalPageNotFound, slug)
	}

	return page, nil
}

func (s *LegalService) replacePages(pages map[string]*model.LegalPage) {
	s.mu.Lock()
	s.pages = pages
	s.mu.Unlock()
}

func (s *LegalService) loadPage(slug string, problems *contentProblems) (*model.LegalPage, error) {
	filePath := filepath.Join(s.contentDir, slug+".md")

	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	parser := markdown.NewParser()

	document, err := parser.ParseDocument(content)
	if err != nil {
		return nil, fmt.Errorf("failed to parse markdown: %w", err)
	}

	meta := document.Meta
	if document.MetaErr != nil {
		problems.frontMatter = append(problems.frontMatter, slug+".md")
		problems.metaReason = document.MetaErr
	}

	// Get file info for last updated date
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to get file info: %w", err)
	}

	title, _ := meta["title"].(string)
	if title == "" {
		// Generate title from slug
		title = cases.Title(language.English).String(strings.ReplaceAll(slug, "-", " "))
	}

	// Get lastUpdated from frontmatter first, fallback to file modification time
	var lastUpdated string

	dateValue, ok := meta["lastUpdated"]
	if ok {
		// Try to parse various date formats
		lastUpdated = s.parseDate(dateValue)
	}

	// Fallback to file modification time if not in frontmatter
	if lastUpdated == "" {
		lastUpdated = info.ModTime().Format("January 2, 2006")
	}

	return &model.LegalPage{
		Title:       title,
		Slug:        slug,
		Content:     string(document.HTML),
		LastUpdated: lastUpdated,
	}, nil
}

// parseDate tries to parse various date formats and returns formatted date
func (s *LegalService) parseDate(value any) string {
	var dateStr string

	switch v := value.(type) {
	case string:
		dateStr = v
	case time.Time:
		return v.Format("January 2, 2006")
	default:
		return ""
	}

	// Try various date formats
	formats := []string{
		"2006-01-02",      // ISO date
		"2006/01/02",      // Alternative
		"02.01.2006",      // European
		"01/02/2006",      // US format
		"Jan 2, 2006",     // Short month
		"January 2, 2006", // Full month
		time.RFC3339,      // RFC3339
	}

	for _, format := range formats {
		t, err := time.Parse(format, dateStr)
		if err == nil {
			return t.Format("January 2, 2006")
		}
	}

	// Return as-is if parsing fails
	return dateStr
}
