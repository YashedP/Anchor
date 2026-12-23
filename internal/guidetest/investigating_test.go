package guidetest_test

import (
	"testing"

	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/guidetest"
)

const (
	repository = "../.."
	guidePath  = "docs/guides/investigating.md"
)

// Hypothesis: the guide names something nothing records any more, or leaves out
// something that is recorded. An app that adds kinds of its own calls
// decision.Configure with them first; one with helpers of its own names them here.
func TestTheGuideMatchesTheCode(t *testing.T) {
	t.Parallel()

	guidetest.Check(t, guidetest.Guide{
		Root:         repository,
		Files:        []string{guidePath},
		ProblemCalls: map[string]int{"refuseWebhook": 2},
		SpanCalls:    map[string]int{"traced": 1, "startCall": 1},
	})
	decisiontest.CheckVocabulary(t, decisiontest.Sources{Root: repository, Guides: []string{guidePath}})
}
