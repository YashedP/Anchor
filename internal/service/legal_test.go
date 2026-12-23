package service_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/service"
)

func TestLegalServiceConcurrentReloadAndRead(t *testing.T) {
	t.Parallel()

	contentDir := t.TempDir()
	legalDir := filepath.Join(contentDir, "legal")

	if err := os.MkdirAll(legalDir, 0o755); err != nil {
		t.Fatalf("create legal directory: %v", err)
	}

	if err := os.WriteFile(filepath.Join(legalDir, "privacy.md"), []byte("---\ntitle: Privacy\n---\nPolicy"), 0o600); err != nil {
		t.Fatalf("write legal page: %v", err)
	}

	svc := service.NewLegalService(contentDir)
	if err := svc.LoadPages(context.Background()); err != nil {
		t.Fatalf("LoadPages() error = %v", err)
	}

	var wait sync.WaitGroup
	for range 32 {
		wait.Go(func() {
			for range 25 {
				page, err := svc.Page(context.Background(), "privacy")
				if err != nil || page == nil || page.Slug != "privacy" {
					t.Errorf("Page() = %#v, %v", page, err)

					return
				}
			}
		})
	}

	wait.Wait()
}
