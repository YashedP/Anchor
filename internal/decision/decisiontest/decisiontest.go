// Package decisiontest catches the choices recorded during a test, and holds an
// app's call sites, registry and guide together.
package decisiontest

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/decision"
)

// Recorded is what was recorded with the context Record returned.
type Recorded struct {
	mu    sync.Mutex
	notes decision.Notes
}

// Record returns a context whose choices are kept.
func Record(ctx context.Context) (context.Context, *Recorded) {
	recorded := &Recorded{}

	return decision.WithObserver(ctx, func(note decision.Note) {
		recorded.mu.Lock()
		defer recorded.mu.Unlock()

		recorded.notes = append(recorded.notes, note)
	}), recorded
}

// Notes returns the choices so far.
func (r *Recorded) Notes() decision.Notes {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append(decision.Notes(nil), r.notes...)
}

// Want fails the test unless notes hold exactly want, in order, each written as
// "kind reason fact=value fact=value". Facts left out are not compared.
func Want(tb testing.TB, notes decision.Notes, want ...string) {
	tb.Helper()

	if len(notes) != len(want) {
		tb.Fatalf("recorded %d decisions, want %d:\n%s", len(notes), len(want), text(notes))
	}

	for i, note := range notes {
		if !matches(note, want[i]) {
			tb.Errorf("decision %d is not %q:\n%s", i, want[i], text(notes))
		}
	}
}

// WantOne fails the test unless one of notes matches want, written as for Want.
func WantOne(tb testing.TB, notes decision.Notes, want string) {
	tb.Helper()

	for _, note := range notes {
		if matches(note, want) {
			return
		}
	}

	tb.Errorf("no decision is %q:\n%s", want, text(notes))
}

func matches(note decision.Note, want string) bool {
	const named = 2 // The kind and the reason.

	words := strings.Fields(want)
	if len(words) < named || words[0] != string(note.Kind) || words[1] != string(note.Reason) {
		return false
	}

	for _, fact := range words[named:] {
		key, value, _ := strings.Cut(fact, "=")
		if note.Fact(key) != value {
			return false
		}
	}

	return true
}

func text(notes decision.Notes) string {
	var out strings.Builder

	for _, note := range notes {
		out.WriteString("  " + string(note.Kind) + " " + string(note.Reason))

		for _, fact := range note.Facts {
			out.WriteString(" " + fact.String())
		}

		out.WriteString("\n")
	}

	return out.String()
}
