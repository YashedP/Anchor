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

// Regression: Typographer turns straight quotes, apostrophes and dashes into
// entity nodes, which the "On this page" text used to drop. Ids must stay
// exactly as goldmark generated them before the fix so existing anchors work.
func TestExtractHeadingsPreservesPunctuationAndKeepsIDs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		source string
		id     string
		text   string
	}{
		{"typographic apostrophe", "## Anchor’s quiet period", "anchors-quiet-period", "Anchor’s quiet period"},
		{
			"straight apostrophe", "## Pushover quiet hours are not Anchor's quiet period",
			"pushover-quiet-hours-are-not-anchors-quiet-period", "Pushover quiet hours are not Anchor’s quiet period",
		},
		{"straight quotes", `## The "Important" level`, "the-important-level", "The “Important” level"},
		{"typographic dashes", "## Before – after — done", "before--after--done", "Before – after — done"},
		{"markdown dashes", "## Before -- after --- done", "before----after-----done", "Before – after — done"},
		{"ampersand", "## Rules & limits", "rules--limits", "Rules & limits"},
		{"entity reference", "## AT&amp;T &#169;", "atampt-169", "AT&T ©"},
		{"backslash escape", `## Use \*stars\*`, "use-stars", "Use *stars*"},
		{"non-ascii letters", "## Café für Zoë", "caf-fr-zo", "Café für Zoë"},
		{"inline code", "### Set `quiet_hours` and `it's` &", "set-quiet-hours-and-its-", "Set quiet_hours and it's &"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			headings := markdown.NewParser().ExtractHeadings([]byte(tc.source + "\n"))
			if len(headings) != 1 {
				t.Fatalf("ExtractHeadings() returned %d headings, want 1", len(headings))
			}

			if headings[0].ID != tc.id {
				t.Errorf("ID = %q, want %q", headings[0].ID, tc.id)
			}

			if headings[0].Text != tc.text {
				t.Errorf("Text = %q, want %q", headings[0].Text, tc.text)
			}
		})
	}
}
