//nolint:gocyclo,paralleltest,wsl_v5 // Provider-event tests intentionally keep ordering scenarios together.
package repository_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const subscriptionTestUserID = "user-1"

func TestSubscriptionRepositoryCreateProviderLookupsAndUniqueness(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, subscriptionTestUserID)
	seedUser(t, database, "user-2")
	repo := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	if _, err := repo.ByID(context.Background(), subscriptionTestUserID, "missing-subscription"); !errors.Is(err, repository.ErrSubscriptionNotFound) {
		t.Fatalf("ByID() missing error = %v, want ErrSubscriptionNotFound", err)
	}
	if _, err := repo.ByUserID(context.Background(), subscriptionTestUserID); !errors.Is(err, repository.ErrSubscriptionNotFound) {
		t.Fatalf("ByUserID() missing error = %v, want ErrSubscriptionNotFound", err)
	}
	if _, err := repo.ByProviderSubscriptionID(context.Background(), model.ProviderStripe, "missing-provider-sub"); !errors.Is(err, repository.ErrSubscriptionNotFound) {
		t.Fatalf("ByProviderSubscriptionID() missing error = %v, want ErrSubscriptionNotFound", err)
	}

	customerID := "cus_123"
	providerSubID := "sub_123"
	periodEnd := now.Add(30 * 24 * time.Hour)
	amount := 2500
	interval := model.SubscriptionIntervalMonthly
	cancelAtPeriodEnd := true
	sub := &model.Subscription{
		ID:                     "subscription-1",
		UserID:                 subscriptionTestUserID,
		PlanID:                 model.SubscriptionPlanPro,
		Status:                 model.SubscriptionStatusActive,
		Provider:               model.ProviderStripe,
		ProviderCustomerID:     &customerID,
		ProviderSubscriptionID: &providerSubID,
		CurrentPeriodEnd:       timestamp.Ptr(periodEnd),
		CancelAtPeriodEnd:      cancelAtPeriodEnd,
		Amount:                 &amount,
		Currency:               "usd",
		Interval:               &interval,
		CreatedAt:              nowTimestamp,
		UpdatedAt:              nowTimestamp,
	}
	if err := repo.Create(context.Background(), sub); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if _, err := repo.ByID(context.Background(), "user-2", sub.ID); !errors.Is(err, repository.ErrSubscriptionNotFound) {
		t.Fatalf("ByID() wrong user error = %v, want ErrSubscriptionNotFound", err)
	}

	byUser, err := repo.ByUserID(context.Background(), subscriptionTestUserID)
	if err != nil {
		t.Fatalf("ByUserID() error = %v", err)
	}
	if byUser.ID != sub.ID || byUser.ProviderCustomerID == nil || *byUser.ProviderCustomerID != customerID ||
		!byUser.CancelAtPeriodEnd {
		t.Fatalf("ByUserID() = %#v", byUser)
	}

	byProviderSub, err := repo.ByProviderSubscriptionID(context.Background(), model.ProviderStripe, providerSubID)
	if err != nil {
		t.Fatalf("ByProviderSubscriptionID() error = %v", err)
	}
	if byProviderSub.UserID != subscriptionTestUserID {
		t.Fatalf("ByProviderSubscriptionID() userID = %q, want user-1", byProviderSub.UserID)
	}

	byProviderCustomer, err := repo.ByProviderCustomerID(context.Background(), model.ProviderStripe, customerID)
	if err != nil {
		t.Fatalf("ByProviderCustomerID() error = %v", err)
	}
	if byProviderCustomer.ID != sub.ID {
		t.Fatalf("ByProviderCustomerID() id = %q, want %q", byProviderCustomer.ID, sub.ID)
	}
	if _, err := repo.ByProviderCustomerID(context.Background(), model.ProviderNone, customerID); !errors.Is(err, repository.ErrSubscriptionNotFound) {
		t.Fatalf("ByProviderCustomerID() wrong provider error = %v, want ErrSubscriptionNotFound", err)
	}

	duplicateCustomer := &model.Subscription{
		ID:                 "subscription-duplicate-customer",
		UserID:             "user-2",
		PlanID:             model.SubscriptionPlanPro,
		Status:             model.SubscriptionStatusActive,
		Provider:           model.ProviderStripe,
		ProviderCustomerID: &customerID,
		CreatedAt:          nowTimestamp,
		UpdatedAt:          nowTimestamp,
	}
	if err := repo.Create(context.Background(), duplicateCustomer); err == nil {
		t.Fatal("Create() duplicate provider customer error = nil, want unique constraint error")
	}
}

func TestSubscriptionRepositoryHasBillingState(t *testing.T) {
	verifySubscriptionRepositoryHasBillingState(t, newRepositoryTestDB(t))
}

func TestSubscriptionRepositoryHasBillingStatePostgres(t *testing.T) {
	verifySubscriptionRepositoryHasBillingState(t, newPostgresRepositoryTestDB(t))
}

func verifySubscriptionRepositoryHasBillingState(t *testing.T, database *sqlx.DB) {
	t.Helper()

	ctx := context.Background()
	seedUser(t, database, "billing-state-user")
	subscription := seedSubscription(t, database, "billing-state-subscription", "billing-state-user")
	subscriptions := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	reservations := repository.NewCheckoutReservationRepository(database, store.NewUserRepository(database))

	hasBillingState, err := subscriptions.HasBillingState(ctx)
	if err != nil {
		t.Fatalf("HasBillingState() free database error = %v", err)
	}
	if hasBillingState {
		t.Fatal("HasBillingState() free database = true, want false")
	}

	now := timestamp.From(repositoryTestNow())
	reservation := newCheckoutReservation(
		"billing-state-reservation",
		model.SubscriptionPlanPro,
		model.SubscriptionIntervalMonthly,
		now,
	)
	reservation.ProviderPriceID = "price_billing_state"
	reservation.CustomerEmail = "billing-state@example.com"
	reservation.SuccessURL = "https://app.example.com/billing/success"
	reservation.CancelURL = "https://app.example.com/billing/cancel"
	if _, err := reservations.Acquire(ctx, "billing-state-user", reservation); err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}

	hasBillingState, err = subscriptions.HasBillingState(ctx)
	if err != nil || !hasBillingState {
		t.Fatalf("HasBillingState() pending reservation = %v/%v, want true/nil", hasBillingState, err)
	}

	mustExec(t, database, `UPDATE checkout_reservations SET status = $1 WHERE id = $2`,
		model.CheckoutReservationExpired, reservation.ID)
	hasBillingState, err = subscriptions.HasBillingState(ctx)
	if err != nil || hasBillingState {
		t.Fatalf("HasBillingState() expired reservation = %v/%v, want false/nil", hasBillingState, err)
	}

	mustExec(t, database, `UPDATE checkout_reservations SET status = $1 WHERE id = $2`,
		model.CheckoutReservationCompleted, reservation.ID)
	hasBillingState, err = subscriptions.HasBillingState(ctx)
	if err != nil || !hasBillingState {
		t.Fatalf("HasBillingState() completed reservation = %v/%v, want true/nil", hasBillingState, err)
	}

	mustExec(t, database, `UPDATE checkout_reservations SET status = $1 WHERE id = $2`,
		model.CheckoutReservationExpired, reservation.ID)
	mustExec(t, database, `
		UPDATE subscriptions
		SET provider = $1, provider_customer_id = $2
		WHERE id = $3
	`, model.ProviderStripe, "cus_billing_state", subscription.ID)
	hasBillingState, err = subscriptions.HasBillingState(ctx)
	if err != nil || !hasBillingState {
		t.Fatalf("HasBillingState() provider-linked subscription = %v/%v, want true/nil", hasBillingState, err)
	}
}

func TestSubscriptionRepositoryProviderEventRecordingAndReconciliation(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	sub := seedSubscription(t, database, "subscription-1", "user-1")
	repo := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	event := model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_recorded", Type: "invoice.paid", CreatedAt: nowTimestamp}
	inserted, err := repo.RecordProviderEvent(context.Background(), event, sub.ID)
	if err != nil {
		t.Fatalf("RecordProviderEvent() error = %v", err)
	}
	if !inserted {
		t.Fatal("RecordProviderEvent() inserted = false, want true")
	}

	inserted, err = repo.RecordProviderEvent(context.Background(), event, sub.ID)
	if err != nil {
		t.Fatalf("RecordProviderEvent() replay error = %v", err)
	}
	if inserted {
		t.Fatal("RecordProviderEvent() replay inserted = true, want false")
	}

	if _, err := repo.RecordProviderEvent(context.Background(), model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_missing_sub", Type: "invoice.paid", CreatedAt: nowTimestamp}, "missing-subscription"); !errors.Is(err, repository.ErrSubscriptionNotFound) {
		t.Fatalf("RecordProviderEvent() missing subscription error = %v, want ErrSubscriptionNotFound", err)
	}

	customerID := "cus_reconciled"
	providerSubID := "sub_reconciled"
	reconciled, err := repo.ReconcileProviderIdentifiers(context.Background(), model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_reconcile", Type: "checkout.session.completed", CreatedAt: timestamp.From(now.Add(time.Minute))}, sub.ID, 50, customerID, providerSubID)
	if err != nil {
		t.Fatalf("ReconcileProviderIdentifiers() error = %v", err)
	}
	if !reconciled {
		t.Fatal("ReconcileProviderIdentifiers() reconciled = false, want true")
	}

	loaded, err := repo.ByID(context.Background(), "user-1", sub.ID)
	if err != nil {
		t.Fatalf("ByID() after reconcile error = %v", err)
	}
	if loaded.Provider != model.ProviderStripe || loaded.ProviderCustomerID == nil || *loaded.ProviderCustomerID != customerID ||
		loaded.ProviderSubscriptionID == nil || *loaded.ProviderSubscriptionID != providerSubID ||
		loaded.LatestProviderEventAt == nil || !loaded.LatestProviderEventAt.Equal(now.Add(time.Minute)) ||
		loaded.LatestProviderEventRank != 50 || loaded.LatestProviderEventID != "evt_reconcile" {
		t.Fatalf("reconciled subscription = %#v", loaded)
	}

	reconciled, err = repo.ReconcileProviderIdentifiers(context.Background(), model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_reconcile", Type: "checkout.session.completed", CreatedAt: timestamp.From(now.Add(time.Minute))}, sub.ID, 50, "cus_replay", "sub_replay")
	if err != nil {
		t.Fatalf("ReconcileProviderIdentifiers() replay error = %v", err)
	}
	if reconciled {
		t.Fatal("ReconcileProviderIdentifiers() replay reconciled = true, want false")
	}

	mustExec(t, database, `UPDATE subscriptions SET latest_provider_event_at = $1, latest_provider_event_rank = $2 WHERE id = $3`, timestamp.From(now.Add(10*time.Minute)), 5, sub.ID)
	reconciled, err = repo.ReconcileProviderIdentifiers(context.Background(), model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_reconcile_stale", Type: "checkout.session.completed", CreatedAt: timestamp.From(now.Add(5 * time.Minute))}, sub.ID, 50, "cus_stale", "sub_stale")
	if err != nil {
		t.Fatalf("ReconcileProviderIdentifiers() stale error = %v", err)
	}
	if reconciled {
		t.Fatal("ReconcileProviderIdentifiers() stale reconciled = true, want false")
	}
	loaded, err = repo.ByID(context.Background(), "user-1", sub.ID)
	if err != nil {
		t.Fatalf("ByID() after stale reconcile error = %v", err)
	}
	if loaded.ProviderCustomerID == nil || *loaded.ProviderCustomerID != customerID {
		t.Fatalf("stale reconcile customer = %#v, want original customer", loaded.ProviderCustomerID)
	}
}

func TestProviderEventsAreDeletedWithOwningAccount(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	subscription := seedSubscription(t, database, "subscription-1", "user-1")
	repo := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))

	inserted, err := repo.RecordProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_account_delete"},
		subscription.ID,
	)
	if err != nil || !inserted {
		t.Fatalf("RecordProviderEvent() = %t, %v; want true, nil", inserted, err)
	}

	mustExec(t, database, `DELETE FROM users WHERE id = $1`, "user-1")
	if got := mustCount(t, database, `SELECT COUNT(*) FROM provider_events WHERE event_id = $1`, "evt_account_delete"); got != 0 {
		t.Fatalf("provider event count after account deletion = %d, want 0", got)
	}
}

func TestSubscriptionRepositoryApplyProviderEventIdempotencyOrderingAndClear(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	sub := seedSubscription(t, database, "subscription-1", "user-1")
	repo := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	proPlan := model.SubscriptionPlanPro
	active := model.SubscriptionStatusActive
	customerID := "cus_apply"
	providerSubID := "sub_apply"
	periodEnd := now.Add(30 * 24 * time.Hour)
	amount := 2500
	currency := "usd"
	interval := model.SubscriptionIntervalMonthly
	cancelAtPeriodEnd := true
	applied, err := repo.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_apply_initial", Type: "customer.subscription.updated", CreatedAt: nowTimestamp},
		sub.ID,
		1,
		model.ProviderSubscriptionUpdate{
			PlanID:                 &proPlan,
			Status:                 &active,
			ProviderCustomerID:     &customerID,
			ProviderSubscriptionID: &providerSubID,
			CurrentPeriodEnd:       timestamp.Ptr(periodEnd),
			CancelAtPeriodEnd:      &cancelAtPeriodEnd,
			Amount:                 &amount,
			Currency:               &currency,
			Interval:               &interval,
		},
	)
	if err != nil {
		t.Fatalf("ApplyProviderEvent() initial error = %v", err)
	}
	if !applied {
		t.Fatal("ApplyProviderEvent() initial applied = false, want true")
	}

	loaded, err := repo.ByID(context.Background(), "user-1", sub.ID)
	if err != nil {
		t.Fatalf("ByID() after initial apply error = %v", err)
	}
	if loaded.PlanID != model.SubscriptionPlanPro || loaded.ProviderCustomerID == nil || *loaded.ProviderCustomerID != customerID ||
		!loaded.CancelAtPeriodEnd || loaded.LatestProviderEventAt == nil || !loaded.LatestProviderEventAt.Equal(now) ||
		loaded.LatestProviderEventRank != 1 || loaded.LatestProviderEventID != "evt_apply_initial" {
		t.Fatalf("initial applied subscription = %#v", loaded)
	}

	cancelled := model.SubscriptionStatusCanceled
	replayed, err := repo.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_apply_initial", Type: "customer.subscription.updated", CreatedAt: nowTimestamp},
		sub.ID,
		9,
		model.ProviderSubscriptionUpdate{Status: &cancelled},
	)
	if err != nil {
		t.Fatalf("ApplyProviderEvent() replay error = %v", err)
	}
	if replayed {
		t.Fatal("ApplyProviderEvent() replay applied = true, want false")
	}
	loaded, err = repo.ByID(context.Background(), "user-1", sub.ID)
	if err != nil {
		t.Fatalf("ByID() after replay error = %v", err)
	}
	if loaded.Status != model.SubscriptionStatusActive || loaded.LatestProviderEventRank != 1 {
		t.Fatalf("replay mutated subscription = %#v", loaded)
	}

	staleApplied, err := repo.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_apply_stale", Type: "customer.subscription.deleted", CreatedAt: timestamp.From(now.Add(-time.Minute))},
		sub.ID,
		99,
		model.ProviderSubscriptionUpdate{Status: &cancelled},
	)
	if err != nil {
		t.Fatalf("ApplyProviderEvent() stale error = %v", err)
	}
	if staleApplied {
		t.Fatal("ApplyProviderEvent() stale applied = true, want false")
	}

	lowerRankApplied, err := repo.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_apply_lower_rank", Type: "customer.subscription.deleted", CreatedAt: nowTimestamp},
		sub.ID,
		0,
		model.ProviderSubscriptionUpdate{Status: &cancelled},
	)
	if err != nil {
		t.Fatalf("ApplyProviderEvent() lower rank error = %v", err)
	}
	if lowerRankApplied {
		t.Fatal("ApplyProviderEvent() lower-rank applied = true, want false")
	}

	higherRankApplied, err := repo.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_apply_higher_rank", Type: "customer.subscription.deleted", CreatedAt: nowTimestamp},
		sub.ID,
		2,
		model.ProviderSubscriptionUpdate{Status: &cancelled},
	)
	if err != nil {
		t.Fatalf("ApplyProviderEvent() higher rank error = %v", err)
	}
	if !higherRankApplied {
		t.Fatal("ApplyProviderEvent() higher-rank applied = false, want true")
	}
	loaded, err = repo.ByID(context.Background(), "user-1", sub.ID)
	if err != nil {
		t.Fatalf("ByID() after higher-rank apply error = %v", err)
	}
	if loaded.Status != model.SubscriptionStatusCanceled || loaded.LatestProviderEventRank != 2 {
		t.Fatalf("higher-rank subscription = %#v", loaded)
	}

	clearApplied, err := repo.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_apply_clear", Type: "customer.subscription.deleted", CreatedAt: timestamp.From(now.Add(time.Hour))},
		sub.ID,
		1,
		model.ProviderSubscriptionUpdate{ClearProviderData: true},
	)
	if err != nil {
		t.Fatalf("ApplyProviderEvent() clear error = %v", err)
	}
	if !clearApplied {
		t.Fatal("ApplyProviderEvent() clear applied = false, want true")
	}

	loaded, err = repo.ByID(context.Background(), "user-1", sub.ID)
	if err != nil {
		t.Fatalf("ByID() after clear error = %v", err)
	}
	if loaded.Provider != model.ProviderNone || loaded.PlanID != model.SubscriptionPlanFree ||
		loaded.Status != model.SubscriptionStatusActive || loaded.ProviderCustomerID != nil ||
		loaded.ProviderSubscriptionID != nil || loaded.CurrentPeriodEnd != nil ||
		loaded.CancelAtPeriodEnd || loaded.Amount != nil || loaded.Currency != "" || loaded.Interval != nil ||
		loaded.LatestProviderEventID != "evt_apply_clear" {
		t.Fatalf("cleared subscription = %#v", loaded)
	}
}

func TestSubscriptionRepositoryDeterministicProviderEventOrdering(t *testing.T) {
	verifyDeterministicProviderEventOrdering(t, newRepositoryTestDB(t))
}

func TestSubscriptionRepositoryDeterministicProviderEventOrderingPostgres(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	primePostgresConnectionPool(t, database, 3)
	verifyDeterministicProviderEventOrdering(t, database)
}

func verifyDeterministicProviderEventOrdering(t *testing.T, database *sqlx.DB) {
	t.Helper()

	verifyEqualTimeEventPermutations(t, database)
	verifyCheckoutDeletionOrdering(t, database)
	verifyConcurrentEqualTimeEvents(t, database)
}

func verifyEqualTimeEventPermutations(t *testing.T, database *sqlx.DB) {
	t.Helper()

	repo := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	eventTime := timestamp.From(repositoryTestNow().Add(time.Minute))
	lowerStatus := model.SubscriptionStatusPastDue
	higherStatus := model.SubscriptionStatusCanceled

	for _, scenario := range []struct {
		name     string
		suffix   string
		expected string
		events   []struct {
			id          string
			status      model.SubscriptionStatus
			wantApplied bool
		}
	}{
		{
			name:     "lower then higher",
			suffix:   "forward",
			expected: "evt_equal_z_forward",
			events: []struct {
				id          string
				status      model.SubscriptionStatus
				wantApplied bool
			}{
				{id: "evt_equal_a_forward", status: lowerStatus, wantApplied: true},
				{id: "evt_equal_z_forward", status: higherStatus, wantApplied: true},
			},
		},
		{
			name:     "higher then lower",
			suffix:   "reverse",
			expected: "evt_equal_z_reverse",
			events: []struct {
				id          string
				status      model.SubscriptionStatus
				wantApplied bool
			}{
				{id: "evt_equal_z_reverse", status: higherStatus, wantApplied: true},
				{id: "evt_equal_a_reverse", status: lowerStatus, wantApplied: false},
			},
		},
	} {
		userID := "user-" + scenario.suffix
		subscriptionID := "subscription-" + scenario.suffix
		seedUser(t, database, userID)
		seedSubscription(t, database, subscriptionID, userID)

		for _, event := range scenario.events {
			applied, err := repo.ApplyProviderEvent(
				context.Background(),
				model.ProviderEvent{Provider: model.ProviderStripe, ID: event.id, Type: "customer.subscription.updated", CreatedAt: eventTime},
				subscriptionID,
				300,
				model.ProviderSubscriptionUpdate{Status: &event.status},
			)
			if err != nil {
				t.Fatalf("%s ApplyProviderEvent(%s) error = %v", scenario.name, event.id, err)
			}
			if applied != event.wantApplied {
				t.Fatalf("%s ApplyProviderEvent(%s) = %v, want %v", scenario.name, event.id, applied, event.wantApplied)
			}
		}

		loaded, err := repo.ByID(context.Background(), userID, subscriptionID)
		if err != nil {
			t.Fatalf("%s ByID() error = %v", scenario.name, err)
		}
		if loaded.Status != higherStatus || loaded.LatestProviderEventRank != 300 ||
			loaded.LatestProviderEventAt == nil || !loaded.LatestProviderEventAt.Equal(eventTime.Time) ||
			loaded.LatestProviderEventID != scenario.expected {
			t.Fatalf("%s subscription = %#v, want deterministic higher event ID", scenario.name, loaded)
		}
	}
}

func verifyCheckoutDeletionOrdering(t *testing.T, database *sqlx.DB) {
	t.Helper()

	verifyCheckoutThenDeletion(t, database)
	verifyDeletionThenCheckout(t, database)
}

func verifyCheckoutThenDeletion(t *testing.T, database *sqlx.DB) {
	t.Helper()

	repo := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	eventTime := timestamp.From(repositoryTestNow().Add(time.Minute))
	userID := "user-checkout-first"
	subscriptionID := "subscription-checkout-first"
	seedUser(t, database, userID)
	seedSubscription(t, database, subscriptionID, userID)

	applied, err := repo.ReconcileProviderIdentifiers(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_checkout_checkout-first", Type: "checkout.session.completed", CreatedAt: eventTime},
		subscriptionID,
		50,
		"cus_checkout-first",
		"sub_checkout-first",
	)
	if err != nil || !applied {
		t.Fatalf("checkout-first ReconcileProviderIdentifiers() = %v/%v, want true/nil", applied, err)
	}

	applied, err = repo.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_deleted_checkout-first", Type: "customer.subscription.deleted", CreatedAt: eventTime},
		subscriptionID,
		400,
		model.ProviderSubscriptionUpdate{ClearProviderData: true},
	)
	if err != nil || !applied {
		t.Fatalf("checkout-first ApplyProviderEvent() = %v/%v, want true/nil", applied, err)
	}

	assertTerminalDeletion(t, repo, userID, subscriptionID, "evt_deleted_checkout-first")
}

func verifyDeletionThenCheckout(t *testing.T, database *sqlx.DB) {
	t.Helper()

	repo := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	eventTime := timestamp.From(repositoryTestNow().Add(time.Minute))
	userID := "user-deletion-first"
	subscriptionID := "subscription-deletion-first"
	seedUser(t, database, userID)
	seedSubscription(t, database, subscriptionID, userID)

	applied, err := repo.ApplyProviderEvent(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_deleted_deletion-first", Type: "customer.subscription.deleted", CreatedAt: eventTime},
		subscriptionID,
		400,
		model.ProviderSubscriptionUpdate{ClearProviderData: true},
	)
	if err != nil || !applied {
		t.Fatalf("deletion-first ApplyProviderEvent() = %v/%v, want true/nil", applied, err)
	}

	applied, err = repo.ReconcileProviderIdentifiers(
		context.Background(),
		model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_checkout_deletion-first", Type: "checkout.session.completed", CreatedAt: eventTime},
		subscriptionID,
		50,
		"cus_deletion-first",
		"sub_deletion-first",
	)
	if err != nil {
		t.Fatalf("deletion-first ReconcileProviderIdentifiers() error = %v", err)
	}
	if applied {
		t.Fatal("deletion-first checkout applied after equal-time deletion")
	}

	assertTerminalDeletion(t, repo, userID, subscriptionID, "evt_deleted_deletion-first")
}

func assertTerminalDeletion(
	t *testing.T,
	repo repository.SubscriptionRepository,
	userID, subscriptionID, eventID string,
) {
	t.Helper()

	loaded, err := repo.ByID(context.Background(), userID, subscriptionID)
	if err != nil {
		t.Fatalf("ByID() error = %v", err)
	}
	if loaded.Provider != model.ProviderNone || loaded.ProviderCustomerID != nil ||
		loaded.ProviderSubscriptionID != nil || loaded.LatestProviderEventRank != 400 ||
		loaded.LatestProviderEventID != eventID {
		t.Fatalf("subscription = %#v, want terminal deletion", loaded)
	}
}

func verifyConcurrentEqualTimeEvents(t *testing.T, database *sqlx.DB) {
	t.Helper()

	repo := repository.NewSubscriptionRepository(database, store.NewUserRepository(database))
	eventTime := timestamp.From(repositoryTestNow().Add(time.Minute))
	lowerStatus := model.SubscriptionStatusPastDue
	higherStatus := model.SubscriptionStatusCanceled
	userID := "user-concurrent-equal-events"
	subscriptionID := "subscription-concurrent-equal-events"
	seedUser(t, database, userID)
	seedSubscription(t, database, subscriptionID, userID)

	start := make(chan struct{})
	results := make(chan error, 2)
	var wait sync.WaitGroup
	for _, event := range []struct {
		id     string
		status model.SubscriptionStatus
	}{
		{id: "evt_concurrent_a", status: lowerStatus},
		{id: "evt_concurrent_z", status: higherStatus},
	} {
		wait.Go(func() {
			<-start
			_, err := repo.ApplyProviderEvent(
				context.Background(),
				model.ProviderEvent{Provider: model.ProviderStripe, ID: event.id, Type: "customer.subscription.updated", CreatedAt: eventTime},
				subscriptionID,
				300,
				model.ProviderSubscriptionUpdate{Status: &event.status},
			)
			results <- err
		})
	}
	close(start)
	wait.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("concurrent ApplyProviderEvent() error = %v", err)
		}
	}

	loaded, err := repo.ByID(context.Background(), userID, subscriptionID)
	if err != nil {
		t.Fatalf("concurrent ByID() error = %v", err)
	}
	if loaded.Status != higherStatus || loaded.LatestProviderEventID != "evt_concurrent_z" {
		t.Fatalf("concurrent subscription = %#v, want deterministic higher event ID", loaded)
	}
}
