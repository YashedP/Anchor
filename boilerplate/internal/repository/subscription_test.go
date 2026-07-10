//nolint:gocyclo,paralleltest,wsl_v5 // Provider-event tests intentionally keep ordering scenarios together.
package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestSubscriptionRepositoryCRUDProviderLookupsAndUniqueness(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	repo := repository.NewSubscriptionRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	if _, err := repo.ByID(context.Background(), "user-1", "missing-subscription"); !errors.Is(err, repository.ErrSubscriptionNotFound) {
		t.Fatalf("ByID() missing error = %v, want ErrSubscriptionNotFound", err)
	}
	if _, err := repo.ByUserID(context.Background(), "user-1"); !errors.Is(err, repository.ErrSubscriptionNotFound) {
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
		UserID:                 "user-1",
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

	byUser, err := repo.ByUserID(context.Background(), "user-1")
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
	if byProviderSub.UserID != "user-1" {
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

	sub.PlanID = model.SubscriptionPlanEnterprise
	sub.Status = model.SubscriptionStatusCancelled
	sub.ProviderCustomerID = nil
	sub.ProviderSubscriptionID = nil
	sub.CurrentPeriodEnd = nil
	sub.CancelAtPeriodEnd = false
	sub.Amount = nil
	sub.Currency = ""
	sub.Interval = nil
	sub.UpdatedAt = timestamp.From(now.Add(time.Hour))
	if err := repo.Update(context.Background(), sub); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	updated, err := repo.ByID(context.Background(), "user-1", sub.ID)
	if err != nil {
		t.Fatalf("ByID() after update error = %v", err)
	}
	if updated.PlanID != model.SubscriptionPlanEnterprise || updated.Status != model.SubscriptionStatusCancelled ||
		updated.ProviderCustomerID != nil || updated.CancelAtPeriodEnd || updated.Amount != nil || updated.Currency != "" {
		t.Fatalf("updated subscription = %#v", updated)
	}

	if err := repo.Update(context.Background(), &model.Subscription{ID: "missing-subscription"}); !errors.Is(err, repository.ErrSubscriptionNotFound) {
		t.Fatalf("Update() missing error = %v, want ErrSubscriptionNotFound", err)
	}
}

func TestSubscriptionRepositoryProviderEventRecordingAndReconciliation(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	sub := seedSubscription(t, database, "subscription-1", "user-1")
	repo := repository.NewSubscriptionRepository(database)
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

	var recorded struct {
		EventType         string         `db:"event_type"`
		ProviderCreatedAt timestamp.Time `db:"provider_created_at"`
		ProcessedAt       timestamp.Time `db:"processed_at"`
		SubscriptionID    string         `db:"subscription_id"`
	}
	if err := database.GetContext(context.Background(), &recorded, `
		SELECT event_type, provider_created_at, processed_at, subscription_id
		FROM provider_events
		WHERE provider = $1 AND event_id = $2
	`, event.Provider, event.ID); err != nil {
		t.Fatalf("load recorded provider event: %v", err)
	}
	if recorded.EventType != event.Type || !recorded.ProviderCreatedAt.Equal(event.CreatedAt.Time) ||
		recorded.ProcessedAt.IsZero() || recorded.SubscriptionID != sub.ID {
		t.Fatalf("recorded provider event = %#v, want debugging metadata and subscription", recorded)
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
	reconciled, err := repo.ReconcileProviderIdentifiers(context.Background(), model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_reconcile", Type: "checkout.session.completed", CreatedAt: timestamp.From(now.Add(time.Minute))}, sub.ID, customerID, providerSubID)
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
		loaded.ProviderSubscriptionID == nil || *loaded.ProviderSubscriptionID != providerSubID {
		t.Fatalf("reconciled subscription = %#v", loaded)
	}

	reconciled, err = repo.ReconcileProviderIdentifiers(context.Background(), model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_reconcile", Type: "checkout.session.completed", CreatedAt: timestamp.From(now.Add(time.Minute))}, sub.ID, "cus_replay", "sub_replay")
	if err != nil {
		t.Fatalf("ReconcileProviderIdentifiers() replay error = %v", err)
	}
	if reconciled {
		t.Fatal("ReconcileProviderIdentifiers() replay reconciled = true, want false")
	}

	mustExec(t, database, `UPDATE subscriptions SET latest_provider_event_at = $1, latest_provider_event_rank = $2 WHERE id = $3`, timestamp.From(now.Add(10*time.Minute)), 5, sub.ID)
	reconciled, err = repo.ReconcileProviderIdentifiers(context.Background(), model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_reconcile_stale", Type: "checkout.session.completed", CreatedAt: timestamp.From(now.Add(5 * time.Minute))}, sub.ID, "cus_stale", "sub_stale")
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
	repo := repository.NewSubscriptionRepository(database)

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
	repo := repository.NewSubscriptionRepository(database)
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
		loaded.LatestProviderEventRank != 1 {
		t.Fatalf("initial applied subscription = %#v", loaded)
	}

	cancelled := model.SubscriptionStatusCancelled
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
	if loaded.Status != model.SubscriptionStatusCancelled || loaded.LatestProviderEventRank != 2 {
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
		loaded.CancelAtPeriodEnd || loaded.Amount != nil || loaded.Currency != "" || loaded.Interval != nil {
		t.Fatalf("cleared subscription = %#v", loaded)
	}
}
