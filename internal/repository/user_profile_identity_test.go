//nolint:goconst,paralleltest,wsl_v5 // Repository tests use readable fixture IDs and grouped invariant assertions.
package repository_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const onboardingTestName = "Ada"

func TestUserRepositoryCompleteOnboarding(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewUserRepository(database)
	seedUserWithEmail(t, database, "onboarding-user", "onboarding@example.com")
	mustExec(t, database, `UPDATE users SET onboarded_at = NULL WHERE id = $1`, "onboarding-user")
	now := timestamp.From(repositoryTestNow())
	mustExec(t, database, `INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES ($1, $2, '', $3, $3)`, "onboarding-profile", "onboarding-user", now)

	email, err := repo.CompleteOnboarding(context.Background(), "onboarding-user", onboardingTestName, now)
	if err != nil {
		t.Fatalf("CompleteOnboarding() error = %v", err)
	}
	if email != "onboarding@example.com" {
		t.Fatalf("CompleteOnboarding() email = %q", email)
	}

	var name string
	if err := database.GetContext(context.Background(), &name, `SELECT name FROM profiles WHERE user_id = $1`, "onboarding-user"); err != nil {
		t.Fatalf("load onboarding profile: %v", err)
	}
	if name != onboardingTestName {
		t.Fatalf("onboarding profile name = %q, want Ada", name)
	}
}

func TestAccountDeletionSerializesWithProviderTransitionPostgres(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	seedUserWithEmail(t, database, "race-user", "race@example.com")
	seedSubscription(t, database, "race-subscription", "race-user")

	primePostgresConnectionPool(t, database, 2)

	userRepo := repository.NewUserRepository(database)
	subscriptionRepo := repository.NewSubscriptionRepository(database)
	plan := model.SubscriptionPlanPro
	status := model.SubscriptionStatusActive
	eventTime := timestamp.From(repositoryTestNow().Add(time.Minute))
	start := make(chan struct{})
	applyResult := make(chan error, 1)
	deleteResult := make(chan error, 1)
	var wait sync.WaitGroup
	wait.Go(func() {
		<-start
		_, err := subscriptionRepo.ApplyProviderEvent(context.Background(), model.ProviderEvent{
			Provider: model.ProviderStripe, ID: "race-event", Type: "customer.subscription.updated", CreatedAt: eventTime,
		}, "race-subscription", 300, model.ProviderSubscriptionUpdate{PlanID: &plan, Status: &status})
		applyResult <- err
	})
	wait.Go(func() {
		<-start
		_, err := userRepo.DeleteAccountIfAllowed(context.Background(), "race-user", eventTime)
		deleteResult <- err
	})
	close(start)
	wait.Wait()
	applyErr := <-applyResult
	deleteErr := <-deleteResult

	applyWon := applyErr == nil && errors.Is(deleteErr, repository.ErrAccountDeletionBlocked)
	deleteWon := deleteErr == nil && errors.Is(applyErr, repository.ErrSubscriptionNotFound)
	if !applyWon && !deleteWon {
		t.Fatalf("ApplyProviderEvent/DeleteAccountIfAllowed errors = %v/%v", applyErr, deleteErr)
	}
}

func TestAccountDeletionSerializesWithCheckoutReconciliationPostgres(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	seedUserWithEmail(t, database, "checkout-race-user", "checkout-race@example.com")
	seedSubscription(t, database, "checkout-race-subscription", "checkout-race-user")

	primePostgresConnectionPool(t, database, 2)

	userRepo := repository.NewUserRepository(database)
	subscriptionRepo := repository.NewSubscriptionRepository(database)
	eventTime := timestamp.From(repositoryTestNow().Add(time.Minute))
	start := make(chan struct{})
	reconcileResult := make(chan error, 1)
	deleteResult := make(chan error, 1)
	var wait sync.WaitGroup
	wait.Go(func() {
		<-start
		_, err := subscriptionRepo.ReconcileProviderIdentifiers(
			context.Background(),
			model.ProviderEvent{
				Provider:  model.ProviderStripe,
				ID:        "checkout-race-event",
				Type:      "checkout.session.completed",
				CreatedAt: eventTime,
			},
			"checkout-race-subscription",
			50,
			"cus_checkout_race",
			"sub_checkout_race",
		)
		reconcileResult <- err
	})
	wait.Go(func() {
		<-start
		_, err := userRepo.DeleteAccountIfAllowed(context.Background(), "checkout-race-user", eventTime)
		deleteResult <- err
	})
	close(start)
	wait.Wait()
	reconcileErr := <-reconcileResult
	deleteErr := <-deleteResult

	reconcileWon := reconcileErr == nil && errors.Is(deleteErr, repository.ErrAccountDeletionBlocked)
	deleteWon := deleteErr == nil && errors.Is(reconcileErr, repository.ErrSubscriptionNotFound)
	if !reconcileWon && !deleteWon {
		t.Fatalf("ReconcileProviderIdentifiers/DeleteAccountIfAllowed errors = %v/%v", reconcileErr, deleteErr)
	}
}

func TestUserRepositoryPersistenceAndSentinelErrors(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewUserRepository(database)
	now := repositoryTestNow()
	passwordHash := "hash-user-1"

	if _, err := repo.ByID(context.Background(), "missing-user"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("ByID() missing error = %v, want ErrUserNotFound", err)
	}

	seedUserWithEmail(t, database, "user-1", "user-1@example.com")
	user, err := repo.ByID(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("ByID() error = %v", err)
	}
	if user.ID != "user-1" || user.PasswordHash == nil || *user.PasswordHash != passwordHash {
		t.Fatalf("ByID() = %#v, want seeded user", user)
	}
	if !user.RequiresOnboarding() {
		t.Fatal("ByID() RequiresOnboarding() = false, want true for nil onboarded_at")
	}

	user.Email = "updated@example.com"
	user.PendingEmail = new("pending@example.com")
	onboardedAt := timestamp.Ptr(now.Add(2 * time.Minute))
	user.OnboardedAt = onboardedAt
	if err := repo.Update(context.Background(), user); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	updated, err := repo.ByID(context.Background(), user.ID)
	if err != nil {
		t.Fatalf("ByID() after update error = %v", err)
	}
	if updated.Email != "updated@example.com" || updated.PendingEmail == nil || *updated.PendingEmail != "pending@example.com" ||
		updated.OnboardedAt == nil || !updated.OnboardedAt.Equal(onboardedAt.Time) ||
		updated.RequiresOnboarding() {
		t.Fatalf("updated user = %#v", updated)
	}

	if err := repo.Update(context.Background(), &model.User{ID: "missing-user", Email: "missing@example.com"}); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("Update() missing error = %v, want ErrUserNotFound", err)
	}

	seedUserWithEmail(t, database, "user-2", "user-2@example.com")
	user.Email = "user-2@example.com"
	if err := repo.Update(context.Background(), user); !errors.Is(err, repository.ErrDuplicateEmail) {
		t.Fatalf("Update() duplicate email error = %v, want ErrDuplicateEmail", err)
	}

	if err := repo.Delete(context.Background(), "missing-user"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("Delete() missing error = %v, want ErrUserNotFound", err)
	}
	if err := repo.Delete(context.Background(), user.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := repo.ByID(context.Background(), user.ID); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("ByID() after delete error = %v, want ErrUserNotFound", err)
	}
}

func TestUserRepositoryByEmail(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewUserRepository(database)

	seedUserWithEmail(t, database, "user-1", "user@example.com")

	user, err := repo.ByEmail(context.Background(), "user@example.com")
	if err != nil {
		t.Fatalf("ByEmail() error = %v", err)
	}
	if _, err := repo.ByEmail(context.Background(), "other@example.com"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("ByEmail() other email error = %v, want ErrUserNotFound", err)
	}
	if user.ID != "user-1" {
		t.Fatalf("ByEmail() user = %#v, want user-1", user)
	}

	if _, err := repo.ByEmail(context.Background(), "missing@example.com"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("ByEmail() missing error = %v, want ErrUserNotFound", err)
	}
}

func TestUserRepositoryConditionalPasswordUpdates(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewUserRepository(database)

	seedUserWithEmail(t, database, "with-password", "with-password@example.com")
	if _, err := repo.SetPasswordIfUnset(context.Background(), "with-password", "new-hash"); !errors.Is(err, repository.ErrPasswordAlreadySet) {
		t.Fatalf("SetPasswordIfUnset() existing password error = %v, want ErrPasswordAlreadySet", err)
	}
	passwordlessEmail := "passwordless@example.com"
	mustExec(t, database, `INSERT INTO users (id, email, password_hash, created_at) VALUES ($1, $2, $3, $4)`, "passwordless", passwordlessEmail, nil, timestamp.From(repositoryTestNow()))
	updated, err := repo.SetPasswordIfUnset(context.Background(), "passwordless", "configured-hash")
	if err != nil {
		t.Fatalf("SetPasswordIfUnset() passwordless error = %v", err)
	}
	if updated.PasswordHash == nil || *updated.PasswordHash != "configured-hash" {
		t.Fatalf("SetPasswordIfUnset() updated user = %#v, want configured hash", updated)
	}
	if _, err := repo.SetPasswordIfUnset(context.Background(), "missing-user", "hash"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("SetPasswordIfUnset() missing user error = %v, want ErrUserNotFound", err)
	}

	removed, err := repo.RemovePasswordIfSet(context.Background(), "with-password")
	if err != nil {
		t.Fatalf("RemovePasswordIfSet() error = %v", err)
	}
	if removed.PasswordHash != nil {
		t.Fatalf("RemovePasswordIfSet() user = %#v, want nil password hash", removed)
	}
	if _, err := repo.RemovePasswordIfSet(context.Background(), "with-password"); !errors.Is(err, repository.ErrPasswordNotSet) {
		t.Fatalf("RemovePasswordIfSet() passwordless error = %v, want ErrPasswordNotSet", err)
	}
	if _, err := repo.RemovePasswordIfSet(context.Background(), "missing-user"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("RemovePasswordIfSet() missing user error = %v, want ErrUserNotFound", err)
	}
}

func TestUserRepositoryDeleteAccountIfAllowed(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewUserRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	seedUserWithEmail(t, database, "active-paid", "active-paid@example.com")
	seedSubscription(t, database, "subscription-active-paid", "active-paid")
	mustExec(t, database, `UPDATE subscriptions SET plan_id = $1, status = $2 WHERE id = $3`, model.SubscriptionPlanPro, model.SubscriptionStatusActive, "subscription-active-paid")
	if _, err := repo.DeleteAccountIfAllowed(context.Background(), "active-paid", nowTimestamp); !errors.Is(err, repository.ErrAccountDeletionBlocked) {
		t.Fatalf("DeleteAccountIfAllowed() active paid error = %v, want ErrAccountDeletionBlocked", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, "active-paid"); got != 1 {
		t.Fatalf("active-paid user count = %d, want left intact", got)
	}

	seedUserWithEmail(t, database, "future-paid", "future-paid@example.com")
	seedSubscription(t, database, "subscription-future-paid", "future-paid")
	mustExec(
		t,
		database,
		`UPDATE subscriptions SET plan_id = $1, status = $2, current_period_end = $3 WHERE id = $4`,
		model.SubscriptionPlanPro,
		model.SubscriptionStatusCanceled,
		timestamp.From(now.Add(time.Hour)),
		"subscription-future-paid",
	)
	if _, err := repo.DeleteAccountIfAllowed(context.Background(), "future-paid", nowTimestamp); !errors.Is(err, repository.ErrAccountDeletionBlocked) {
		t.Fatalf("DeleteAccountIfAllowed() future paid error = %v, want ErrAccountDeletionBlocked", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, "future-paid"); got != 1 {
		t.Fatalf("future-paid user count = %d, want left intact", got)
	}

	seedUserWithEmail(t, database, "allowed-user", "allowed@example.com")
	seedSubscription(t, database, "subscription-allowed", "allowed-user")
	mustExec(t, database, `INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES ($1, $2, $3, $4, $5)`, "profile-allowed", "allowed-user", "Ada", nowTimestamp, nowTimestamp)
	file := seedFile(t, database, "file-allowed", "allowed-user", "allowed-user", model.FileTypeAvatar, now)
	deleted, err := repo.DeleteAccountIfAllowed(context.Background(), "allowed-user", nowTimestamp)
	if err != nil {
		t.Fatalf("DeleteAccountIfAllowed() allowed error = %v", err)
	}
	if deleted.Email != "allowed@example.com" ||
		deleted.DisplayName != "Ada" ||
		len(deleted.CleanupJobs) != 1 ||
		deleted.CleanupJobs[0].StoragePath != file.StoragePath {
		t.Fatalf("DeleteAccountIfAllowed() = %#v, want deletion side-effect data", deleted)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, "allowed-user"); got != 0 {
		t.Fatalf("allowed user count after delete = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM files WHERE user_id = $1`, "allowed-user"); got != 0 {
		t.Fatalf("allowed user file count after delete = %d, want cascade delete", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM object_cleanup_jobs WHERE storage_path = $1`, file.StoragePath); got != 1 {
		t.Fatalf("allowed user object cleanup count = %d, want 1 durable job", got)
	}
}

func TestUserRepositoryDeleteAccountRelationshipMatrix(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewUserRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)
	future := timestamp.From(now.Add(time.Hour))
	past := timestamp.From(now.Add(-time.Hour))
	customerID := "cus_deletion_guard"
	providerSubscriptionID := "sub_deletion_guard"

	tests := []struct {
		name                   string
		status                 model.SubscriptionStatus
		provider               model.SubscriptionProvider
		plan                   model.SubscriptionPlanID
		customerID             *string
		providerSubscriptionID *string
		periodEnd              *timestamp.Time
		blocked                bool
	}{
		{name: "free without provider relationship", status: model.SubscriptionStatusActive, provider: model.ProviderNone, plan: model.SubscriptionPlanFree},
		{name: "identifier-only active", status: model.SubscriptionStatusActive, plan: model.SubscriptionPlanFree, customerID: &customerID, providerSubscriptionID: &providerSubscriptionID, blocked: true},
		{name: "trialing", status: model.SubscriptionStatusTrialing, provider: model.ProviderStripe, plan: model.SubscriptionPlanFree, blocked: true},
		{name: "past due", status: model.SubscriptionStatusPastDue, provider: model.ProviderStripe, plan: model.SubscriptionPlanFree, periodEnd: &past, blocked: true},
		{name: "incomplete", status: model.SubscriptionStatusIncomplete, provider: model.ProviderStripe, plan: model.SubscriptionPlanFree, blocked: true},
		{name: "paused", status: model.SubscriptionStatusPaused, provider: model.ProviderStripe, plan: model.SubscriptionPlanFree, blocked: true},
		{name: "unpaid", status: model.SubscriptionStatusUnpaid, provider: model.ProviderStripe, plan: model.SubscriptionPlanFree, blocked: true},
		{name: "incomplete expired", status: model.SubscriptionStatusIncompleteExpired, provider: model.ProviderStripe, plan: model.SubscriptionPlanPro, providerSubscriptionID: &providerSubscriptionID},
		{name: "cancelled future period", status: model.SubscriptionStatusCanceled, provider: model.ProviderStripe, plan: model.SubscriptionPlanPro, periodEnd: &future, blocked: true},
		{name: "cancelled past period", status: model.SubscriptionStatusCanceled, provider: model.ProviderStripe, plan: model.SubscriptionPlanPro, periodEnd: &past},
	}

	for index, test := range tests {
		userID := fmt.Sprintf("deletion-matrix-user-%d", index)
		subscriptionID := fmt.Sprintf("deletion-matrix-subscription-%d", index)
		seedUserWithEmail(t, database, userID, userID+"@example.com")
		seedSubscription(t, database, subscriptionID, userID)
		mustExec(
			t,
			database,
			`UPDATE subscriptions
			SET status = $1, provider = $2, plan_id = $3,
			    provider_customer_id = $4, provider_subscription_id = $5,
			    current_period_end = $6
			WHERE id = $7`,
			test.status,
			test.provider,
			test.plan,
			test.customerID,
			test.providerSubscriptionID,
			test.periodEnd,
			subscriptionID,
		)

		_, err := repo.DeleteAccountIfAllowed(context.Background(), userID, nowTimestamp)
		if test.blocked && !errors.Is(err, repository.ErrAccountDeletionBlocked) {
			t.Fatalf("%s DeleteAccountIfAllowed() error = %v, want ErrAccountDeletionBlocked", test.name, err)
		}
		if !test.blocked && err != nil {
			t.Fatalf("%s DeleteAccountIfAllowed() error = %v, want nil", test.name, err)
		}

		wantUsers := 0
		if test.blocked {
			wantUsers = 1
		}
		if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, userID); got != wantUsers {
			t.Fatalf("%s user count = %d, want %d", test.name, got, wantUsers)
		}
	}
}

func TestProfileRepositoryUniquenessAndNotFound(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUserWithEmail(t, database, "user-1", "user@example.com")
	seedUserWithEmail(t, database, "user-2", "other@example.com")
	repo := repository.NewProfileRepository(database)

	if _, err := repo.ByUserID(context.Background(), "missing-user"); !errors.Is(err, repository.ErrProfileNotFound) {
		t.Fatalf("ByUserID() missing error = %v, want ErrProfileNotFound", err)
	}

	profile := &model.Profile{UserID: "user-1", Name: "Ada"}
	if err := repo.Create(context.Background(), profile); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if profile.ID == "" || profile.CreatedAt.IsZero() || profile.UpdatedAt.IsZero() {
		t.Fatalf("Create() did not fill defaults: %#v", profile)
	}

	loaded, err := repo.ByUserID(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("ByUserID() error = %v", err)
	}
	if loaded.Name != "Ada" {
		t.Fatalf("ByUserID() name = %q, want Ada", loaded.Name)
	}

	duplicate := &model.Profile{ID: "profile-duplicate", UserID: "user-1", Name: "Duplicate"}
	if err := repo.Create(context.Background(), duplicate); err == nil {
		t.Fatal("Create() duplicate profile error = nil, want unique constraint error")
	}

	updated, err := repo.UpdateName(context.Background(), "user-1", "Grace")
	if err != nil {
		t.Fatalf("UpdateName() error = %v", err)
	}
	if updated.Name != "Grace" || updated.UserID != "user-1" {
		t.Fatalf("UpdateName() = %#v", updated)
	}

	if _, err := repo.UpdateName(context.Background(), "user-2", "No Profile"); !errors.Is(err, repository.ErrProfileNotFound) {
		t.Fatalf("UpdateName() missing error = %v, want ErrProfileNotFound", err)
	}
}

func TestAuthIdentityRepositoryUniquenessAndScoping(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	repo := repository.NewAuthIdentityRepository(database)

	seedAuthIdentity(t, database, "identity-google", "user-1", model.OAuthProviderGoogle, "google-subject-1")
	seedAuthIdentity(t, database, "identity-github", "user-1", model.OAuthProviderGitHub, "github-subject-1")

	bySubject, err := repo.ByProviderSubject(context.Background(), model.OAuthProviderGoogle, "google-subject-1")
	if err != nil {
		t.Fatalf("ByProviderSubject() error = %v", err)
	}
	if bySubject.UserID != "user-1" {
		t.Fatalf("ByProviderSubject() userID = %q, want user-1", bySubject.UserID)
	}

	if _, err := repo.ByUserProvider(context.Background(), "user-2", model.OAuthProviderGoogle); !errors.Is(err, repository.ErrAuthIdentityNotFound) {
		t.Fatalf("ByUserProvider() wrong user error = %v, want ErrAuthIdentityNotFound", err)
	}

	identities, err := repo.ListByUser(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("ListByUser() error = %v", err)
	}
	if len(identities) != 2 || identities[0].Provider != model.OAuthProviderGitHub || identities[1].Provider != model.OAuthProviderGoogle {
		t.Fatalf("ListByUser() = %#v, want github then google", identities)
	}

	count, err := repo.CountByUser(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("CountByUser() error = %v", err)
	}
	if count != 2 {
		t.Fatalf("CountByUser() = %d, want 2", count)
	}

	if err := repo.DeleteByUserProvider(context.Background(), "user-2", model.OAuthProviderGoogle); !errors.Is(err, repository.ErrAuthIdentityNotFound) {
		t.Fatalf("DeleteByUserProvider() wrong user error = %v, want ErrAuthIdentityNotFound", err)
	}
	if err := repo.DeleteByUserProvider(context.Background(), "user-1", model.OAuthProviderGitHub); err != nil {
		t.Fatalf("DeleteByUserProvider() error = %v", err)
	}
	if _, err := repo.ByUserProvider(context.Background(), "user-1", model.OAuthProviderGitHub); !errors.Is(err, repository.ErrAuthIdentityNotFound) {
		t.Fatalf("ByUserProvider() after delete error = %v, want ErrAuthIdentityNotFound", err)
	}
}

func TestAuthIdentityRepositoryMarkUsed(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	repo := repository.NewAuthIdentityRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)
	identity := &model.AuthIdentity{
		ID:              "identity-google",
		UserID:          "user-1",
		Provider:        model.OAuthProviderGoogle,
		ProviderSubject: "google-subject-1",
		ProviderEmail:   "user-1-google@example.com",
		CreatedAt:       nowTimestamp,
		UpdatedAt:       nowTimestamp,
	}
	seedAuthIdentity(t, database, identity.ID, identity.UserID, identity.Provider, identity.ProviderSubject)

	usedAt := now.Add(5 * time.Minute)
	if err := repo.MarkUsed(context.Background(), identity.ID, timestamp.From(usedAt)); err != nil {
		t.Fatalf("MarkUsed() error = %v", err)
	}
	marked, err := repo.ByUserProvider(context.Background(), "user-1", model.OAuthProviderGoogle)
	if err != nil {
		t.Fatalf("ByUserProvider() after MarkUsed error = %v", err)
	}
	if marked.ProviderEmail != identity.ProviderEmail || marked.LastUsedAt == nil || !marked.LastUsedAt.Equal(usedAt) || !marked.UpdatedAt.Equal(usedAt) {
		t.Fatalf("marked identity = %#v", marked)
	}

	refreshedAt := now.Add(10 * time.Minute)
	if err := repo.MarkUsedWithProviderEmail(context.Background(), identity.ID, "fresh@example.com", timestamp.From(refreshedAt)); err != nil {
		t.Fatalf("MarkUsedWithProviderEmail() error = %v", err)
	}
	marked, err = repo.ByUserProvider(context.Background(), "user-1", model.OAuthProviderGoogle)
	if err != nil {
		t.Fatalf("ByUserProvider() after MarkUsedWithProviderEmail error = %v", err)
	}
	if marked.ProviderEmail != "fresh@example.com" || marked.LastUsedAt == nil || !marked.LastUsedAt.Equal(refreshedAt) || !marked.UpdatedAt.Equal(refreshedAt) {
		t.Fatalf("marked identity with provider email = %#v", marked)
	}

	if err := repo.MarkUsed(context.Background(), "missing-identity", timestamp.From(usedAt)); !errors.Is(err, repository.ErrAuthIdentityNotFound) {
		t.Fatalf("MarkUsed() missing error = %v, want ErrAuthIdentityNotFound", err)
	}
	if err := repo.MarkUsedWithProviderEmail(context.Background(), "missing-identity", "x@example.com", timestamp.From(usedAt)); !errors.Is(err, repository.ErrAuthIdentityNotFound) {
		t.Fatalf("MarkUsedWithProviderEmail() missing error = %v, want ErrAuthIdentityNotFound", err)
	}
}
