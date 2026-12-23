//nolint:wsl_v5 // Filesystem fixtures stay adjacent to their assertions.
package service_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/YashedP/Anchor/internal/service"
)

func TestDocsServiceBuildsOrderedTreeAndHeadings(t *testing.T) {
	t.Parallel()
	content := t.TempDir()
	docs := filepath.Join(content, "docs")
	if err := os.MkdirAll(filepath.Join(docs, "api"), 0o755); err != nil {
		t.Fatalf("create docs: %v", err)
	}
	writeTestContent(t, filepath.Join(docs, "introduction.md"), "---\ntitle: Introduction\norder: 10\n---\n## Start here\nBody")
	writeTestContent(t, filepath.Join(docs, "api", "_index.md"), "---\ntitle: API\norder: 20\n---\nAPI overview")
	writeTestContent(t, filepath.Join(docs, "api", "keys.md"), "---\ntitle: API keys\norder: 10\n---\n## Create a key\nBody")

	docsService := service.NewDocsService(content)
	page, err := docsService.DocPage("")
	if err != nil {
		t.Fatalf("DocPage(default) error = %v", err)
	}
	if page.Slug != "introduction" || len(page.Headings) != 1 || page.Headings[0].ID != "start-here" {
		t.Fatalf("default page = %#v", page)
	}
	tree, err := docsService.DocsTree()
	if err != nil {
		t.Fatalf("DocsTree() error = %v", err)
	}
	if len(tree.Children) != 2 || tree.Children[1].Slug != "api" || len(tree.Children[1].Children) != 1 {
		t.Fatalf("docs tree = %#v", tree.Children)
	}
	if _, err := docsService.DocPage("../secret"); !errors.Is(err, service.ErrDocumentationPageNotFound) {
		t.Fatalf("DocPage(traversal) error = %v", err)
	}
}

func TestLegalServiceAllowsOnlyPublishedPages(t *testing.T) {
	t.Parallel()
	content := t.TempDir()
	legal := filepath.Join(content, "legal")
	if err := os.MkdirAll(legal, 0o755); err != nil {
		t.Fatalf("create legal: %v", err)
	}
	writeTestContent(t, filepath.Join(legal, "privacy.md"), "---\ntitle: Privacy Policy\nlastUpdated: 2026-07-24\n---\nPolicy")
	legalService := service.NewLegalService(content)
	page, err := legalService.Page(t.Context(), "privacy")
	if err != nil || page.Title != "Privacy Policy" || page.LastUpdated != "July 24, 2026" {
		t.Fatalf("Page(privacy) = %#v, %v", page, err)
	}
	if _, err := legalService.Page(t.Context(), "../privacy"); !errors.Is(err, service.ErrLegalPageNotFound) {
		t.Fatalf("Page(traversal) error = %v", err)
	}
}

func writeTestContent(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
