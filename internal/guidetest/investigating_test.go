package guidetest_test

import (
	"testing"

	"github.com/YashedP/Anchor/internal/decision/decisiontest"
	"github.com/YashedP/Anchor/internal/guidetest"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

const (
	repository = "../.."
	guidePath  = "docs/guides/investigating.md"
)

// Hypothesis: the guide names something nothing records any more, or leaves out
// something that is recorded. The names only Anchor has are checked in
// anchor_test.go too.
//
//nolint:paralleltest // Sets the process-wide registry of decisions.
func TestTheGuideMatchesTheCode(t *testing.T) {
	vocabulary.Configure()

	guidetest.Check(t, guidetest.Guide{
		Root:  repository,
		Files: []string{guidePath},
		// The e-mails' own helper; and internal/pushover names each call, while one
		// function makes them all.
		SpanCalls: map[string]int{"traced": 1, "doForm": 1, "doJSON": 1},
		Elsewhere: map[string][]string{
			// runWork passes the loops' names on to telemetry.RunJob.
			guidetest.TableRoots: {
				"anchor.scheduler", "anchor.scheduler.rule", "anchor.sweeper", "anchor.sweeper.notification",
				"anchor.delivery", "anchor.reconciler", "anchor.reconciler.receipt",
			},
			// workErrorKind has words of Anchor's own; TestAnchorsTablesMatchTheCode
			// compares them in both directions.
			guidetest.TableErrorKinds: errorKinds(t),
		},
	})
	decisiontest.CheckVocabulary(t, decisiontest.Sources{Root: repository, Guides: []string{guidePath}})
}
