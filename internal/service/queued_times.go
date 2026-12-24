package service

import (
	"sync"
	"time"
)

const (
	// maxQueuedTimes is how many waiting deliveries are remembered at once.
	maxQueuedTimes = 1000
	// queuedTimeKept is after how long one may be forgotten to make room: it was
	// canceled, or the seconds of its row are exact enough.
	queuedTimeKept = time.Hour
)

// queuedTimes remembers to the millisecond when this process queued a delivery. Its
// row has whole seconds, which cannot say how long a wait of one or two was. It is
// for lines and spans alone: nothing is decided by it.
type queuedTimes struct {
	mu    sync.Mutex
	times map[string]time.Time
}

func (q *queuedTimes) add(deliveryID string, at time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.times) >= maxQueuedTimes {
		for id, queued := range q.times {
			if at.Sub(queued) > queuedTimeKept {
				delete(q.times, id)
			}
		}
	}

	if len(q.times) >= maxQueuedTimes {
		return
	}

	if q.times == nil {
		q.times = map[string]time.Time{}
	}

	q.times[deliveryID] = at
}

// since is how long ago the delivery was queued, or false when another process
// queued it, such as the one before a restart.
func (q *queuedTimes) since(deliveryID string, now time.Time) (time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	at, ok := q.times[deliveryID]

	return max(0, now.Sub(at)), ok
}

func (q *queuedTimes) forget(deliveryID string) {
	q.mu.Lock()
	defer q.mu.Unlock()

	delete(q.times, deliveryID)
}
