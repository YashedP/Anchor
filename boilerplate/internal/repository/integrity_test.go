//nolint:testpackage,paralleltest // These integration tests share Goose's process-global migration state.
package repository

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/model"
)

func newTestDB(t *testing.T) *sqlx.DB {
	t.Helper()

	connection := filepath.Join(t.TempDir(), "test.db") +
		"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"

	database, err := db.Init("sqlite", connection)
	if err != nil {
		t.Fatalf("initialize test database: %v", err)
	}

	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
	})

	if err := db.RunMigrations(database.DB, "sqlite"); err != nil {
		t.Fatalf("run test migrations: %v", err)
	}

	return database
}

func testAccount(now time.Time) (*model.User, *model.Profile, *model.Subscription) {
	userID := uuid.New().String()

	return &model.User{
			ID:        userID,
			Email:     userID + "@example.com",
			CreatedAt: now,
		}, &model.Profile{
			ID:        uuid.New().String(),
			UserID:    userID,
			Name:      "",
			CreatedAt: now,
			UpdatedAt: now,
		}, &model.Subscription{
			ID:        uuid.New().String(),
			UserID:    userID,
			PlanID:    model.SubscriptionPlanFree,
			Status:    model.SubscriptionStatusActive,
			Provider:  model.ProviderNone,
			CreatedAt: now,
			UpdatedAt: now,
		}
}

func provisionTestAccount(t *testing.T, database *sqlx.DB) (*model.User, *model.Profile, *model.Subscription) {
	t.Helper()

	user, profile, subscription := testAccount(time.Now())
	if err := NewAuthRepository(database).ProvisionAccount(
		context.Background(),
		user,
		profile,
		subscription,
	); err != nil {
		t.Fatalf("provision test account: %v", err)
	}

	return user, profile, subscription
}

func TestProvisionAccountRollsBack(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()

	if _, err := database.ExecContext(ctx, `
		CREATE TRIGGER fail_profile_insert
		BEFORE INSERT ON profiles
		BEGIN
			SELECT RAISE(FAIL, 'profile insert failed');
		END
	`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	user, profile, subscription := testAccount(time.Now())

	err := NewAuthRepository(database).ProvisionAccount(ctx, user, profile, subscription)
	if err == nil {
		t.Fatal("expected provisioning failure")
	}

	var count int
	if err := database.GetContext(ctx, &count, `SELECT COUNT(*) FROM users WHERE id = $1`, user.ID); err != nil {
		t.Fatalf("count rolled back user: %v", err)
	}

	if count != 0 {
		t.Fatalf("expected user rollback, found %d rows", count)
	}
}

func TestUserUpdateSentinels(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	userRepo := NewUserRepository(database)

	first, _, _ := provisionTestAccount(t, database)
	second, _, _ := provisionTestAccount(t, database)

	second.Email = first.Email
	if err := userRepo.Update(ctx, second); !errors.Is(err, ErrDuplicateEmail) {
		t.Fatalf("expected duplicate email, got %v", err)
	}

	missing := *first

	missing.ID = uuid.New().String()
	if err := userRepo.Update(ctx, &missing); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("expected user not found, got %v", err)
	}
}

func TestConsumeTokenRequiresPurpose(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	user, _, _ := provisionTestAccount(t, database)
	tokenRepo := NewTokenRepository(database)

	token := &model.Token{
		UserID:    user.ID,
		Type:      model.TokenTypeForgotPassword,
		Token:     uuid.New().String(),
		ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := tokenRepo.Create(ctx, token); err != nil {
		t.Fatalf("create token: %v", err)
	}

	if _, err := tokenRepo.ConsumeToken(ctx, token.Token, model.TokenTypeMagicLink); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("expected wrong-purpose rejection, got %v", err)
	}

	if _, err := tokenRepo.ConsumeToken(ctx, token.Token, model.TokenTypeForgotPassword); err != nil {
		t.Fatalf("consume correct-purpose token: %v", err)
	}

	if _, err := tokenRepo.ConsumeToken(ctx, token.Token, model.TokenTypeForgotPassword); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("expected one-time token rejection, got %v", err)
	}
}

func TestPasswordChangeRevokesOtherSessions(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	user, _, _ := provisionTestAccount(t, database)
	sessionRepo := NewSessionRepository(database)
	now := time.Now()

	oldHash, err := bcrypt.GenerateFromPassword([]byte("current-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash current password: %v", err)
	}

	oldHashString := string(oldHash)

	user.PasswordHash = &oldHashString
	if err := NewUserRepository(database).Update(ctx, user); err != nil {
		t.Fatalf("set current password: %v", err)
	}

	current := testSession(user.ID, now)
	other := testSession(user.ID, now)

	if err := sessionRepo.Create(ctx, current); err != nil {
		t.Fatalf("create current session: %v", err)
	}

	if err := sessionRepo.Create(ctx, other); err != nil {
		t.Fatalf("create other session: %v", err)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte("replacement-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}

	if err := NewAuthRepository(database).UpdatePasswordAndRevokeOthers(
		ctx,
		user.ID,
		current.ID,
		oldHashString,
		string(hash),
		now.Add(time.Minute),
	); err != nil {
		t.Fatalf("change password: %v", err)
	}

	assertSessionRevoked(t, database, current.ID, false)
	assertSessionRevoked(t, database, other.ID, true)
}

func TestCompletePasswordResetIsAtomic(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	user, _, _ := provisionTestAccount(t, database)
	sessionRepo := NewSessionRepository(database)
	now := time.Now()

	oldSession := testSession(user.ID, now)
	if err := sessionRepo.Create(ctx, oldSession); err != nil {
		t.Fatalf("create old session: %v", err)
	}

	grantHash := "grant-" + uuid.New().String()
	if _, err := database.ExecContext(ctx, `
		INSERT INTO password_reset_grants (id, user_id, token_hash, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5)
	`, uuid.New().String(), user.ID, grantHash, now.Add(time.Hour), now); err != nil {
		t.Fatalf("create reset grant: %v", err)
	}

	newSession := testSession("", now)
	passwordHash := "$2a$10$X123456789012345678901u12345678901234567890123456789012"

	recoveredUser, err := NewAuthRepository(database).CompletePasswordReset(
		ctx,
		grantHash,
		passwordHash,
		newSession,
		now.Add(time.Minute),
	)
	if err != nil {
		t.Fatalf("complete password reset: %v", err)
	}

	if recoveredUser.ID != user.ID {
		t.Fatalf("expected user %s, got %s", user.ID, recoveredUser.ID)
	}

	assertSessionRevoked(t, database, oldSession.ID, true)
	assertSessionRevoked(t, database, newSession.ID, false)

	if _, err := NewAuthRepository(database).CompletePasswordReset(
		ctx,
		grantHash,
		passwordHash,
		testSession("", now),
		now.Add(2*time.Minute),
	); !errors.Is(err, ErrPasswordResetGrantNotFound) {
		t.Fatalf("expected consumed grant rejection, got %v", err)
	}
}

func TestGoalCreationRollbackAndOwnership(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	firstUser, _, _ := provisionTestAccount(t, database)
	secondUser, _, _ := provisionTestAccount(t, database)
	goalRepo := NewGoalRepository(database)
	entryRepo := NewGoalEntryRepository(database)

	if _, err := database.ExecContext(ctx, `
		CREATE TRIGGER fail_second_goal_entry
		BEFORE INSERT ON goal_entries
		WHEN NEW.step = 2
		BEGIN
			SELECT RAISE(FAIL, 'entry insert failed');
		END
	`); err != nil {
		t.Fatalf("create goal failure trigger: %v", err)
	}

	failedGoal := testGoal(firstUser.ID)
	if err := goalRepo.CreateWithEntries(ctx, failedGoal, 3); err == nil {
		t.Fatal("expected goal creation failure")
	}

	var count int
	if err := database.GetContext(ctx, &count, `SELECT COUNT(*) FROM goals WHERE id = $1`, failedGoal.ID); err != nil {
		t.Fatalf("count rolled back goal: %v", err)
	}

	if count != 0 {
		t.Fatalf("expected goal rollback, found %d rows", count)
	}

	if _, err := database.ExecContext(ctx, `DROP TRIGGER fail_second_goal_entry`); err != nil {
		t.Fatalf("drop goal failure trigger: %v", err)
	}

	goal := testGoal(firstUser.ID)
	if err := goalRepo.CreateWithEntries(ctx, goal, 3); err != nil {
		t.Fatalf("create goal: %v", err)
	}

	entries, err := entryRepo.Entries(ctx, secondUser.ID, goal.ID)
	if err != nil {
		t.Fatalf("query unowned entries: %v", err)
	}

	if len(entries) != 0 {
		t.Fatalf("expected no unowned entries, got %d", len(entries))
	}

	if err := entryRepo.UpdateEntry(ctx, secondUser.ID, goal.ID, 1, "unauthorized", nil); !errors.Is(err, ErrGoalEntryNotFound) {
		t.Fatalf("expected unowned update rejection, got %v", err)
	}
}

func TestConcurrentGoalCompletionAdvancesOnce(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	user, _, _ := provisionTestAccount(t, database)
	goalRepo := NewGoalRepository(database)

	goal := testGoal(user.ID)
	if err := goalRepo.CreateWithEntries(ctx, goal, 3); err != nil {
		t.Fatalf("create goal: %v", err)
	}

	start := make(chan struct{})
	results := make(chan error, 2)

	var wait sync.WaitGroup

	for range 2 {
		wait.Go(func() {
			<-start

			_, err := goalRepo.CompleteEntry(ctx, user.ID, goal.ID, 1, 3)
			results <- err
		})
	}

	close(start)
	wait.Wait()
	close(results)

	successes := 0

	for err := range results {
		if err == nil {
			successes++
		}
	}

	if successes != 1 {
		t.Fatalf("expected one successful completion, got %d", successes)
	}

	stored, err := goalRepo.ByID(ctx, user.ID, goal.ID)
	if err != nil {
		t.Fatalf("load completed goal: %v", err)
	}

	if stored.CurrentStep != 1 {
		t.Fatalf("expected current step 1, got %d", stored.CurrentStep)
	}
}

func TestConcurrentGoalUncompletionRewindsOnce(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	user, _, _ := provisionTestAccount(t, database)
	goalRepo := NewGoalRepository(database)
	entryRepo := NewGoalEntryRepository(database)

	goal := testGoal(user.ID)
	if err := goalRepo.CreateWithEntries(ctx, goal, 3); err != nil {
		t.Fatalf("create goal: %v", err)
	}

	if _, err := goalRepo.CompleteEntry(ctx, user.ID, goal.ID, 1, 3); err != nil {
		t.Fatalf("complete entry before concurrent uncomplete: %v", err)
	}

	start := make(chan struct{})
	results := make(chan error, 2)

	var wait sync.WaitGroup

	for range 2 {
		wait.Go(func() {
			<-start

			_, err := goalRepo.UncompleteEntry(ctx, user.ID, goal.ID, 1)
			results <- err
		})
	}

	close(start)
	wait.Wait()
	close(results)

	successes := 0

	for err := range results {
		if err == nil {
			successes++
		}
	}

	if successes != 1 {
		t.Fatalf("expected one successful uncompletion, got %d", successes)
	}

	stored, err := goalRepo.ByID(ctx, user.ID, goal.ID)
	if err != nil {
		t.Fatalf("load uncompleted goal: %v", err)
	}

	if stored.CurrentStep != 0 {
		t.Fatalf("expected current step 0, got %d", stored.CurrentStep)
	}

	entries, err := entryRepo.Entries(ctx, user.ID, goal.ID)
	if err != nil {
		t.Fatalf("load uncompleted entries: %v", err)
	}

	if entries[0].Completed {
		t.Fatal("expected first entry to be incomplete")
	}
}

func TestFileOwnershipAndProviderScopedIdentity(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	firstUser, _, firstSub := provisionTestAccount(t, database)
	secondUser, _, secondSub := provisionTestAccount(t, database)
	fileRepo := NewFileRepository(database)
	subRepo := NewSubscriptionRepository(database)

	file := &model.File{
		ID:          uuid.New().String(),
		UserID:      firstUser.ID,
		OwnerType:   "user",
		OwnerID:     firstUser.ID,
		Type:        model.FileTypeAvatar,
		Filename:    "avatar.png",
		StoragePath: "public/avatars/avatar.png",
		Public:      true,
		CreatedAt:   time.Now(),
	}
	if err := fileRepo.Create(ctx, file); err != nil {
		t.Fatalf("create file: %v", err)
	}

	if _, err := fileRepo.ByID(ctx, secondUser.ID, file.ID); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("expected unowned file rejection, got %v", err)
	}

	if err := fileRepo.Delete(ctx, secondUser.ID, file.ID); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("expected unowned delete rejection, got %v", err)
	}

	customerID := "cus_shared"
	firstSub.Provider = model.ProviderStripe

	firstSub.ProviderCustomerID = &customerID
	if err := subRepo.Update(ctx, firstSub); err != nil {
		t.Fatalf("update first provider identity: %v", err)
	}

	if _, err := subRepo.ByProviderCustomerID(ctx, model.ProviderStripe, customerID); err != nil {
		t.Fatalf("lookup provider customer: %v", err)
	}

	if _, err := subRepo.ByProviderCustomerID(ctx, "other", customerID); !errors.Is(err, ErrSubscriptionNotFound) {
		t.Fatalf("expected provider isolation, got %v", err)
	}

	secondSub.Provider = model.ProviderStripe
	secondSub.ProviderCustomerID = &customerID

	if err := subRepo.Update(ctx, secondSub); err == nil {
		t.Fatal("expected provider-scoped uniqueness violation")
	}
}

func TestReplaceAvatarRollsBackPreviousRecord(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	user, _, _ := provisionTestAccount(t, database)
	fileRepo := NewFileRepository(database)

	previous := &model.File{
		ID:          uuid.New().String(),
		UserID:      user.ID,
		OwnerType:   "user",
		OwnerID:     user.ID,
		Type:        model.FileTypeAvatar,
		Filename:    "old.png",
		StoragePath: "public/avatars/old.png",
		Public:      true,
		CreatedAt:   time.Now(),
	}
	if err := fileRepo.Create(ctx, previous); err != nil {
		t.Fatalf("create previous avatar: %v", err)
	}

	if _, err := database.ExecContext(ctx, `
		CREATE TRIGGER fail_replacement_avatar
		BEFORE INSERT ON files
		WHEN NEW.storage_path = 'public/avatars/new.png'
		BEGIN
			SELECT RAISE(FAIL, 'replacement failed');
		END
	`); err != nil {
		t.Fatalf("create replacement trigger: %v", err)
	}

	replacement := *previous
	replacement.ID = uuid.New().String()
	replacement.Filename = "new.png"
	replacement.StoragePath = "public/avatars/new.png"

	if _, err := fileRepo.ReplaceAvatar(ctx, &replacement); err == nil {
		t.Fatal("expected avatar replacement failure")
	}

	stored, err := fileRepo.FileByType(ctx, user.ID, "user", user.ID, model.FileTypeAvatar)
	if err != nil {
		t.Fatalf("load previous avatar after rollback: %v", err)
	}

	if stored.ID != previous.ID {
		t.Fatalf("stored avatar = %s, want previous %s", stored.ID, previous.ID)
	}
}

func testSession(userID string, now time.Time) *model.Session {
	return &model.Session{
		ID:         uuid.New().String(),
		UserID:     userID,
		TokenHash:  uuid.New().String(),
		UserAgent:  "test",
		IPAddress:  "127.0.0.1",
		ExpiresAt:  now.Add(time.Hour),
		CreatedAt:  now,
		LastSeenAt: now,
	}
}

func testGoal(userID string) *model.Goal {
	now := time.Now()

	return &model.Goal{
		ID:          uuid.New().String(),
		UserID:      userID,
		Title:       "Test goal",
		Description: "Test description",
		Status:      model.GoalStatusActive,
		CurrentStep: 0,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

func assertSessionRevoked(t *testing.T, database *sqlx.DB, sessionID string, want bool) {
	t.Helper()

	var revokedAt *time.Time
	if err := database.Get(&revokedAt, `SELECT revoked_at FROM sessions WHERE id = $1`, sessionID); err != nil {
		t.Fatalf("load session %s: %v", sessionID, err)
	}

	if got := revokedAt != nil; got != want {
		t.Fatalf("session %s revoked=%t, want %t", sessionID, got, want)
	}
}

func TestProviderLookupErrorMessageIncludesOperation(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	repo := NewSubscriptionRepository(database)

	_, err := repo.ByProviderSubscriptionID(ctx, model.ProviderStripe, "missing")
	if !errors.Is(err, ErrSubscriptionNotFound) {
		t.Fatalf("expected subscription not found, got %v", err)
	}

	if got := fmt.Sprint(err); got != ErrSubscriptionNotFound.Error() {
		t.Fatalf("unexpected sentinel message %q", got)
	}
}

func TestProviderEventsAreIdempotentOrderedAndTransactional(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	_, _, subscription := provisionTestAccount(t, database)
	repo := NewSubscriptionRepository(database)

	base := time.Now().UTC().Truncate(time.Second)
	cancelled := model.SubscriptionStatusCancelled
	active := model.SubscriptionStatusActive

	newer := model.ProviderEvent{
		Provider:  model.ProviderStripe,
		ID:        "evt_newer",
		Type:      "customer.subscription.updated",
		CreatedAt: base.Add(time.Minute),
	}

	applied, err := repo.ApplyProviderEvent(ctx, newer, subscription.ID, 200, model.ProviderSubscriptionUpdate{
		Status: &cancelled,
	})

	if err != nil || !applied {
		t.Fatalf("apply newer event: applied=%t err=%v", applied, err)
	}

	applied, err = repo.ApplyProviderEvent(ctx, newer, subscription.ID, 200, model.ProviderSubscriptionUpdate{
		Status: &active,
	})
	if err != nil || applied {
		t.Fatalf("duplicate event: applied=%t err=%v", applied, err)
	}

	stale := model.ProviderEvent{
		Provider:  model.ProviderStripe,
		ID:        "evt_stale",
		Type:      "customer.subscription.created",
		CreatedAt: base,
	}

	applied, err = repo.ApplyProviderEvent(ctx, stale, subscription.ID, 300, model.ProviderSubscriptionUpdate{
		Status: &active,
	})

	if err != nil || applied {
		t.Fatalf("stale event: applied=%t err=%v", applied, err)
	}

	stored, err := repo.ByUserID(ctx, subscription.UserID)
	if err != nil {
		t.Fatalf("load subscription after events: %v", err)
	}

	if stored.Status != cancelled {
		t.Fatalf("status = %q, want %q", stored.Status, cancelled)
	}

	equalHigher := model.ProviderEvent{
		Provider:  model.ProviderStripe,
		ID:        "evt_equal_higher",
		Type:      "invoice.payment_succeeded",
		CreatedAt: newer.CreatedAt,
	}

	applied, err = repo.ApplyProviderEvent(ctx, equalHigher, subscription.ID, 400, model.ProviderSubscriptionUpdate{
		Status: &active,
	})

	if err != nil || !applied {
		t.Fatalf("equal-time higher-rank event: applied=%t err=%v", applied, err)
	}

	proPlan := model.SubscriptionPlanPro
	created := model.ProviderEvent{
		Provider:  model.ProviderStripe,
		ID:        "evt_created",
		Type:      "customer.subscription.created",
		CreatedAt: base.Add(2 * time.Minute),
	}

	applied, err = repo.ApplyProviderEvent(ctx, created, subscription.ID, 300, model.ProviderSubscriptionUpdate{
		PlanID: &proPlan,
	})
	if err != nil || !applied {
		t.Fatalf("apply provider plan event: applied=%t err=%v", applied, err)
	}

	statusOnly := model.ProviderEvent{
		Provider:  model.ProviderStripe,
		ID:        "evt_status_only",
		Type:      "invoice.payment_succeeded",
		CreatedAt: base.Add(3 * time.Minute),
	}

	applied, err = repo.ApplyProviderEvent(ctx, statusOnly, subscription.ID, 400, model.ProviderSubscriptionUpdate{
		Status: &active,
	})
	if err != nil || !applied {
		t.Fatalf("apply status-only event: applied=%t err=%v", applied, err)
	}

	stored, err = repo.ByUserID(ctx, subscription.UserID)
	if err != nil {
		t.Fatalf("load subscription after partial update: %v", err)
	}

	if stored.PlanID != proPlan {
		t.Fatalf("status-only event reset plan to %q", stored.PlanID)
	}

	missingEvent := model.ProviderEvent{
		Provider:  model.ProviderStripe,
		ID:        "evt_missing",
		Type:      "customer.subscription.updated",
		CreatedAt: base.Add(4 * time.Minute),
	}
	if _, err := repo.ApplyProviderEvent(
		ctx,
		missingEvent,
		"missing",
		200,
		model.ProviderSubscriptionUpdate{Status: &cancelled},
	); !errors.Is(err, ErrSubscriptionNotFound) {
		t.Fatalf("expected missing subscription, got %v", err)
	}

	var missingCount int
	if err := database.GetContext(
		ctx,
		&missingCount,
		`SELECT COUNT(*) FROM provider_events WHERE provider = $1 AND event_id = $2`,
		model.ProviderStripe,
		missingEvent.ID,
	); err != nil {
		t.Fatalf("count rolled back provider event: %v", err)
	}

	if missingCount != 0 {
		t.Fatalf("failed mutation recorded %d provider events", missingCount)
	}
}
