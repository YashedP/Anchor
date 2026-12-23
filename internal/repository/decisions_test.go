package repository_test

import (
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// Hypothesis: an event that changed nothing does not say whether it was seen
// before, was older than what is stored, or came for a closed checkout.
//
//nolint:paralleltest,wsl_v5 // The fixtures share one in-memory database; setup is grouped tightly.
func TestIgnoredProviderEventsSayWhy(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	subscription := seedSubscription(t, database, "subscription-1", "user-1")
	subscriptions := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	reservations := repository.NewCheckoutReservationRepository(database, store.NewUserRepository(database))
	now := timestamp.From(repositoryTestNow())
	ctx, recorded := decisiontest.Record(t.Context())

	event := func(id string, age time.Duration) model.ProviderEvent {
		return model.ProviderEvent{Provider: model.ProviderStripe, ID: id, Type: "x", CreatedAt: now.Add(-age)}
	}

	reservation := newCheckoutReservation("reservation-1", model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, now)
	if _, err := reservations.Acquire(ctx, "user-1", reservation); err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if _, err := reservations.Finalize(ctx, reservation.ID, "cs_1", "https://checkout.test/1", now); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}

	for _, sent := range []model.ProviderEvent{event("evt_new", 0), event("evt_new", 0), event("evt_old", time.Hour)} {
		if _, err := subscriptions.ApplyProviderEvent(ctx, sent, subscription.ID, 1, model.ProviderSubscriptionUpdate{}); err != nil {
			t.Fatalf("ApplyProviderEvent() error = %v", err)
		}
	}
	for range 2 {
		if _, err := subscriptions.RecordProviderEvent(ctx, event("evt_noted", 0), subscription.ID); err != nil {
			t.Fatalf("RecordProviderEvent() error = %v", err)
		}
	}

	completion := repository.CheckoutCompletion{
		ReservationID: reservation.ID, UserID: "user-1", SubscriptionID: subscription.ID, PlanID: model.SubscriptionPlanPro, ProviderSessionID: "cs_1",
	}
	if applied, err := reservations.Complete(ctx, event("evt_paid", time.Hour), completion); err != nil || applied {
		t.Fatalf("Complete() = %t, %v", applied, err)
	}

	expiration := repository.CheckoutExpiration{
		ReservationID: reservation.ID, UserID: "user-1", SubscriptionID: subscription.ID, PlanID: model.SubscriptionPlanPro, ProviderSessionID: "cs_1",
	}
	for range 2 {
		if applied, err := reservations.Expire(ctx, event("evt_expired", 0), expiration); err != nil || applied {
			t.Fatalf("Expire() = %t, %v", applied, err)
		}
	}

	decisiontest.Want(t, recorded.Notes(),
		"event_ignored event_duplicate subscription_id=subscription-1",
		"event_ignored event_stale subscription_id=subscription-1",
		"event_ignored event_duplicate subscription_id=subscription-1",
		"event_ignored event_stale reservation_settled=true reservation_id=reservation-1",
		"event_ignored reservation_already_settled reservation_id=reservation-1 status=reconciled",
		"event_ignored event_duplicate",
	)
}
