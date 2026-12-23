package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/YashedP/Anchor/internal/logger/logtext"
	"github.com/YashedP/Anchor/internal/metrics"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const (
	backlogInterval = time.Minute
	backlogTimeout  = 5 * time.Second
	backlogMeter    = "backlog_meter"
)

// MeasureBacklog puts how much waits, and since when, in the backlog metrics. It
// only reads, once a minute, and leaves no trace. Its failure stops nothing, so it
// is a warning, at most once an hour; the metrics then keep their last values.
func (w *Workers) MeasureBacklog(ctx context.Context) error {
	limited, cancel := context.WithTimeout(ctx, backlogTimeout)
	defer cancel()

	now := timestamp.From(w.clock.Now())

	queues, err := w.repo.Backlog(limited, now)
	if err != nil {
		if repeats, ok := w.repeats.allow("loop:"+backlogMeter, "", now.Time, repeatInterval); ok && !interrupted(ctx) {
			slog.WarnContext(ctx, "Anchor backlog not measured",
				"repeats", repeats, "error_kind", workErrorKind(err), "error", logtext.Error(err))
		}

		return nil
	}

	w.repeats.clear("loop:" + backlogMeter)

	found := make(map[string]repository.QueueBacklog, len(queues))
	for _, queue := range queues {
		found[queue.Queue] = queue
	}

	for _, name := range repository.BacklogQueues() {
		oldest := time.Duration(0)
		if since := found[name].Oldest; since != nil {
			oldest = now.Sub(since.Time)
		}

		metrics.Backlog(ctx, name, found[name].Waiting, oldest)
	}

	return nil
}
