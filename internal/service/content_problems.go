package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	"github.com/YashedP/Anchor/internal/decision"
)

// contentProblems collects what could not be read of a set of content files, by
// file name. The files are the app's own.
type contentProblems struct {
	frontMatter []string
	// metaReason is the last error.
	metaReason error
}

// record notes on the request what was left out. It writes no line: every request
// reads the files again, so a broken file would write one each time (contentLog).
func (p *contentProblems) record(ctx context.Context, content string) {
	if len(p.frontMatter) > 0 {
		decision.Record(ctx, decision.New(decision.RecordSetAside, "front_matter_unreadable", decision.Name("content", content),
			decision.Int("count", len(p.frontMatter)), decision.ID("file", p.frontMatter[0])))
	}
}

// contentLog names the files with a problem, once for as long as the list stays
// the same.
type contentLog struct {
	mu         sync.Mutex
	incomplete string
}

func (l *contentLog) write(ctx context.Context, content string, problems contentProblems) {
	incomplete := strings.Join(problems.frontMatter, ", ")

	l.mu.Lock()
	changed := incomplete != l.incomplete
	l.incomplete = incomplete
	l.mu.Unlock()

	if changed && incomplete != "" {
		slog.WarnContext(ctx, "content metadata not read",
			"content", content, "count", len(problems.frontMatter), "files", incomplete, "error", problems.metaReason)
	}
}
