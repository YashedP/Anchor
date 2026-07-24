package service

import (
	"strings"
	"testing"

	"github.com/YashedP/Anchor/internal/model"
)

func TestContainsRuleStateAllowsOnlyCurrentStates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		state model.RuleState
		want  bool
	}{
		{name: "active", state: model.RuleStateActive, want: true},
		{name: "paused", state: model.RuleStatePaused, want: true},
		{name: "unsupported", state: model.RuleState("retired"), want: false},
		{name: "empty", state: model.RuleState(""), want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := containsRuleState(test.state); got != test.want {
				t.Fatalf("containsRuleState(%q) = %t, want %t", test.state, got, test.want)
			}
		})
	}
}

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
