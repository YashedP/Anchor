package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	"github.com/YashedP/go-boilerplate/internal/decision"
)

// contentProblems collects what could not be read of a set of content files, by
// file name. The files are the app's own.
type contentProblems struct {
	unreadable, frontMatter, dates []string
	// reason and metaReason are the last error of each kind.
	reason, metaReason error
}

// record notes on the request what was left out. It writes no line: every request
// reads the files again, so a broken file would write one each time (contentLog).
func (p *contentProblems) record(ctx context.Context, content string) {
	of := decision.Name("content", content)

	if len(p.unreadable) > 0 {
		decision.Record(ctx, decision.New(decision.RecordSetAside, "post_unreadable", of,
			decision.Int("count", len(p.unreadable)), decision.ID("file", p.unreadable[0])))
	}

	if len(p.frontMatter) > 0 {
		decision.Record(ctx, decision.New(decision.RecordSetAside, "front_matter_unreadable", of,
			decision.Int("count", len(p.frontMatter)), decision.ID("file", p.frontMatter[0])))
	}

	if len(p.dates) > 0 {
		decision.Record(ctx, decision.New(decision.RecordSetAside, "date_unreadable", of,
			decision.Int("count", len(p.dates)), decision.ID("file", p.dates[0])))
	}
}

// contentLog names the files with a problem, once for as long as the list stays
// the same.
type contentLog struct {
	mu                  sync.Mutex
	leftOut, incomplete string
}

func (l *contentLog) write(ctx context.Context, content string, problems contentProblems) {
	leftOut := strings.Join(problems.unreadable, ", ")
	incomplete := strings.Join(append(problems.frontMatter, problems.dates...), ", ")

	l.mu.Lock()
	leftOutChanged, incompleteChanged := leftOut != l.leftOut, incomplete != l.incomplete
	l.leftOut, l.incomplete = leftOut, incomplete
	l.mu.Unlock()

	if leftOutChanged && leftOut != "" {
		slog.WarnContext(ctx, "content not loaded", "content", content, "count", len(problems.unreadable), "files", leftOut, "error", problems.reason)
	}

	if incompleteChanged && incomplete != "" {
		attributes := []any{"content", content, "count", len(problems.frontMatter) + len(problems.dates), "files", incomplete}
		if problems.metaReason != nil {
			attributes = append(attributes, "error", problems.metaReason)
		}

		slog.WarnContext(ctx, "content metadata not read", attributes...)
	}
}
