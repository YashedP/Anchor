package guidetest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/guidetest"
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

const soundCode = `package app

const jobName = "sync feeds"

const waitRetry telemetry.WaitReason = "retry"

func run() {
	telemetry.RunJob(ctx, jobName, work)
	telemetry.Phase(ctx, "fetch feeds", fetch)
	tell(w, "feed_gone")
	span.SetAttributes(attribute.Int("feed.count", 3))
	return api.Error(404, "feed_not_found", "", "")
}

func count() {
	telemetry.Counter("feeds.read", "Feeds").Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

func connectionErrorKind() string { return "dns" }
`

// guide is a guide that agrees with soundCode.
func guide() string {
	var text strings.Builder

	for name, rows := range map[string]string{
		guidetest.TableRoots:      "| `sync feeds` | x |\n| `<METHOD> <route>` | x |",
		guidetest.TableSpans:      "| `fetch feeds` | x |",
		guidetest.TableAttributes: "| `feed.count` | x | app |\n| `http.x` | x | library |",
		guidetest.TableLine:       "| `status` | x |",
		guidetest.TableProblems:   "| `feed_not_found`, `feed_gone` | x |",
		guidetest.TableWaits:      "| `retry` | x |",
		guidetest.TableMetrics:    "| `feeds.read` | x | `outcome` |",
		guidetest.TableErrorKinds: "| `dns` | x |",
	} {
		fmt.Fprintf(&text, "<!-- table: %s -->\n\n| a | b |\n| --- | --- |\n%s\n\nText.\n\n", name, rows)
	}

	return text.String()
}

// Hypothesis: the check an app relies on passes when its guide and code disagree,
// or fails when they agree.
func TestCheckFindsEveryDisagreement(t *testing.T) {
	t.Parallel()

	const logging = "package middleware\n\nfunc RequestLogging() { log(\"http request\", \"status\", 1) }\n"

	for name, test := range map[string]struct{ old, changed, want string }{
		"in agreement":        {"unused", "unused", ""},
		"job not in guide":    {`"sync feeds"`, `"sync all"`, `"sync all" is recorded and not in the table trace-roots`},
		"span gone from code": {`"fetch feeds"`, `"get feeds"`, `the table spans has "fetch feeds"`},
		"attribute":           {`"feed.count"`, `"feed.total"`, `"feed.total" is recorded and not in the table span-attributes`},
		"problem":             {`"feed_not_found"`, `"no_feed"`, `"no_feed" is recorded and not in the table problem-codes`},
		"own helper":          {`"feed_gone"`, `"feed_lost"`, `"feed_lost" is recorded and not in the table problem-codes`},
		"wait":                {`"retry"`, `"backoff"`, `"backoff" is recorded and not in the table wait-reasons`},
		"label":               {`"outcome"`, `"result"`, `the metric "feeds.read" has the labels [result]`},
		"error kind":          {`"dns"`, `"name"`, `"name" is recorded and not in the table error-kinds`},
		"request line":        {`"status"`, `"code"`, `"code" is recorded and not in the table request-line`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			for file, text := range map[string]string{
				"internal/app/run.go":            strings.NewReplacer(test.old, test.changed).Replace(soundCode),
				"internal/middleware/logging.go": strings.NewReplacer(test.old, test.changed).Replace(logging),
				"guide.md":                       guide(),
			} {
				path := filepath.Join(root, file)
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			found := &failures{TB: t}
			guidetest.Check(found, guidetest.Guide{
				Root: root, Dirs: []string{"internal"}, Files: []string{"guide.md"}, ProblemCalls: map[string]int{"tell": 1},
			})

			all := strings.Join(found.reported, "\n")
			if test.want == "" && all != "" || !strings.Contains(all, test.want) {
				t.Errorf("reported %q, want %q", all, test.want)
			}
		})
	}
}
