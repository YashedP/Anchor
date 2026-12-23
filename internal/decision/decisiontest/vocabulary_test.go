//nolint:paralleltest // Replaces the process-wide registry.
package decisiontest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
)

// failures is a testing.TB that keeps what was reported.
type failures struct {
	testing.TB

	reported []string
}

func (*failures) Helper() {}

func (f *failures) Errorf(format string, arguments ...any) {
	f.reported = append(f.reported, fmt.Sprintf(format, arguments...))
}

const (
	soundCode = `package app
func work() {
	decision.Record(ctx, decision.New(shop.PriceKept, "not_cheaper", decision.Int("old_price", 1)))
	notes.AddCount(shop.PriceKept, "same_price", n)
	set.Add(other.Thing, name)
}`
	soundGuide = "<!-- table: decisions -->\n\n| Kind | Meaning | Notable | Routine |\n| --- | --- | --- | --- |\n" +
		"| `price_kept` | A price was not changed | `not_cheaper` (was `old_price`) | `same_price` |\n"
)

// Hypothesis: the check an app relies on passes when its code, registry and guide
// disagree, or fails when they agree.
func TestCheckVocabularyFindsEveryDisagreement(t *testing.T) {
	// Without the template's own kinds, whose call sites are not in this small app.
	var templates []decision.Reason
	for _, definition := range decision.TemplateKinds() {
		templates = append(append(templates, definition.Notable...), definition.Routine...)
	}

	sound := decision.Definition{Kind: "price_kept", Meaning: "A price was not changed.", Notable: []decision.Reason{"not_cheaper"}, Routine: []decision.Reason{"same_price"}}
	unused, twice := sound, sound
	unused.Notable = append([]decision.Reason{"never_given"}, sound.Notable...)
	twice.Notable = append([]decision.Reason{"same_price"}, sound.Notable...)

	for name, test := range map[string]struct {
		code, guide string
		kind        decision.Definition
		want        string
	}{
		"in agreement":        {soundCode, soundGuide, sound, ""},
		"reason not listed":   {strings.Replace(soundCode, `"not_cheaper"`, `"not_known"`, 1), soundGuide, sound, "which is not registered"},
		"reason from data":    {strings.Replace(soundCode, `"not_cheaper"`, `reason`, 1), soundGuide, sound, "not a lower_snake_case literal"},
		"unknown kind":        {strings.Replace(soundCode, "New(shop.PriceKept", "New(shop.PriceLost", 1), soundGuide, sound, "PriceLost is not a constant"},
		"reserved fact":       {strings.Replace(soundCode, `"old_price"`, `"email"`, 1), soundGuide, sound, `"email" cannot name a fact`},
		"nothing gives it":    {soundCode, soundGuide, unused, `"never_given", which nothing gives`},
		"both classes":        {soundCode, soundGuide, twice, "is both routine and notable"},
		"wrong column":        {soundCode, strings.Replace(soundGuide, "| `same_price` |", "`same_price` | |", 1), sound, "in the column of the routine ones"},
		"gone from the code":  {soundCode, strings.Replace(soundGuide, "`not_cheaper`", "`not_cheaper`, `old_reason`", 1), sound, `"old_reason" among the notable reasons`},
		"kind not in guide":   {soundCode, strings.Replace(soundGuide, "price_kept", "price_lost", 1), sound, "no row for price_kept"},
		"no table in a guide": {soundCode, "nothing", sound, "no table is marked"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for file, text := range map[string]string{"internal/app/work.go": test.code, "guide.md": test.guide} {
				path := filepath.Join(root, file)
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			decision.Configure(decision.Config{Kinds: []decision.Definition{test.kind}, Without: templates})
			t.Cleanup(func() { decision.Configure(decision.Config{}) })

			found := &failures{TB: t}
			decisiontest.CheckVocabulary(found, decisiontest.Sources{Root: root, Dirs: []string{"internal"}, Guides: []string{"guide.md"}})

			all := strings.Join(found.reported, "\n")
			if test.want == "" && all != "" || !strings.Contains(all, test.want) {
				t.Errorf("reported %q, want %q", all, test.want)
			}
		})
	}
}

// Hypothesis: the test helpers accept a note that differs, or miss one.
func TestWant(t *testing.T) {
	ctx, recorded := decisiontest.Record(t.Context())

	decision.Record(ctx, decision.New(decision.Blocked, "another_plan_pending", decision.Name("plan_id", "pro")), decision.New(decision.Blocked, "rate_limited"))
	decisiontest.Want(t, recorded.Notes(), "blocked another_plan_pending plan_id=pro", "blocked rate_limited")
	decisiontest.WantOne(t, recorded.Notes(), "blocked rate_limited")

	found := &failures{TB: t}
	decisiontest.Want(found, recorded.Notes(), "blocked another_plan_pending plan_id=free", "blocked")
	decisiontest.WantOne(found, recorded.Notes(), "blocked origin_not_allowed")

	if len(found.reported) != 3 {
		t.Errorf("reported %q, want three failures", found.reported)
	}
}
