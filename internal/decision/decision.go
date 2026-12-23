// Package decision records the choices that are not errors and still change what
// a request or a job ends up doing: why a credential was refused, why an event
// was ignored, why a record was left out (docs/features/logging.md,
// "Decisions"). Failures travel as errors and are not decisions.
//
// An app names its own kinds and reasons with Configure. The template's are in
// template.go. The package imports nothing of the app's but telemetry, so every
// layer can use it.
package decision

import (
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
)

// Kind is what sort of choice was made. The list is closed (Configure), because
// a kind is a metric label and a search for one must find the same thing
// everywhere. Declare each as a constant named like its value: EventIgnored for
// "event_ignored".
type Kind string

// Reason says which rule made the choice: a lower_snake_case phrase written as
// a literal at the call site and registered with its kind, never built from
// data. Changing values are facts.
type Reason string

const (
	// maxFacts bounds the facts of one note, maxText the length of one text.
	maxFacts = 12
	maxText  = 80
	maxPath  = 200
	maxName  = 61
	// maxNotes bounds the notes a value carries to the code that records them.
	maxNotes = 100

	unusual = "unusual"
)

// Fact is one value of a note. Its key is a lower_snake_case constant. A fact
// under a key that cannot be used (ReservedKey) is left out.
type Fact struct {
	key   string
	value attribute.Value
}

// ReservedKey reports a key no fact may have: every line has the field already,
// or the logger of some apps takes the value for an e-mail address.
func ReservedKey(key string) bool {
	return slices.Contains([]string{
		"time", "level", "msg", "service", "env", "trace_id", "span_id", "kind", "reason", "to", "email",
	}, key)
}

// ValidName reports whether name can name a kind, a reason or a fact:
// lower_snake_case, starting with a letter, of at most 61 characters.
func ValidName(name string) bool {
	if name == "" || len(name) > maxName || name[0] < 'a' || name[0] > 'z' {
		return false
	}

	return !strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	})
}

func newFact(key string, value attribute.Value) Fact {
	if !ValidName(key) || ReservedKey(key) {
		return Fact{}
	}

	return Fact{key: key, value: value}
}

// Int is a number: a page, a count, a total.
func Int(key string, value int) Fact {
	return newFact(key, attribute.IntValue(value))
}

// Float is a number with a fraction: a score, a threshold.
func Float(key string, value float64) Fact {
	return newFact(key, attribute.Float64Value(value))
}

// Bool is a yes or no.
func Bool(key string, value bool) Fact {
	return newFact(key, attribute.BoolValue(value))
}

// Seconds is a length of time, in whole seconds.
func Seconds(key string, value time.Duration) Fact {
	return Int(key, int(value/time.Second))
}

// Time is a moment.
func Time(key string, value time.Time) Fact {
	return newFact(key, attribute.StringValue(value.UTC().Format(time.RFC3339)))
}

// Name is a word the code chose, such as a method, a source or an outcome.
// Never pass text from outside: no title, address, e-mail or error text. A value
// with an @ is recorded as "unusual".
func Name(key, value string) Fact {
	if strings.Contains(value, "@") {
		value = unusual
	}

	return newFact(key, attribute.StringValue(cut(value, maxText)))
}

// Path is the host and path of a URL, without its user info, query string and
// fragment. Do not use it for an address whose path holds a credential or a
// personal identifier.
func Path(key, rawURL string) Fact {
	text := "unreadable"
	if parsed, err := url.Parse(rawURL); err == nil {
		text = strings.ToLower(parsed.Hostname()) + parsed.EscapedPath()
	}

	return newFact(key, attribute.StringValue(cut(text, maxPath)))
}

// ID is an identifier, which may be another party's. One that does not look
// like an identifier is recorded as "unusual", so no text gets in this way. A
// token looks like an identifier: never pass a credential.
func ID(key, value string) Fact {
	if value == "" || len(value) > maxText || strings.ContainsFunc(value, notIDRune) {
		value = unusual
	}

	return newFact(key, attribute.StringValue(value))
}

func notIDRune(r rune) bool {
	if r >= utf8.RuneSelf {
		return true
	}

	letterOrDigit := r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'

	return !letterOrDigit && !strings.ContainsRune("-_.:", r)
}

// cut shortens text to limit bytes and drops invalid UTF-8, which would make the
// trace exporter refuse the whole batch.
func cut(text string, limit int) string {
	return strings.ToValidUTF8(text[:min(len(text), limit)], "")
}

// String is "key=value".
func (f Fact) String() string {
	return f.key + "=" + f.value.String()
}

// Note is one choice.
type Note struct {
	Kind   Kind
	Reason Reason
	Facts  []Fact

	loggedElsewhere bool
}

// New makes a note. Prefer one note with a count over one note per record.
func New(kind Kind, reason Reason, facts ...Fact) Note {
	kept := make([]Fact, 0, min(len(facts), maxFacts))

	for _, fact := range facts {
		if fact.key != "" && len(kept) < maxFacts {
			kept = append(kept, fact)
		}
	}

	return Note{Kind: kind, Reason: reason, Facts: kept}
}

// LoggedElsewhere is the note for a choice that has a line of its own already,
// one that can hold more, such as an error's text. The note is counted and put
// on the span like any other and writes no second line.
func (n Note) LoggedElsewhere() Note {
	n.loggedElsewhere = true

	return n
}

// Fact is the text of the fact called key, "" when the note has none.
func (n Note) Fact(key string) string {
	for _, fact := range n.Facts {
		if fact.key == key {
			return fact.value.String()
		}
	}

	return ""
}

// Notes are the choices of a function that has no context, carried on the value
// it returns to the code that records them. The zero value is ready to use.
type Notes []Note

// Add appends a note. Past a fixed number it drops them, so a loop cannot grow
// the list without bound.
func (n *Notes) Add(kind Kind, reason Reason, facts ...Fact) {
	if len(*n) < maxNotes {
		*n = append(*n, New(kind, reason, facts...))
	}
}

// AddOnce is Add for a choice worth saying once however often it is made: the
// first one is kept.
func (n *Notes) AddOnce(kind Kind, reason Reason, facts ...Fact) {
	for _, note := range *n {
		if note.Kind == kind && note.Reason == reason {
			return
		}
	}

	n.Add(kind, reason, facts...)
}

// AddCount is Add for records counted one by one: nothing happens when none was.
func (n *Notes) AddCount(kind Kind, reason Reason, count int, facts ...Fact) {
	if count > 0 {
		n.Add(kind, reason, append([]Fact{Int("count", count)}, facts...)...)
	}
}
