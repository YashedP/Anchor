//nolint:testpackage // Reaches the private times.
package service

import (
	"strconv"
	"testing"
	"time"
)

// Hypothesis: deliveries that are canceled before they are sent fill the memory for
// ever, or keep the times of new ones out.
func TestQueuedTimesStayBounded(t *testing.T) {
	t.Parallel()

	var (
		times queuedTimes
		now   = time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	)

	for i := range maxQueuedTimes + 1 {
		times.add(strconv.Itoa(i), now)
	}

	if _, known := times.since(strconv.Itoa(maxQueuedTimes), now); known || len(times.times) != maxQueuedTimes {
		t.Fatalf("%d times are kept, want at most %d", len(times.times), maxQueuedTimes)
	}

	later := now.Add(queuedTimeKept + time.Second)
	times.add("later", later)

	if waited, known := times.since("later", later.Add(1360*time.Millisecond)); !known || waited != 1360*time.Millisecond {
		t.Errorf("since() = %v, %v", waited, known)
	}

	if len(times.times) != 1 {
		t.Errorf("%d times are kept, want only the new one", len(times.times))
	}

	times.forget("later")

	if _, known := times.since("later", later); known {
		t.Error("a forgotten delivery is still known")
	}
}
