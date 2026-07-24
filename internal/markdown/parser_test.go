package markdown_test

import (
	"testing"

	"github.com/YashedP/Anchor/internal/markdown"
)

func TestExtractHeadingsPreservesFormattedText(t *testing.T) {
	t.Parallel()

	headings := markdown.NewParser().ExtractHeadings([]byte("## Configure **API keys**\n\n### Review `scopes`\n"))
	if len(headings) != 2 {
		t.Fatalf("ExtractHeadings() returned %d headings, want 2", len(headings))
	}

	if headings[0].ID != "configure-api-keys" || headings[0].Text != "Configure API keys" || headings[0].Level != 2 {
		t.Fatalf("first heading = %#v", headings[0])
	}

	if headings[1].ID != "review-scopes" || headings[1].Text != "Review scopes" || headings[1].Level != 3 {
		t.Fatalf("second heading = %#v", headings[1])
	}
}
