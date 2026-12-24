package guidetest_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/YashedP/Anchor/internal/guidetest"
)

// Hypothesis: a query of the guide answers for another app on the same collector, as
// the cleanup's did, or looks for a line that Anchor does not write.
func TestTheGuidesQueriesAreAboutAnchor(t *testing.T) {
	t.Parallel()

	text := readGuide(t)
	lines := anchorLines(guidetest.Parse(t, repository, []string{"internal/service", "internal/repository", "internal/middleware"}))
	// What the programs around the app record has other names.
	outside := regexp.MustCompile(`traefik_|probe_success|ALERTS`)
	service := regexp.MustCompile(`service(_name|\.name) ?=~? ?"anchor`)
	filter := regexp.MustCompile("msg=~?\"([^\"]+)\"")
	queries := regexp.MustCompile("(?s)```(logql|promql|traceql)\n(.*?)```").FindAllStringSubmatch(text, -1)

	if len(queries) == 0 {
		t.Fatal("the guide has no queries")
	}

	for _, found := range queries {
		query := strings.TrimSpace(found[2])
		if !service.MatchString(query) && !outside.MatchString(query) {
			t.Errorf("the query does not say whose it is:\n%s", query)
		}

		for _, message := range filter.FindAllStringSubmatch(query, -1) {
			if !strings.HasPrefix(message[1], "Anchor ") {
				continue
			}

			// As Loki does it: the whole message has to match.
			whole := regexp.MustCompile("^(?:" + message[1] + ")$")
			if !slices.ContainsFunc(lines, whole.MatchString) {
				t.Errorf("no line is %q, in the query:\n%s", message[1], query)
			}
		}
	}
}

// Hypothesis: a question sends its reader to a section that is not there.
func TestTheGuidesLinksArrive(t *testing.T) {
	t.Parallel()

	text := readGuide(t)
	punctuation := regexp.MustCompile(`[^a-z0-9 _-]`)
	sections := map[string]bool{}

	for _, heading := range regexp.MustCompile(`(?m)^#{1,6} (.+)$`).FindAllStringSubmatch(text, -1) {
		sections[strings.ReplaceAll(punctuation.ReplaceAllString(strings.ToLower(heading[1]), ""), " ", "-")] = true
	}

	for _, link := range regexp.MustCompile(`\]\(#([^)]+)\)`).FindAllStringSubmatch(text, -1) {
		if !sections[link[1]] {
			t.Errorf("no section is called #%s", link[1])
		}
	}
}

func readGuide(t *testing.T) string {
	t.Helper()

	text, err := os.ReadFile(filepath.Join(repository, guidePath))
	if err != nil {
		t.Fatal(err)
	}

	return string(text)
}
