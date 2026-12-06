//nolint:paralleltest,wsl_v5 // Database-backed workflow tests favor explicit setup and race sequencing.
package repository_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestCheckoutReservationRepositoryLifecycleAndAccountDeletion(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "checkout-user")
	subscription := seedSubscription(t, database, "checkout-subscription", "checkout-user")
	reservations := repository.NewCheckoutReservationRepository(database, store.NewUserRepository(database))
	users := newAccountRepository(database)
	now := timestamp.From(repositoryTestNow())

	first := newCheckoutReservation("reservation-first", model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, now)
	first.ProviderPriceID = "price_original"
	first.CustomerEmail = "original@example.com"
	first.SuccessURL = "https://original.example.com/success"
	first.CancelURL = "https://original.example.com/cancel"
	acquired, err := reservations.Acquire(context.Background(), "checkout-user", first)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if acquired.SubscriptionID != subscription.ID {
		t.Fatalf("Acquire() subscription = %q, want %q", acquired.SubscriptionID, subscription.ID)
	}

	retry := newCheckoutReservation("reservation-retry", model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, now)
	retry.ProviderPriceID = "price_changed"
	retry.CustomerEmail = "changed@example.com"
	retry.SuccessURL = "https://changed.example.com/success"
	retry.CancelURL = "https://changed.example.com/cancel"
	reused, err := reservations.Acquire(context.Background(), "checkout-user", retry)
	if err != nil {
		t.Fatalf("Acquire() identical retry error = %v", err)
	}
	if reused.ID != first.ID || reused.ProviderPriceID != first.ProviderPriceID ||
		reused.CustomerEmail != first.CustomerEmail ||
		mustCount(t, database, `SELECT COUNT(*) FROM checkout_reservations`) != 1 {
		t.Fatalf("Acquire() identical retry = %q, want durable reservation %q", reused.ID, first.ID)
	}

	different := newCheckoutReservation("reservation-different", model.SubscriptionPlanEnterprise, model.SubscriptionIntervalYearly, now)
	if _, err := reservations.Acquire(context.Background(), "checkout-user", different); !errors.Is(err, repository.ErrCheckoutPending) {
		t.Fatalf("Acquire() different selection error = %v, want ErrCheckoutPending", err)
	}

	finalized, err := reservations.Finalize(
		context.Background(),
		first.ID,
		"cs_checkout_first",
		"https://checkout.stripe.test/first",
		now,
	)
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	if finalized.ProviderSessionID == nil || *finalized.ProviderSessionID != "cs_checkout_first" ||
		finalized.CheckoutURL == nil {
		t.Fatalf("Finalize() = %#v", finalized)
	}

	if _, err := users.DeleteAccountIfAllowed(context.Background(), "checkout-user", now); !errors.Is(err, repository.ErrAccountCheckoutPending) {
		t.Fatalf("DeleteAccountIfAllowed() pending error = %v, want ErrAccountCheckoutPending", err)
	}

	completed, err := reservations.Complete(
		context.Background(),
		model.ProviderEvent{
			Provider:  model.ProviderStripe,
			ID:        "evt_checkout_completed",
			Type:      "checkout.session.completed",
			CreatedAt: now,
		},
		repository.CheckoutCompletion{
			ReservationID:      first.ID,
			UserID:             "checkout-user",
			SubscriptionID:     subscription.ID,
			PlanID:             model.SubscriptionPlanPro,
			Rank:               50,
			ProviderSessionID:  "cs_checkout_first",
			ProviderCustomerID: "cus_checkout",
		},
	)
	if err != nil || !completed {
		t.Fatalf("Complete() = %t, %v; want true, nil", completed, err)
	}

	if _, err := users.DeleteAccountIfAllowed(context.Background(), "checkout-user", now); !errors.Is(err, repository.ErrAccountCheckoutPending) {
		t.Fatalf("DeleteAccountIfAllowed() completed error = %v, want ErrAccountCheckoutPending", err)
	}

	providerSubscriptionID := "sub_checkout"
	paidPlanID := model.SubscriptionPlanPro
	paidInterval := model.SubscriptionIntervalMonthly
	applied, err := repository.NewSubscriptionRepository(database, store.NewUserRepository(database)).ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{
			Provider:  model.ProviderStripe,
			ID:        "evt_subscription_created",
			Type:      "customer.subscription.created",
			CreatedAt: now.Add(time.Minute),
		},
		subscription.ID,
		200,
		model.ProviderSubscriptionUpdate{
			PlanID:                 &paidPlanID,
			ProviderSubscriptionID: &providerSubscriptionID,
			Interval:               &paidInterval,
		},
	)
	if err != nil || !applied {
		t.Fatalf("ApplyProviderEvent() = %t, %v; want true, nil", applied, err)
	}

	var reservationStatus model.CheckoutReservationStatus
	if err := database.GetContext(
		context.Background(),
		&reservationStatus,
		`SELECT status FROM checkout_reservations WHERE id = $1`,
		first.ID,
	); err != nil {
		t.Fatalf("load reconciled reservation status: %v", err)
	}
	if reservationStatus != model.CheckoutReservationReconciled {
		t.Fatalf("reservation status = %q, want reconciled", reservationStatus)
	}

	completed, err = reservations.Complete(
		context.Background(),
		model.ProviderEvent{
			Provider:  model.ProviderStripe,
			ID:        "evt_checkout_completed",
			Type:      "checkout.session.completed",
			CreatedAt: now,
		},
		repository.CheckoutCompletion{
			ReservationID:      "mismatched-reservation",
			UserID:             "different-user",
			SubscriptionID:     subscription.ID,
			PlanID:             model.SubscriptionPlanEnterprise,
			Rank:               50,
			ProviderSessionID:  "different-session",
			ProviderCustomerID: "different-customer",
		},
	)
	if err != nil || completed {
		t.Fatalf("Complete() replay = %t, %v; want false, nil", completed, err)
	}
}

func TestCheckoutCompletionCannotOverwriteHigherRankEqualTimeDeletion(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "ordered-checkout-user")
	subscription := seedSubscription(t, database, "ordered-checkout-subscription", "ordered-checkout-user")
	reservations := repository.NewCheckoutReservationRepository(database, store.NewUserRepository(database))
	subscriptions := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	now := timestamp.From(repositoryTestNow())

	reservation := newCheckoutReservation(
		"ordered-checkout-reservation",
		model.SubscriptionPlanPro,
		model.SubscriptionIntervalMonthly,
		now,
	)
	if _, err := reservations.Acquire(context.Background(), "ordered-checkout-user", reservation); err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if _, err := reservations.Finalize(
		context.Background(),
		reservation.ID,
		"cs_ordered",
		"https://checkout.stripe.test/ordered",
		now,
	); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}

	applied, err := subscriptions.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{
			Provider:  model.ProviderStripe,
			ID:        "evt_subscription_deleted",
			Type:      "customer.subscription.deleted",
			CreatedAt: now,
		},
		subscription.ID,
		400,
		model.ProviderSubscriptionUpdate{ClearProviderData: true},
	)
	if err != nil || !applied {
		t.Fatalf("ApplyProviderEvent() deletion = %t, %v; want true, nil", applied, err)
	}

	applied, err = reservations.Complete(
		context.Background(),
		model.ProviderEvent{
			Provider:  model.ProviderStripe,
			ID:        "evt_checkout_completed",
			Type:      "checkout.session.completed",
			CreatedAt: now,
		},
		repository.CheckoutCompletion{
			ReservationID:          reservation.ID,
			UserID:                 "ordered-checkout-user",
			SubscriptionID:         subscription.ID,
			PlanID:                 model.SubscriptionPlanPro,
			Rank:                   50,
			ProviderSessionID:      "cs_ordered",
			ProviderCustomerID:     "cus_ordered",
			ProviderSubscriptionID: "sub_ordered",
		},
	)
	if err != nil || applied {
		t.Fatalf("Complete() stale checkout = %t, %v; want false, nil", applied, err)
	}

	durableSubscription, err := subscriptions.ByUserID(context.Background(), "ordered-checkout-user")
	if err != nil {
		t.Fatalf("ByUserID() error = %v", err)
	}
	if durableSubscription.Provider != model.ProviderNone ||
		durableSubscription.ProviderCustomerID != nil ||
		durableSubscription.ProviderSubscriptionID != nil ||
		durableSubscription.LatestProviderEventID != "evt_subscription_deleted" {
		t.Fatalf("stale checkout overwrote terminal subscription: %#v", durableSubscription)
	}

	var status model.CheckoutReservationStatus
	if err := database.GetContext(
		context.Background(),
		&status,
		`SELECT status FROM checkout_reservations WHERE id = $1`,
		reservation.ID,
	); err != nil {
		t.Fatalf("load ordered reservation status: %v", err)
	}
	if status != model.CheckoutReservationReconciled {
		t.Fatalf("ordered reservation status = %q, want reconciled", status)
	}
}

func TestCheckoutReservationRepositoryProviderConfirmedExpirationAllowsReplacement(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "expired-user")
	subscription := seedSubscription(t, database, "expired-subscription", "expired-user")
	reservations := repository.NewCheckoutReservationRepository(database, store.NewUserRepository(database))
	now := timestamp.From(repositoryTestNow())

	first := newCheckoutReservation("reservation-expired", model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, now)
	if _, err := reservations.Acquire(context.Background(), "expired-user", first); err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if _, err := reservations.Finalize(context.Background(), first.ID, "cs_expired", "https://checkout.stripe.test/expired", now); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}

	replacement := newCheckoutReservation("reservation-replacement", model.SubscriptionPlanEnterprise, model.SubscriptionIntervalYearly, now)
	if _, err := reservations.Acquire(context.Background(), "expired-user", replacement); !errors.Is(err, repository.ErrCheckoutPending) {
		t.Fatalf("Acquire() before confirmed expiration error = %v, want ErrCheckoutPending", err)
	}

	expired, err := reservations.ConfirmExpired(context.Background(), first.ID, "cs_expired", now.Add(time.Minute))
	if err != nil || !expired {
		t.Fatalf("ConfirmExpired() = %t, %v; want true, nil", expired, err)
	}

	acquired, err := reservations.Acquire(context.Background(), "expired-user", replacement)
	if err != nil {
		t.Fatalf("Acquire() replacement error = %v", err)
	}
	if acquired.ID != replacement.ID || acquired.SubscriptionID != subscription.ID {
		t.Fatalf("Acquire() replacement = %#v", acquired)
	}

	if mustCount(t, database, `SELECT COUNT(*) FROM checkout_reservations WHERE subscription_id = $1`, subscription.ID) != 1 {
		t.Fatal("replacement left more than one checkout slot")
	}
}

func TestCheckoutReservationRepositoryExpirationWebhookValidatesMetadata(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "webhook-user")
	subscription := seedSubscription(t, database, "webhook-subscription", "webhook-user")
	reservations := repository.NewCheckoutReservationRepository(database, store.NewUserRepository(database))
	now := timestamp.From(repositoryTestNow())

	reservation := newCheckoutReservation("reservation-webhook", model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, now)
	if _, err := reservations.Acquire(context.Background(), "webhook-user", reservation); err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if _, err := reservations.Finalize(context.Background(), reservation.ID, "cs_webhook", "https://checkout.stripe.test/webhook", now); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}

	event := model.ProviderEvent{
		Provider:  model.ProviderStripe,
		ID:        "evt_checkout_expired",
		Type:      "checkout.session.expired",
		CreatedAt: now,
	}
	_, err := reservations.Expire(context.Background(), event, repository.CheckoutExpiration{
		ReservationID:     reservation.ID,
		UserID:            "wrong-user",
		SubscriptionID:    subscription.ID,
		PlanID:            reservation.PlanID,
		ProviderSessionID: "cs_webhook",
	})
	if !errors.Is(err, repository.ErrCheckoutReservationInvalid) {
		t.Fatalf("Expire() mismatched metadata error = %v, want ErrCheckoutReservationInvalid", err)
	}
	if mustCount(t, database, `SELECT COUNT(*) FROM provider_events WHERE event_id = $1`, event.ID) != 0 {
		t.Fatal("metadata mismatch recorded provider event despite transaction rollback")
	}

	expired, err := reservations.Expire(context.Background(), event, repository.CheckoutExpiration{
		ReservationID:     reservation.ID,
		UserID:            "webhook-user",
		SubscriptionID:    subscription.ID,
		PlanID:            reservation.PlanID,
		ProviderSessionID: "cs_webhook",
	})
	if err != nil || !expired {
		t.Fatalf("Expire() = %t, %v; want true, nil", expired, err)
	}

	expired, err = reservations.Expire(context.Background(), event, repository.CheckoutExpiration{
		ReservationID:     "mismatch-on-replay",
		UserID:            "wrong-user",
		SubscriptionID:    subscription.ID,
		PlanID:            model.SubscriptionPlanEnterprise,
		ProviderSessionID: "wrong-session",
	})
	if err != nil || expired {
		t.Fatalf("Expire() replay = %t, %v; want false, nil", expired, err)
	}
}

func TestCheckoutReservationPostgresAcquisitionAndDeletionSerialize(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	primePostgresConnectionPool(t, database, 4)
	seedUser(t, database, "reservation-race-user")
	seedSubscription(t, database, "reservation-race-subscription", "reservation-race-user")

	reservations := repository.NewCheckoutReservationRepository(database, store.NewUserRepository(database))
	users := newAccountRepository(database)
	now := timestamp.From(repositoryTestNow())
	start := make(chan struct{})

	var (
		reservationErr error
		deletionErr    error
		waitGroup      sync.WaitGroup
	)
	waitGroup.Go(func() {
		<-start

		_, reservationErr = reservations.Acquire(
			context.Background(),
			"reservation-race-user",
			newCheckoutReservation("reservation-race", model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, now),
		)
	})
	waitGroup.Go(func() {
		<-start

		_, deletionErr = users.DeleteAccountIfAllowed(context.Background(), "reservation-race-user", now)
	})

	close(start)
	waitGroup.Wait()

	switch {
	case reservationErr == nil:
		if !errors.Is(deletionErr, repository.ErrAccountCheckoutPending) {
			t.Fatalf("reservation won but deletion error = %v, want ErrAccountCheckoutPending", deletionErr)
		}
	case deletionErr == nil:
		if !errors.Is(reservationErr, repository.ErrUserNotFound) {
			t.Fatalf("deletion won but reservation error = %v, want ErrUserNotFound", reservationErr)
		}
	default:
		t.Fatalf("reservation/deletion both failed: %v / %v", reservationErr, deletionErr)
	}

	if reservationErr == nil && deletionErr == nil {
		t.Fatal("reservation and account deletion both committed")
	}
}

func TestCheckoutReservationPostgresConcurrentAcquisitionReusesOneSlot(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	primePostgresConnectionPool(t, database, 4)
	seedUser(t, database, "concurrent-checkout-user")
	seedSubscription(t, database, "concurrent-checkout-subscription", "concurrent-checkout-user")

	reservations := repository.NewCheckoutReservationRepository(database, store.NewUserRepository(database))
	now := timestamp.From(repositoryTestNow())
	start := make(chan struct{})
	results := make(chan *model.CheckoutReservation, 2)
	errs := make(chan error, 2)

	var waitGroup sync.WaitGroup
	for _, id := range []string{"concurrent-reservation-a", "concurrent-reservation-b"} {
		waitGroup.Go(func() {
			<-start

			reservation, err := reservations.Acquire(
				context.Background(),
				"concurrent-checkout-user",
				newCheckoutReservation(id, model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, now),
			)
			results <- reservation

			errs <- err
		})
	}

	close(start)
	waitGroup.Wait()
	close(results)
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Acquire() error = %v", err)
		}
	}

	var reservationID string
	for reservation := range results {
		if reservation == nil {
			t.Fatal("concurrent Acquire() returned nil reservation")
		}
		if reservationID == "" {
			reservationID = reservation.ID
		} else if reservation.ID != reservationID {
			t.Fatalf("concurrent reservation IDs = %q and %q, want one durable slot", reservationID, reservation.ID)
		}
	}
	if mustCount(t, database, `SELECT COUNT(*) FROM checkout_reservations`) != 1 {
		t.Fatal("concurrent acquisition persisted more than one reservation")
	}
}

func newCheckoutReservation(
	id string,
	planID model.SubscriptionPlanID,
	interval model.SubscriptionInterval,
	now timestamp.Time,
) *model.CheckoutReservation {
	return &model.CheckoutReservation{
		ID:        id,
		Provider:  model.ProviderStripe,
		PlanID:    planID,
		Interval:  interval,
		Status:    model.CheckoutReservationPending,
		ExpiresAt: now.Add(30 * time.Minute),
		CreatedAt: now,
		UpdatedAt: now,
	}
}
