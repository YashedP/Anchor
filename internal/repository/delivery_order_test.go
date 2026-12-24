package repository_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
)

// onEveryDatabase runs a test on SQLite, and on PostgreSQL when a server is given.
func onEveryDatabase(t *testing.T, test func(t *testing.T, database *sqlx.DB)) {
	t.Helper()

	for driver, open := range map[string]func(*testing.T) *sqlx.DB{
		"sqlite":   newRepositoryTestDB,
		"postgres": newPostgresRepositoryTestDB,
	} {
		t.Run(driver, func(t *testing.T) {
			t.Parallel()
			test(t, open(t))
		})
	}
}

// drain sends what is due, one delivery a run, and returns the titles in the order
// they were sent.
func (f *urgentDeliveryFixture) drain(t *testing.T) []string {
	t.Helper()

	start := len(f.titles)
	for {
		sent := len(f.titles)
		f.dispatch(t)

		if len(f.titles) == sent {
			return f.titles[start:]
		}
	}
}

// copyWithID stores a copy of a notification under another id.
func (f *urgentDeliveryFixture) copyWithID(t *testing.T, original *model.Notification, id, title string) {
	t.Helper()

	notification := *original
	notification.ID, notification.PublicID = id, uuid.NewString()

	notification.Title, notification.IdempotencyKey = title, &title
	if err := f.repo.CreateNotification(context.Background(), &notification); err != nil {
		t.Fatalf("CreateNotification(%s) error = %v", title, err)
	}
}

func numbered(prefix string, count int) []string {
	titles := make([]string, count)
	for index := range titles {
		titles[index] = prefix + strconv.Itoa(index)
	}

	return titles
}

// Hypothesis: notifications one caller creates one after another in the same second
// are sent in another order.
func TestBurstIsSentInCreationOrder(t *testing.T) {
	t.Parallel()

	onEveryDatabase(t, func(t *testing.T, database *sqlx.DB) {
		t.Helper()

		f := newUrgentDeliveryFixture(t, database)

		for round := range 25 {
			want := numbered(fmt.Sprintf("round-%d-", round), 12)
			for _, title := range want {
				f.notify(t, title, model.UrgencyRoutine, nil)
			}

			f.sweep(t)

			if got := f.drain(t); !slices.Equal(got, want) {
				t.Fatalf("round %d: sent %v, want %v", round, got, want)
			}

			f.clock.now = f.clock.now.Add(time.Minute)
		}
	})
}

// Hypothesis: a burst larger than the sweeper's batch is cut in a random place, so
// a late one is sent before an early one.
func TestBurstOverSeveralSweepsIsSentInCreationOrder(t *testing.T) {
	t.Parallel()

	onEveryDatabase(t, func(t *testing.T, database *sqlx.DB) {
		t.Helper()

		f := newUrgentDeliveryFixture(t, database)

		want := numbered("n-", 230)
		for _, title := range want {
			f.notify(t, title, model.UrgencyRoutine, nil)
		}

		for range 2 {
			f.sweep(t)
			f.drain(t)
			f.clock.now = f.clock.now.Add(10 * time.Second)
		}

		if !slices.Equal(f.titles, want) {
			t.Fatalf("sent %v, want creation order", f.titles)
		}
	})
}

// Hypothesis: ids made in one millisecond do not follow each other.
func TestBurstWithinOneMillisecondIsSentInCreationOrder(t *testing.T) {
	t.Parallel()

	onEveryDatabase(t, func(t *testing.T, database *sqlx.DB) {
		t.Helper()

		f := newUrgentDeliveryFixture(t, database)
		for round := range 25 {
			original := f.notify(t, fmt.Sprintf("round-%d-first", round), model.UrgencyRoutine, nil)

			want := numbered(fmt.Sprintf("round-%d-", round), 12)
			for index, id := range idsOfOneMillisecond(t, len(want)) {
				f.copyWithID(t, original, id, want[index])
			}

			f.sweep(t)

			if got := f.drain(t); !slices.Equal(got[1:], want) {
				t.Fatalf("round %d: sent %v, want %v", round, got[1:], want)
			}

			f.clock.now = f.clock.now.Add(time.Minute)
		}
	})
}

func idsOfOneMillisecond(t *testing.T, count int) []string {
	t.Helper()

	for range 1000 {
		ids := make([]string, count)
		for index := range ids {
			ids[index], _ = repository.NewNotificationID()
		}
		// The first 13 characters of a UUIDv7 are its millisecond.
		if ids[0][:13] == ids[count-1][:13] {
			return ids
		}
	}

	t.Fatal("no ids were made within one millisecond")

	return nil
}

// Hypothesis: the ids of a tight loop are not in order, or the public id, which is
// part of the response link, can be guessed from the time.
func TestNotificationIDsFollowEachOther(t *testing.T) {
	t.Parallel()

	previous := ""

	for range 100_000 {
		id, publicID := repository.NewNotificationID()
		if id <= previous {
			t.Fatalf("%s came after %s", id, previous)
		}

		if uuid.MustParse(publicID).Version() != 4 {
			t.Fatalf("public id %s is not random", publicID)
		}

		previous = id
	}
}

// Hypothesis: a row from before the ids were ordered upsets the order of the new
// ones, or is never sent.
func TestOldIDsAreSentAmongNewOnes(t *testing.T) {
	t.Parallel()

	onEveryDatabase(t, func(t *testing.T, database *sqlx.DB) {
		t.Helper()

		f := newUrgentDeliveryFixture(t, database)

		for round := range 10 {
			round := strconv.Itoa(round)

			original := f.notify(t, round+"-earlier-0", model.UrgencyRoutine, nil)
			for index := 1; index < 6; index++ {
				f.copyWithID(t, original, uuid.NewString(), round+"-earlier-"+strconv.Itoa(index))
			}

			f.clock.now = f.clock.now.Add(time.Second)

			// The second in which the build changed: both kinds of id.
			want := numbered(round+"-new-", 6)
			for index, title := range want {
				created := f.notify(t, title, model.UrgencyRoutine, nil)
				f.copyWithID(t, created, uuid.NewString(), round+"-old-"+strconv.Itoa(index))
			}

			f.sweep(t)

			got := f.drain(t)
			if len(got) != 18 {
				t.Fatalf("sent %d, want all 18: %v", len(got), got)
			}

			for index, title := range got[:6] {
				if !strings.HasPrefix(title, round+"-earlier-") {
					t.Fatalf("number %d is %s, want those of the earlier second first: %v", index, title, got)
				}
			}

			ordered := slices.DeleteFunc(slices.Clone(got), func(title string) bool { return !strings.HasPrefix(title, round+"-new-") })
			if !slices.Equal(ordered, want) {
				t.Fatalf("new ones were sent as %v, want %v", ordered, want)
			}

			f.clock.now = f.clock.now.Add(time.Minute)
		}
	})
}

// Hypothesis: creation order now goes before urgency.
func TestUrgencyGoesBeforeCreationOrder(t *testing.T) {
	t.Parallel()

	onEveryDatabase(t, func(t *testing.T, database *sqlx.DB) {
		t.Helper()

		f := newUrgentDeliveryFixture(t, database)

		urgencies := []model.Urgency{model.UrgencyRoutine, model.UrgencyImportant, model.UrgencyEmergency}
		for index := range 9 {
			urgency := urgencies[index%3]
			f.notify(t, string(urgency)+"-"+strconv.Itoa(index/3), urgency, nil)
		}

		f.sweep(t)

		want := slices.Concat(numbered("emergency-", 3), numbered("important-", 3), numbered("routine-", 3))
		if got := f.drain(t); !slices.Equal(got, want) {
			t.Fatalf("sent %v, want %v", got, want)
		}
	})
}

// Hypothesis: a failed one that waits for its next attempt holds back the rest of
// its burst, or goes before those that are due.
func TestRetriedDeliveryWaitsForItsOwnTime(t *testing.T) {
	t.Parallel()

	f := newUrgentDeliveryFixture(t, newRepositoryTestDB(t))
	for _, title := range numbered("n-", 5) {
		f.notify(t, title, model.UrgencyRoutine, nil)
	}

	f.sweep(t)
	f.respond = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	f.dispatch(t)
	f.dispatch(t)
	f.respond = nil
	f.drain(t)
	f.clock.now = f.clock.now.Add(5 * time.Second)
	f.drain(t)

	if want := []string{"n-0", "n-1", "n-2", "n-3", "n-4", "n-0", "n-1"}; !slices.Equal(f.titles, want) {
		t.Fatalf("sent %v, want %v", f.titles, want)
	}
}
