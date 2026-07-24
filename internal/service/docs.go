//nolint:wsl_v5,nlreturn // Tree construction keeps filesystem and hierarchy operations adjacent.
package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/YashedP/Anchor/internal/markdown"
	"github.com/YashedP/Anchor/internal/model"
)

var ErrDocumentationPageNotFound = errors.New("documentation page not found")

type DocsService struct {
	parser      *markdown.Parser
	contentPath string
	docsTree    *model.DocPage
}

func NewDocsService(contentPath string) *DocsService {
	return &DocsService{parser: markdown.NewParser(), contentPath: contentPath}
}

func (s *DocsService) BuildDocsTree() error {
	docsPath := filepath.Join(s.contentPath, "docs")
	tree := &model.DocPage{Title: "Documentation", Children: []*model.DocPage{}}
	directoryMetadata := make(map[string]*model.DocPage)

	err := filepath.Walk(docsPath, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		relativePath, err := filepath.Rel(docsPath, path)
		if err != nil {
			return fmt.Errorf("get docs relative path: %w", err)
		}
		relativePath = filepath.ToSlash(relativePath)
		page, err := s.loadDocPage(path, relativePath)
		if err != nil {
			return err
		}
		if relativePath == "_index.md" {
			directoryMetadata[""] = page
			tree.Title = page.Title
			tree.Description = page.Description
			tree.HTMLContent = page.HTMLContent
			tree.Headings = page.Headings

			return nil
		}
		if directoryPath, ok := strings.CutSuffix(relativePath, "/_index.md"); ok {
			directoryMetadata[directoryPath] = page

			return nil
		}
		s.insertPage(tree, page, relativePath, directoryMetadata)

		return nil
	})
	if err != nil {
		return fmt.Errorf("walk docs tree: %w", err)
	}
	s.sortTree(tree)
	s.docsTree = tree

	return nil
}

func (s *DocsService) DocPage(slug string) (*model.DocPage, error) {
	if s.docsTree == nil {
		if err := s.BuildDocsTree(); err != nil {
			return nil, err
		}
	}
	if slug == "" {
		if page := s.findFirstContentPage(s.docsTree); page != nil {
			return page, nil
		}

		return s.docsTree, nil
	}
	if page := s.findPage(s.docsTree, slug); page != nil {
		return page, nil
	}

	return nil, fmt.Errorf("%w: %s", ErrDocumentationPageNotFound, slug)
}

func (s *DocsService) DocsTree() (*model.DocPage, error) {
	if s.docsTree == nil {
		if err := s.BuildDocsTree(); err != nil {
			return nil, err
		}
	}

	return s.docsTree, nil
}

func (s *DocsService) PrevNextPages(current *model.DocPage) (previous, next *model.DocPage) {
	pages := make([]*model.DocPage, 0)
	s.collectPages(s.docsTree, &pages)
	for index, page := range pages {
		if page.Slug != current.Slug {
			continue
		}
		if index > 0 {
			previous = pages[index-1]
		}
		if index+1 < len(pages) {
			next = pages[index+1]
		}

		break
	}
	return previous, next
}

func (s *DocsService) loadDocPage(fullPath, relativePath string) (*model.DocPage, error) {
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("read docs page: %w", err)
	}
	htmlContent, metadata, err := s.parser.ParseWithFrontmatter(content)
	if err != nil {
		return nil, fmt.Errorf("parse docs page markdown: %w", err)
	}
	slug := strings.TrimSuffix(relativePath, ".md")
	page := &model.DocPage{
		Slug: slug, Path: relativePath, Content: string(content), HTMLContent: string(htmlContent),
		Headings: s.parser.ExtractHeadings(content), Children: []*model.DocPage{},
	}
	if title, ok := metadata["title"].(string); ok {
		page.Title = title
	} else {
		page.Title = titleFromSlug(slug)
	}
	if description, ok := metadata["description"].(string); ok {
		page.Description = description
	}
	switch order := metadata["order"].(type) {
	case int:
		page.Order = order
	case float64:
		page.Order = int(order)
	}
	return page, nil
}

func (s *DocsService) insertPage(tree, page *model.DocPage, relativePath string, metadata map[string]*model.DocPage) {
	parts := strings.Split(relativePath, "/")
	current := tree
	for index := range len(parts) - 1 {
		slug := strings.Join(parts[:index+1], "/")
		var directory *model.DocPage
		for _, child := range current.Children {
			if child.Slug == slug {
				directory = child

				break
			}
		}
		if directory == nil {
			directory = &model.DocPage{Title: titleFromSlug(parts[index]), Slug: slug, Path: slug, Parent: current, Children: []*model.DocPage{}}
			if meta := metadata[slug]; meta != nil {
				directory.Title, directory.Description, directory.Order = meta.Title, meta.Description, meta.Order
				directory.HTMLContent, directory.Content, directory.Headings = meta.HTMLContent, meta.Content, meta.Headings
			}
			current.Children = append(current.Children, directory)
		}
		current = directory
	}
	page.Parent = current
	current.Children = append(current.Children, page)
}

func (s *DocsService) sortTree(node *model.DocPage) {
	sort.Slice(node.Children, func(i, j int) bool {
		if node.Children[i].Order != node.Children[j].Order {
			return node.Children[i].Order < node.Children[j].Order
		}
		return node.Children[i].Title < node.Children[j].Title
	})
	for _, child := range node.Children {
		s.sortTree(child)
	}
}

func (s *DocsService) findFirstContentPage(node *model.DocPage) *model.DocPage {
	for _, child := range node.Children {
		if len(child.Children) == 0 {
			return child
		}
		if page := s.findFirstContentPage(child); page != nil {
			return page
		}
	}
	return nil
}

func (s *DocsService) findPage(node *model.DocPage, slug string) *model.DocPage {
	if node.Slug == slug {
		return node
	}
	for _, child := range node.Children {
		if found := s.findPage(child, slug); found != nil {
			return found
		}
	}
	return nil
}

func (s *DocsService) collectPages(node *model.DocPage, pages *[]*model.DocPage) {
	if node.Slug != "" && len(node.Children) == 0 {
		*pages = append(*pages, node)
	}
	for _, child := range node.Children {
		s.collectPages(child, pages)
	}
}

func titleFromSlug(slug string) string {
	parts := strings.Split(slug, "/")
	words := strings.Fields(strings.NewReplacer("-", " ", "_", " ").Replace(parts[len(parts)-1]))
	caser := cases.Title(language.English)
	for index := range words {
		words[index] = caser.String(words[index])
	}
	return strings.Join(words, " ")
}
