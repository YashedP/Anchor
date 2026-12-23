package decision

import (
	"slices"
	"sync"
	"sync/atomic"
)

const (
	defaultMessage = "decision"
	defaultMetric  = "decisions"
	// otherLabel is counted for a label value that was not registered.
	otherLabel = "other"

	// UnregisteredKind stands in for a kind nobody registered, and
	// UnregisteredReason for such a reason, so nothing built from data can reach
	// a metric or a total. Seeing one means that a call site and the registry
	// disagree (decisiontest.CheckVocabulary finds which).
	UnregisteredKind   Kind   = "unregistered"
	UnregisteredReason Reason = "unregistered"
)

// Definition is one kind with its reasons.
//
// A routine reason is the expected outcome of healthy work. It is counted and
// put on the trace, and has no log line: written out, thousands an hour would
// say that nothing is wrong and bury the others. To class a new reason, ask
// whether a person investigating a problem would want the line. When in doubt it
// is notable. A routine reason belongs to one kind only, because the totals of
// routine choices are named by reason alone.
type Definition struct {
	Kind Kind
	// Meaning is one sentence.
	Meaning string
	Notable []Reason
	Routine []Reason
}

// Config is what an app sets up once.
type Config struct {
	// Message is the fixed text of every note's log line and the name of its span
	// event. The default is "decision".
	Message string
	// Metric is the name of the counter. The default is "decisions".
	Metric string
	// Kinds are the app's own, added to the template's (TemplateKinds). For a kind
	// the template has too, list only the reasons the app adds; a Meaning replaces
	// the template's.
	Kinds []Definition
	// Without takes reasons of the template's out, for the parts an app removed.
	Without []Reason
	// Label is one more label of the metric, such as "platform", or empty. Its value
	// is the fact with that key, from With or from the note, when it is one of
	// LabelValues, and "other" when it is not.
	Label       string
	LabelValues []string
}

// registry is a Config, ready to look things up in. It never changes.
type registry struct {
	message, metric string
	label           string
	labelValues     map[string]bool
	definitions     []Definition
	// routine has every registered reason, and whether it is routine.
	routine map[Kind]map[Reason]bool
}

//nolint:gochecknoglobals // Set once at start-up, like the logger and the meter it writes to.
var (
	configured atomic.Pointer[registry]
	unset      = sync.OnceValue(func() *registry { return newRegistry(Config{}) })
)

// Configure sets the app's vocabulary. Call it once at start-up, in every
// binary, before anything is recorded. Without it the template's kinds alone are
// known.
func Configure(config Config) {
	configured.Store(newRegistry(config))
}

func current() *registry {
	if found := configured.Load(); found != nil {
		return found
	}

	return unset()
}

func newRegistry(config Config) *registry {
	made := &registry{
		message:     config.Message,
		metric:      config.Metric,
		label:       config.Label,
		labelValues: make(map[string]bool, len(config.LabelValues)),
		routine:     map[Kind]map[Reason]bool{},
	}

	if made.message == "" {
		made.message = defaultMessage
	}

	if made.metric == "" {
		made.metric = defaultMetric
	}

	for _, value := range config.LabelValues {
		made.labelValues[value] = true
	}

	for _, definition := range TemplateKinds() {
		definition.Notable = without(definition.Notable, config.Without)
		definition.Routine = without(definition.Routine, config.Without)

		if len(definition.Notable)+len(definition.Routine) > 0 {
			made.add(definition)
		}
	}

	for _, definition := range config.Kinds {
		made.add(definition)
	}

	return made
}

func without(reasons, removed []Reason) []Reason {
	return slices.DeleteFunc(slices.Clone(reasons), func(reason Reason) bool { return slices.Contains(removed, reason) })
}

func (r *registry) add(definition Definition) {
	definition.Notable, definition.Routine = slices.Clone(definition.Notable), slices.Clone(definition.Routine)

	at := slices.IndexFunc(r.definitions, func(d Definition) bool { return d.Kind == definition.Kind })
	if at < 0 {
		r.definitions = append(r.definitions, definition)
	} else {
		known := &r.definitions[at]
		known.Notable = append(known.Notable, definition.Notable...)
		known.Routine = append(known.Routine, definition.Routine...)

		if definition.Meaning != "" {
			known.Meaning = definition.Meaning
		}
	}

	if r.routine[definition.Kind] == nil {
		r.routine[definition.Kind] = map[Reason]bool{}
	}

	for _, reason := range definition.Notable {
		r.routine[definition.Kind][reason] = false
	}

	for _, reason := range definition.Routine {
		r.routine[definition.Kind][reason] = true
	}
}

// resolve replaces what is not registered with fixed words.
func (r *registry) resolve(note Note) Note {
	reasons, known := r.routine[note.Kind]
	if !known {
		note.Kind = UnregisteredKind
	}

	if _, known := reasons[note.Reason]; !known {
		note.Reason = UnregisteredReason
	}

	return note
}

// rank is a kind's place among the totals. An unregistered one is last.
func (r *registry) rank(kind Kind) int {
	at := slices.IndexFunc(r.definitions, func(d Definition) bool { return d.Kind == kind })
	if at < 0 {
		return len(r.definitions)
	}

	return at
}

func (r *registry) isRoutine(note Note) bool {
	return r.routine[note.Kind][note.Reason]
}

func (r *registry) labelValue(value string) string {
	if r.labelValues[value] {
		return value
	}

	return otherLabel
}

// Metric is the name of the counter and its labels.
func Metric() (name string, labels []string) {
	known := current()
	if known.label == "" {
		return known.metric, []string{"kind"}
	}

	return known.metric, []string{"kind", known.label}
}

// Definitions are the registered kinds and their reasons, in the order totals
// are shown.
func Definitions() []Definition {
	return slices.Clone(current().definitions)
}

// Kinds are the registered kinds, in the order totals are shown.
func Kinds() []Kind {
	definitions := current().definitions
	kinds := make([]Kind, len(definitions))

	for i, definition := range definitions {
		kinds[i] = definition.Kind
	}

	return kinds
}

// Routine reports whether a reason is registered as an expected outcome of
// healthy work.
func Routine(kind Kind, reason Reason) bool {
	return current().routine[kind][reason]
}
