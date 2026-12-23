package guidetest_test

import (
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/guidetest"
)

// placesLogging writes the request line the way the template does: through a
// variable, a list of optional fields, and functions that return some.
const placesLogging = `package middleware

func RequestLogging() {
	attributes := append([]any{"method", r.Method}, routeAttributes(r)...)
	attributes = append(attributes, "status", status, slog.Int("size", size))

	for _, field := range []struct{ key, value string }{
		{"problem_code", facts.ProblemCode},
		{"limiter", facts.Limiter},
	} {
		attributes = append(attributes, field.key, field.value)
	}

	attributes = append(attributes, recorder.Totals()...)

	slog.InfoContext(ctx, "http request", attributes...)
}

func routeAttributes(r *http.Request) []any {
	return []any{"route", route}
}

func Handle(record slog.Record) {
	record.AddAttrs(slog.String("trace_id", id))
}
`

// placesCode has, beside what it records, the same words in other places: a
// limiter in a metric's label, a refused key as a decision, a table called sessions.
const placesCode = `package app

const waitRetry telemetry.WaitReason = "retry"

func (r *Recorder) Totals() []any {
	var attrs []any

	attrs = append(attrs, totalsGroup("decisions", kinds))

	return attrs
}

func run() {
	telemetry.RunJob(ctx, "sync feeds", work)
	telemetry.Phase(ctx, "fetch feeds", fetch)
	span.SetAttributes(attribute.Int("feed.count", 3), semconv.HTTPRequestMethodKey.String("GET"))
	span.SetAttributes(semconv.ErrorTypeKey.String("panic"))

	return api.Error(409, "api_key_revoked", "", "")
}

func refuse() {
	decision.Record(ctx, decision.New(decision.CredentialRejected, "api_key_revoked"))
	decision.Record(ctx, decision.New(decision.CredentialRejected, "refresh_cookie_missing"))
	db.Exec("sessions")
	log.Info("other line", "limiter", name)
}

func count() {
	telemetry.Counter("refused", "Refused").Add(ctx, 1, metric.WithAttributes(attribute.String("limiter", name)))
}
`

func placesGuide() string {
	return guideOf(map[string]string{
		guidetest.TableRoots:      "| `sync feeds` | x |",
		guidetest.TableSpans:      "| `fetch feeds` | x |",
		guidetest.TableAttributes: "| `feed.count`, `http.request.method`, `error.type` | x | app |",
		guidetest.TableLine:       "| `time`, `trace_id` | x |\n| `method`, `route`, `status`, `size`, `problem_code`, `limiter`, `decisions` | x |",
		guidetest.TableProblems:   "| `api_key_revoked` | x |",
		guidetest.TableWaits:      "| `retry` | x |",
		guidetest.TableMetrics:    "| `refused` | x | `limiter` |",
		guidetest.TableErrorKinds: "| `panic` | x |",
	})
}

// Hypothesis: a documented name that is no longer recorded passes, because the
// same word is somewhere else in the code. Each case leaves the word there.
func TestCheckWantsANameRecordedInItsOwnPlace(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct{ old, changed, want string }{
		"in agreement":                    {"unused", "unused", ""},
		"field gone from the line":        {"\t\t{\"limiter\", facts.Limiter},\n", "", `the table request-line has "limiter", which nothing records`},
		"field of a function gone":        {`[]any{"route", route}`, `nil`, `the table request-line has "route"`},
		"attribute of the line gone":      {`, slog.Int("size", size)`, "", `the table request-line has "size"`},
		"totals no longer on the line":    {"\tattributes = append(attributes, recorder.Totals()...)\n", "", `the table request-line has "decisions"`},
		"problem code changed":            {`409, "api_key_revoked"`, `409, "bad_request"`, `the table problem-codes has "api_key_revoked", which nothing records`},
		"reason among the codes":          {"| `api_key_revoked` | x |", "| `api_key_revoked`, `refresh_cookie_missing` | x |", `the table problem-codes has "refresh_cookie_missing", which nothing records`},
		"table's name among the codes":    {"| `api_key_revoked` | x |", "| `api_key_revoked`, `sessions` | x |", `the table problem-codes has "sessions", which nothing records`},
		"label among the span attributes": {"`feed.count`, ", "`feed.count`, `limiter`, ", `the table span-attributes has "limiter"`},
		"semconv attribute gone":          {`, semconv.HTTPRequestMethodKey.String("GET")`, "", `the table span-attributes has "http.request.method"`},
		"semconv attribute not in guide":  {"`http.request.method`, ", "", `"httprequestmethod" is recorded and not in the table span-attributes`},
		"job among the spans":             {"| `fetch feeds` | x |", "| `fetch feeds`, `sync feeds` | x |", `the table spans has "sync feeds"`},
		"no request line":                 {`"http request"`, `"request"`, `writes the line "http request"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			change := strings.NewReplacer(test.old, test.changed)
			all := check(t, change.Replace(placesCode), change.Replace(placesLogging), change.Replace(placesGuide()), guidetest.Guide{})

			if test.want == "" && all != "" || !strings.Contains(all, test.want) {
				t.Errorf("reported %q, want %q", all, test.want)
			}
		})
	}
}

// Hypothesis: an app cannot name a helper of its own or a name Check cannot see, or
// a name given as Elsewhere passes in another table or when the code lost it.
func TestCheckTakesWhatTheAppNames(t *testing.T) {
	t.Parallel()

	code := strings.Replace(placesCode, "func count()", "func more() {\n\tannotate(ctx, \"feed.pages\", 2)\n\tcollect(\"feed.parts\")\n}\n\nfunc count()", 1)
	guide := strings.Replace(placesGuide(), "`feed.count`, ", "`feed.count`, `feed.pages`, `feed.parts`, ", 1)
	with := guidetest.Guide{
		AttributeCalls: map[string]int{"annotate": 1},
		Elsewhere:      map[string][]string{guidetest.TableAttributes: {"feed.parts"}, guidetest.TableSpans: {"sessions"}},
	}

	if all := check(t, code, placesLogging, guide, with); all != "" {
		t.Errorf("reported %q, want nothing", all)
	}

	const gone = `the table span-attributes has "feed.parts", which nothing records`

	if all := check(t, strings.Replace(code, `"feed.parts"`, "part", 1), placesLogging, guide, with); all != gone {
		t.Errorf("reported %q, want %q", all, gone)
	}

	other := strings.Replace(guide, "`api_key_revoked`", "`api_key_revoked`, `sessions`", 1)
	if all := check(t, code, placesLogging, other, with); !strings.Contains(all, `problem-codes has "sessions"`) {
		t.Errorf("reported %q, want the word of another table", all)
	}
}
