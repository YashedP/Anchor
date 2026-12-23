//nolint:testpackage // Reaches the private gate and error kinds.
package service

import (
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
)

// Hypothesis: an outage with thousands of failing items grows the gate without
// end, or once it is full every further item writes at every tick.
func TestRepeatGateStaysBounded(t *testing.T) {
	t.Parallel()

	var gate repeatGate

	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	spoken := 0

	for tick := range 3 {
		for item := range maxRepeats + 500 {
			if _, ok := gate.allow(strconv.Itoa(item), "timeout", now.Add(time.Duration(tick)*time.Minute), repeatInterval); ok {
				spoken++
			}
		}
	}

	if spoken != maxRepeats+1 || len(gate.items) != maxRepeats+1 {
		t.Errorf("spoke %d times and holds %d items, want %d of both", spoken, len(gate.items), maxRepeats+1)
	}

	// Items nobody asks about any more make room.
	if _, ok := gate.allow("later", "timeout", now.Add(3*time.Hour), repeatInterval); !ok || len(gate.items) != 1 {
		t.Errorf("a new item after the outage was not told apart; %d items held", len(gate.items))
	}
}

// Hypothesis: an item that starts to fail for another reason says nothing for up
// to an hour, or one whose reasons take turns writes at every tick.
func TestRepeatGateSpacesEachKindByItself(t *testing.T) {
	t.Parallel()

	var gate repeatGate

	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	spoken := map[string]int{}

	for tick := range 60 {
		kind := "sqlite_busy"
		if tick%2 == 1 {
			kind = "invalid_schedule"
		}

		if _, ok := gate.allow("item", kind, now.Add(time.Duration(tick)*time.Second), repeatInterval); ok {
			spoken[kind]++
		}
	}

	if spoken["sqlite_busy"] != 1 || spoken["invalid_schedule"] != 1 {
		t.Errorf("spoken = %v, want each kind once", spoken)
	}

	if unsaid, ok := gate.allow("item", "sqlite_busy", now.Add(repeatInterval), repeatInterval); !ok || unsaid != 29 {
		t.Errorf("after an hour: spoke %t with %d repeats, want 29", ok, unsaid)
	}

	if since, ok := gate.clear("item"); !ok || !since.Equal(now) || gate.known("item", "sqlite_busy") {
		t.Errorf("clear() = %v, %t, want the first failure and nothing left", since, ok)
	}
}

// Hypothesis: marking a failure as logged changes what callers see in it.
func TestLoggedErrorReadsAsItsCause(t *testing.T) {
	t.Parallel()

	cause := fmt.Errorf("retry delivery: %w", repository.ErrNotificationConflict)
	marked := &loggedError{err: cause}

	if marked.Error() != cause.Error() || !errors.Is(marked, repository.ErrNotificationConflict) {
		t.Errorf("marked = %v", marked)
	}

	if !FailureLogged(fmt.Errorf("outer: %w", marked)) || FailureLogged(cause) {
		t.Error("FailureLogged() does not tell a logged failure from another")
	}

	if marked.ErrorType() != "notification_conflict" {
		t.Errorf("ErrorType() = %q", marked.ErrorType())
	}
}

// Hypothesis: the rule named beside a retry is not the one that set its delay.
func TestRetryRuleNamesWhatSetTheDelay(t *testing.T) {
	t.Parallel()

	const delivery = "delivery-1"

	for name, test := range map[string]struct {
		err     error
		attempt int
		want    string
	}{
		"first failure":             {pushover.ErrTemporary, 1, "backoff"},
		"rate limit without a time": {pushover.ErrRateLimited, 1, "backoff"},
		"quota":                     {pushover.ErrQuotaExhausted, 1, "quota"},
	} {
		if got := failureRetryRule(test.err, delivery, test.attempt); got != test.want {
			t.Errorf("%s: rule = %q, want %q", name, got, test.want)
		}
	}
}
