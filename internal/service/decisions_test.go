//nolint:paralleltest // Replaces the process-wide logger.
package service_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/YashedP/Anchor/internal/decision/decisiontest"
	"github.com/YashedP/Anchor/internal/logger/logtest"
	"github.com/YashedP/Anchor/internal/service"
)

// Hypothesis: front matter that cannot be read goes unnoticed, is
// reported again by every request, or changes what is shown.
func TestBadFrontMatterIsRecordedAndReportedOnce(t *testing.T) {
	content := t.TempDir()

	for name, text := range map[string]string{
		"docs/guide.md":      "---\ntitle: [unclosed\n---\n\n# Guide",
		"legal/privacy.md":   "---\ntitle: [unclosed\n---\n\n# Privacy",
		"legal/statement.md": "---\ntitle: Statement\n---\n\nText",
	} {
		path := filepath.Join(content, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	lines := logtest.Capture(t)
	legal, docs := service.NewLegalService(content), service.NewDocsService(content)

	if err := docs.BuildDocsTree(); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		ctx, recorded := decisiontest.Record(t.Context())

		if _, err := legal.Page(ctx, "privacy"); err != nil {
			t.Fatal(err)
		}

		decisiontest.Want(t, recorded.Notes(),
			"record_set_aside front_matter_unreadable content=legal count=1 file=privacy.md",
		)
	}

	files := map[any]any{}
	for _, line := range lines.With("content metadata not read") {
		files[line["content"]] = line["files"]
	}

	if len(lines.With("content metadata not read")) != 2 || files["docs"] != "guide.md" || files["legal"] != "privacy.md" {
		t.Errorf("lines = %s", lines)
	}
}
