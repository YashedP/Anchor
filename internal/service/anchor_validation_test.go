package service

import (
	"strings"
	"testing"
)

func TestValidateContentUsesUTF8CharacterLimits(t *testing.T) {
	t.Parallel()

	if err := validateContent(strings.Repeat("\u00e9", 250), strings.Repeat("\u754c", 1024), nil); err != nil {
		t.Fatalf("validateContent() rejected content at character limits: %v", err)
	}
	if err := validateContent(strings.Repeat("é", 251), "message", nil); err == nil {
		t.Fatal("validateContent() accepted 251-character title")
	}
	if err := validateContent("title", strings.Repeat("\u754c", 1025), nil); err == nil {
		t.Fatal("validateContent() accepted 1025-character message")
	}
}
