//nolint:wsl_v5 // Service tests group setup, action, and assertions tightly for readability.
package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var errBillingStateUnavailable = errors.New("billing state unavailable")

func TestAuthServiceUpdatePassword(t *testing.T) {
	t.Parallel()

	newFixture := func(t *testing.T) *authServiceFixture {
		t.Helper()

		fixture := newAuthServiceFixture(t)
		now := timestamp.Now()
		fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{
			ID: serviceTestSessionID, UserID: serviceTestUserID, TokenHash: "current-hash",
			ExpiresAt: now.Add(time.Hour), CreatedAt: now, LastSeenAt: now, RecentAuthVerifiedAt: now,
		}

		return fixture
	}

	t.Run("rejects passwordless and wrong current password", func(t *testing.T) {
		t.Parallel()

		fixture := newFixture(t)
		userRepo, svc := fixture.userRepo, fixture.service
		userRepo.users[serviceTestUserID] = testUser(t, serviceTestUserID, "user@example.com", "", true)

		if _, err := svc.UpdatePassword(context.Background(), serviceTestUserID, serviceTestSessionID, "old", "new"); !errors.Is(err, service.ErrPasswordlessPasswordUpdate) {
			t.Fatalf("UpdatePassword() passwordless error = %v, want ErrPasswordlessPasswordUpdate", err)
		}

		userRepo.users[serviceTestUserID] = testUser(t, serviceTestUserID, "user@example.com", "old-password", true)
		if _, err := svc.UpdatePassword(context.Background(), serviceTestUserID, serviceTestSessionID, "wrong", "new"); !errors.Is(err, service.ErrInvalidCurrentPassword) {
			t.Fatalf("UpdatePassword() wrong password error = %v, want ErrInvalidCurrentPassword", err)
		}
	})

	// Hypothesis (audit): a revoked but unexpired access token plus the
	// password can still change the password, or learns whether a guessed
	// password is right.
	t.Run("requires the caller's session before checking the password", func(t *testing.T) {
		t.Parallel()

		fixture := newFixture(t)
		fixture.userRepo.users[serviceTestUserID] = testUser(t, serviceTestUserID, "user@example.com", "old-password", true)
		delete(fixture.sessionRepo.sessionsByID, serviceTestSessionID)

		for _, guess := range []string{"old-password", "wrong"} {
			if _, err := fixture.service.UpdatePassword(context.Background(), serviceTestUserID, serviceTestSessionID, guess, "new-password"); !errors.Is(err, service.ErrSessionNotActive) {
				t.Fatalf("UpdatePassword(revoked session) error = %v, want ErrSessionNotActive", err)
			}
		}
		if fixture.authRepo.updatePasswordUserID != "" {
			t.Fatal("a revoked session reached the password change")
		}

		fixture.authRepo.updatePasswordErr = repository.ErrSessionNotFound
		fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{
			ID: serviceTestSessionID, UserID: serviceTestUserID, ExpiresAt: timestamp.Now().Add(time.Hour),
		}
		if _, err := fixture.service.UpdatePassword(context.Background(), serviceTestUserID, serviceTestSessionID, "old-password", "new-password"); !errors.Is(err, service.ErrSessionNotActive) {
			t.Fatalf("UpdatePassword(session revoked concurrently) error = %v, want ErrSessionNotActive", err)
		}
	})

	t.Run("maps concurrent password state change and replaces the session", func(t *testing.T) {
		t.Parallel()

		fixture := newFixture(t)
		authRepo, svc := fixture.authRepo, fixture.service
		authRepo.updatePasswordErr = repository.ErrPasswordStateChanged
		fixture.userRepo.users[serviceTestUserID] = testUser(t, serviceTestUserID, "user@example.com", "old-password", true)

		if _, err := svc.UpdatePassword(context.Background(), serviceTestUserID, serviceTestSessionID, "old-password", "new-password"); !errors.Is(err, service.ErrInvalidCurrentPassword) {
			t.Fatalf("UpdatePassword() concurrent change error = %v, want ErrInvalidCurrentPassword", err)
		}

		authRepo.updatePasswordErr = nil
		start, err := svc.UpdatePassword(context.Background(), serviceTestUserID, serviceTestSessionID, "old-password", "new-password")
		if err != nil {
			t.Fatalf("UpdatePassword() error = %v", err)
		}
		if start.Session.ID == serviceTestSessionID || start.RefreshToken == "" || start.AccessToken.Value == "" {
			t.Fatalf("UpdatePassword() start = %#v, want a new session with both tokens", start)
		}
		claims, err := fixture.accessTokens.Verify(start.AccessToken.Value)
		if err != nil || claims.SessionID != start.Session.ID {
			t.Fatalf("new access token claims = %#v, %v; want the replacement session", claims, err)
		}

		if authRepo.updatePasswordUserID != serviceTestUserID ||
			authRepo.updatePasswordSessionID != serviceTestSessionID ||
			authRepo.updatePasswordExpectedHash == "" ||
			authRepo.updatePasswordNewHash == "" ||
			authRepo.updatePasswordExpectedHash == authRepo.updatePasswordNewHash {
			t.Fatalf("UpdatePasswordAndReplaceSession() = user:%q session:%q old:%q new:%q",
				authRepo.updatePasswordUserID,
				authRepo.updatePasswordSessionID,
				authRepo.updatePasswordExpectedHash,
				authRepo.updatePasswordNewHash,
			)
		}
	})
}

func TestUserServiceCompleteOnboarding(t *testing.T) {
	t.Parallel()

	userRepo := newFakeUserRepo()
	emailService := &fakeEmailService{notificationErr: errWelcomeEmailDown}
	svc := service.NewUserService(userRepo, &fakeUserObjectCleanup{}, emailService)

	if err := svc.CompleteOnboarding(context.Background(), serviceTestUserID, serviceTestDisplayName); err != nil {
		t.Fatalf("CompleteOnboarding() returned best-effort email error = %v", err)
	}

	if userRepo.completedOnboardingUserID != serviceTestUserID ||
		userRepo.completedOnboardingName != serviceTestDisplayName ||
		len(emailService.welcomeEmails) != 1 ||
		emailService.welcomeEmails[0].email != serviceTestOnboardingEmail ||
		emailService.welcomeEmails[0].name != serviceTestDisplayName {
		t.Fatalf("CompleteOnboarding() emails=%#v, want updated profile and welcome email attempt", emailService.welcomeEmails)
	}
}

func TestUserServiceOnboardingLogOmitsDisplayName(t *testing.T) { //nolint:paralleltest // Temporarily replaces the process-global slog default.
	const privateDisplayName = "Private Display Name"

	var logs bytes.Buffer
	originalLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(originalLogger) })

	userRepo := newFakeUserRepo()
	emailService := &fakeEmailService{}
	svc := service.NewUserService(userRepo, &fakeUserObjectCleanup{}, emailService)
	if err := svc.CompleteOnboarding(context.Background(), serviceTestUserID, privateDisplayName); err != nil {
		t.Fatalf("CompleteOnboarding() error = %v", err)
	}

	output := logs.String()
	if !strings.Contains(output, `"msg":"onboarding completed"`) || !strings.Contains(output, `"user_id":"`+serviceTestUserID+`"`) {
		t.Fatalf("CompleteOnboarding() log = %q, want event and user_id", output)
	}
	if strings.Contains(output, privateDisplayName) || strings.Contains(output, `"name":`) {
		t.Fatalf("CompleteOnboarding() log = %q, want no display name", output)
	}
	if userRepo.completedOnboardingName != privateDisplayName || len(emailService.welcomeEmails) != 1 || emailService.welcomeEmails[0].name != privateDisplayName {
		t.Fatalf("CompleteOnboarding() did not preserve display name persistence and welcome email behavior")
	}
}

func TestUserServiceDeleteAccount(t *testing.T) {
	t.Parallel()

	// The paid-period rule itself lives in DeleteAccountIfAllowed SQL and is
	// covered by repository tests; the service maps its sentinel.
	t.Run("maps blocked deletion to active subscription", func(t *testing.T) {
		t.Parallel()

		userRepo := newFakeUserRepo()
		userRepo.deleteAccountErr = repository.ErrAccountDeletionBlocked
		svc := service.NewUserService(userRepo, &fakeUserObjectCleanup{}, &fakeEmailService{})

		if err := svc.DeleteAccount(context.Background(), serviceTestUserID); !errors.Is(err, service.ErrActiveSubscription) {
			t.Fatalf("DeleteAccount() error = %v, want ErrActiveSubscription", err)
		}

		if userRepo.deletedID != "" {
			t.Fatalf("DeleteAccount() deleted user %q despite active paid subscription", userRepo.deletedID)
		}
	})

	t.Run("maps a pending checkout reservation separately", func(t *testing.T) {
		t.Parallel()

		userRepo := newFakeUserRepo()
		userRepo.deleteAccountErr = repository.ErrAccountCheckoutPending
		svc := service.NewUserService(userRepo, &fakeUserObjectCleanup{}, &fakeEmailService{})

		if err := svc.DeleteAccount(context.Background(), serviceTestUserID); !errors.Is(err, service.ErrCheckoutPending) {
			t.Fatalf("DeleteAccount() error = %v, want ErrCheckoutPending", err)
		}
	})

	t.Run("deletes database state before best-effort storage and email", func(t *testing.T) {
		t.Parallel()

		userRepo := newFakeUserRepo()
		userRepo.users[serviceTestUserID] = testUser(t, serviceTestUserID, "user@example.com", "password", true)
		jobs := []*model.ObjectCleanupJob{
			{ID: "job-1", StoragePath: "users/user-1/avatar.jpg"},
		}
		userRepo.accountDeletion = &repository.AccountDeletionData{
			Email:       "user@example.com",
			DisplayName: serviceTestDisplayName,
			CleanupJobs: jobs,
		}
		objectCleanup := &fakeUserObjectCleanup{
			processErr: errStorageDown,
		}
		emailService := &fakeEmailService{err: errEmailDown}
		svc := service.NewUserService(userRepo, objectCleanup, emailService)

		if err := svc.DeleteAccount(context.Background(), serviceTestUserID); err != nil {
			t.Fatalf("DeleteAccount() returned best-effort side-effect error = %v", err)
		}

		if userRepo.deletedID != serviceTestUserID {
			t.Fatalf("DeleteAccount() deleted user = %q, want %q", userRepo.deletedID, serviceTestUserID)
		}

		if len(objectCleanup.jobs) != 1 || objectCleanup.jobs[0].ID != "job-1" {
			t.Fatalf("Process() jobs = %#v, want durable object cleanup job", objectCleanup.jobs)
		}

		if len(emailService.accountDeleted) != 1 || emailService.accountDeleted[0].name != serviceTestDisplayName {
			t.Fatalf("SendAccountDeletedEmail() calls = %#v, want profile display name", emailService.accountDeleted)
		}
	})

	t.Run("profile not found falls back to generic display name", func(t *testing.T) {
		t.Parallel()

		userRepo := newFakeUserRepo()
		userRepo.users[serviceTestUserID] = testUser(t, serviceTestUserID, "user@example.com", "password", true)
		emailService := &fakeEmailService{}
		svc := service.NewUserService(userRepo, &fakeUserObjectCleanup{}, emailService)

		if err := svc.DeleteAccount(context.Background(), serviceTestUserID); err != nil {
			t.Fatalf("DeleteAccount() error = %v", err)
		}

		if len(emailService.accountDeleted) != 1 || emailService.accountDeleted[0].name != "User" {
			t.Fatalf("SendAccountDeletedEmail() calls = %#v, want generic User name", emailService.accountDeleted)
		}
	})
}

func TestGoalServiceCreateEnforcesPlanLimits(t *testing.T) {
	t.Parallel()

	t.Run("free plan limit reached", func(t *testing.T) {
		t.Parallel()

		repo := newFakeGoalRepo()
		repo.count = 3
		svc := service.NewGoalService(repo, &fakeGoalEntryRepo{}, &fakeSubscriptionReader{sub: &model.Subscription{PlanID: model.SubscriptionPlanFree, Status: model.SubscriptionStatusActive}})

		if _, err := svc.Create(context.Background(), serviceTestUserID, "Goal", "Description"); !errors.Is(err, service.ErrGoalLimitReached) {
			t.Fatalf("Create() error = %v, want ErrGoalLimitReached", err)
		}

		if repo.lastCreated != nil {
			t.Fatalf("Create() created goal %#v despite limit", repo.lastCreated)
		}
	})

	t.Run("active enterprise does not count goals", func(t *testing.T) {
		t.Parallel()

		repo := newFakeGoalRepo()
		svc := service.NewGoalService(repo, &fakeGoalEntryRepo{}, &fakeSubscriptionReader{sub: &model.Subscription{PlanID: model.SubscriptionPlanEnterprise, Status: model.SubscriptionStatusActive}})

		goal, err := svc.Create(context.Background(), serviceTestUserID, "Goal", "Description")
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		if repo.lastCreateLimit != -1 {
			t.Fatalf("CreateWithEntriesWithinLimit() limit = %d, want unlimited", repo.lastCreateLimit)
		}

		if goal.UserID != serviceTestUserID ||
			goal.Status != model.GoalStatusActive ||
			goal.CurrentStep != 0 ||
			repo.lastEntryCount != 100 {
			t.Fatalf("Create() goal = %#v entryCount=%d, want active user goal with 100 entries", goal, repo.lastEntryCount)
		}
	})

	t.Run("returns conflict without retrying when subscription changes", func(t *testing.T) {
		t.Parallel()

		repo := newFakeGoalRepo()
		repo.createErr = repository.ErrSubscriptionChanged
		reader := &fakeSubscriptionReader{sub: &model.Subscription{
			ID: "sub-1", PlanID: model.SubscriptionPlanEnterprise, Status: model.SubscriptionStatusActive,
		}}
		svc := service.NewGoalService(repo, &fakeGoalEntryRepo{}, reader)

		if _, err := svc.Create(context.Background(), serviceTestUserID, "Goal", "Description"); !errors.Is(err, service.ErrGoalCreationConflict) {
			t.Fatalf("Create() error = %v, want ErrGoalCreationConflict", err)
		}
		if reader.readCalls != 1 || len(repo.createConstraints) != 1 {
			t.Fatalf("Create() attempts = subscription:%d repository:%d, want 1 each", reader.readCalls, len(repo.createConstraints))
		}
		if repo.lastCreated != nil {
			t.Fatalf("Create() created goal %#v despite subscription conflict", repo.lastCreated)
		}
	})
}

func TestGoalServiceScopeAndTransitions(t *testing.T) {
	t.Parallel()

	repo := newFakeGoalRepo()
	entryRepo := &fakeGoalEntryRepo{}
	svc := service.NewGoalService(repo, entryRepo, &fakeSubscriptionReader{sub: &model.Subscription{PlanID: model.SubscriptionPlanFree, Status: model.SubscriptionStatusActive}})

	repo.goals[serviceTestGoalID] = &model.Goal{ID: serviceTestGoalID, UserID: serviceTestUserID, Title: "One"}
	if _, err := svc.ByID(context.Background(), serviceTestUserID, serviceTestGoalID); err != nil {
		t.Fatalf("ByID() error = %v", err)
	}

	if repo.lastUserID != serviceTestUserID || repo.lastGoalID != serviceTestGoalID {
		t.Fatalf("ByID() repo scope = %q/%q, want authenticated user and goal ID", repo.lastUserID, repo.lastGoalID)
	}

	if _, err := svc.Goals(context.Background(), serviceTestUserID, "recent", 10, 20); err != nil {
		t.Fatalf("Goals() error = %v", err)
	}

	if repo.lastSort != "recent" || repo.lastLimit != 10 || repo.lastOffset != 20 {
		t.Fatalf("Goals() query = %q/%d/%d, want passthrough", repo.lastSort, repo.lastLimit, repo.lastOffset)
	}

	updated, err := svc.UpdateMetadata(
		context.Background(),
		serviceTestUserID,
		serviceTestGoalID,
		"Updated",
		"Updated description",
	)
	if err != nil {
		t.Fatalf("UpdateMetadata() error = %v", err)
	}

	if updated.UserID != serviceTestUserID ||
		repo.lastUpdatedUserID != serviceTestUserID ||
		repo.lastUpdatedGoalID != serviceTestGoalID ||
		repo.lastUpdatedTitle != "Updated" ||
		repo.lastUpdatedDescription != "Updated description" {
		t.Fatalf("UpdateMetadata() result/repository input = %#v/%#v", updated, repo)
	}

	repo.completeErr = repository.ErrGoalTransitionConflict
	if _, err := svc.CompleteEntry(context.Background(), serviceTestUserID, serviceTestGoalID, 2); !errors.Is(err, service.ErrInvalidStep) {
		t.Fatalf("CompleteEntry() conflict error = %v, want ErrInvalidStep", err)
	}

	repo.completeErr = repository.ErrGoalAlreadyCompleted
	if _, err := svc.CompleteEntry(context.Background(), serviceTestUserID, serviceTestGoalID, 2); !errors.Is(err, service.ErrGoalAlreadyCompleted) {
		t.Fatalf("CompleteEntry() completed error = %v, want ErrGoalAlreadyCompleted", err)
	}

	repo.completeErr = nil
	if _, err := svc.CompleteEntry(context.Background(), serviceTestUserID, serviceTestGoalID, 2); err != nil {
		t.Fatalf("CompleteEntry() error = %v", err)
	}

	if repo.lastCompletedTotal != 100 || repo.lastCompletedStep != 2 {
		t.Fatalf("CompleteEntry() step/total = %d/%d, want 2/100", repo.lastCompletedStep, repo.lastCompletedTotal)
	}

	if err := svc.UpdateEntry(context.Background(), serviceTestUserID, serviceTestGoalID, &model.GoalEntry{Step: 2, Completed: false}); !errors.Is(err, service.ErrEntryIncomplete) {
		t.Fatalf("UpdateEntry() incomplete error = %v, want ErrEntryIncomplete", err)
	}

	completedAt := timestamp.Now()
	if err := svc.UpdateEntry(context.Background(), serviceTestUserID, serviceTestGoalID, &model.GoalEntry{Step: 2, Completed: true, Note: "done", CompletedAt: &completedAt}); err != nil {
		t.Fatalf("UpdateEntry() error = %v", err)
	}

	if entryRepo.lastUserID != serviceTestUserID || entryRepo.lastGoalID != serviceTestGoalID || entryRepo.lastStep != 2 || entryRepo.lastNote != "done" || entryRepo.lastCompleted != &completedAt {
		t.Fatalf("UpdateEntry() repo call = %#v, want authenticated scope and completed entry data", entryRepo)
	}

	repo.uncompleteErr = repository.ErrGoalTransitionConflict
	if err := svc.UncompleteEntry(context.Background(), serviceTestUserID, serviceTestGoalID, 2); !errors.Is(err, service.ErrUncompleteLatestOnly) {
		t.Fatalf("UncompleteEntry() error = %v, want ErrUncompleteLatestOnly", err)
	}

	repo.uncompleteErr = nil
	if err := svc.Delete(context.Background(), serviceTestUserID, serviceTestGoalID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}

	if repo.lastDeletedUserID != serviceTestUserID || repo.lastDeletedGoalID != serviceTestGoalID {
		t.Fatalf("Delete() repo scope = %q/%q, want authenticated user and goal ID", repo.lastDeletedUserID, repo.lastDeletedGoalID)
	}
}

func TestSubscriptionServiceBusinessRules(t *testing.T) {
	t.Parallel()

	repo := &fakeSubscriptionRepo{
		byUserSub:             &model.Subscription{ID: "sub-1", UserID: serviceTestUserID},
		byIDSub:               &model.Subscription{ID: "sub-1", UserID: serviceTestUserID},
		byProviderSub:         &model.Subscription{ID: "sub-1", UserID: serviceTestUserID},
		byProviderCustomerSub: &model.Subscription{ID: "sub-1", UserID: serviceTestUserID},
		recordApplied:         true,
		reconcileApplied:      true,
		applyApplied:          true,
	}
	svc := service.NewSubscriptionService(repo, &fakeCheckoutReservationRepo{})

	if !svc.IsNotFound(repository.ErrSubscriptionNotFound) {
		t.Fatal("IsNotFound() = false, want true for repository.ErrSubscriptionNotFound")
	}

	repo.hasBillingState = true
	hasBillingState, err := svc.HasBillingState(context.Background())
	if err != nil || !hasBillingState {
		t.Fatalf("HasBillingState() = %v/%v, want true/nil", hasBillingState, err)
	}

	repo.hasBillingStateErr = errBillingStateUnavailable
	if _, err := svc.HasBillingState(context.Background()); !errors.Is(err, errBillingStateUnavailable) {
		t.Fatalf("HasBillingState() error = %v, want wrapped repository error", err)
	}
	repo.hasBillingStateErr = nil

	if _, err := svc.Subscription(context.Background(), serviceTestUserID); err != nil {
		t.Fatalf("Subscription() error = %v", err)
	}

	if _, err := svc.ByID(context.Background(), serviceTestUserID, "sub-1"); err != nil {
		t.Fatalf("ByID() error = %v", err)
	}

	if repo.lastByIDUserID != serviceTestUserID || repo.lastByIDSubscriptionID != "sub-1" {
		t.Fatalf("ByID() repo scope = %q/%q, want authenticated user and subscription ID", repo.lastByIDUserID, repo.lastByIDSubscriptionID)
	}

	providerSubID := "stripe-sub"
	customerID := "stripe-customer"
	sub := &model.Subscription{PlanID: model.SubscriptionPlanPro}

	event := model.ProviderEvent{Provider: model.ProviderStripe, ID: "evt_1", CreatedAt: timestamp.Now()}
	recorded, err := svc.RecordProviderEvent(context.Background(), event, "sub-1")
	if err != nil || !recorded {
		t.Fatalf("RecordProviderEvent() = %v/%v, want true/nil", recorded, err)
	}

	reconciled, err := svc.ReconcileProviderIdentifiers(context.Background(), event, "sub-1", 50, customerID, providerSubID)
	if err != nil || !reconciled || repo.lastReconcileRank != 50 {
		t.Fatalf("ReconcileProviderIdentifiers() = %v/%v rank=%d, want true/nil rank 50", reconciled, err, repo.lastReconcileRank)
	}

	applied, err := svc.ApplyProviderEvent(context.Background(), event, "sub-1", 10, model.ProviderSubscriptionUpdate{PlanID: &sub.PlanID})
	if err != nil || !applied || repo.lastApplyRank != 10 {
		t.Fatalf("ApplyProviderEvent() = %v/%v rank=%d, want true/nil rank 10", applied, err, repo.lastApplyRank)
	}
}

func TestProfileServicePassThrough(t *testing.T) {
	t.Parallel()

	repo := newFakeProfileRepo()
	repo.profiles[serviceTestUserID] = &model.Profile{UserID: serviceTestUserID, Name: serviceTestDisplayName}
	svc := service.NewProfileService(repo)

	profile, err := svc.ByUserID(context.Background(), serviceTestUserID)
	if err != nil {
		t.Fatalf("ByUserID() error = %v", err)
	}

	if profile.Name != serviceTestDisplayName {
		t.Fatalf("ByUserID() profile = %#v, want %s", profile, serviceTestDisplayName)
	}

	updated, err := svc.UpdateName(context.Background(), serviceTestUserID, "Grace")
	if err != nil {
		t.Fatalf("UpdateName() error = %v", err)
	}

	if updated.Name != "Grace" || repo.lastUpdate.userID != serviceTestUserID {
		t.Fatalf("UpdateName() = %#v call=%#v, want authenticated user update", updated, repo.lastUpdate)
	}

	repo.updateErr = repository.ErrProfileNotFound
	if _, err := svc.UpdateName(context.Background(), serviceTestUserID, "Missing"); !errors.Is(err, repository.ErrProfileNotFound) {
		t.Fatalf("UpdateName() error = %v, want wrapped ErrProfileNotFound", err)
	}
}

func TestFileServiceBusinessRules(t *testing.T) {
	t.Parallel()

	t.Run("replace avatar stores processed user-scoped avatar", func(t *testing.T) {
		t.Parallel()

		repo := newFakeFileRepo()
		store := &fakeStorage{}
		svc := service.NewFileService(repo, store)
		file, header := validPNGMultipartFile(t)

		avatar, err := svc.ReplaceAvatar(context.Background(), serviceTestUserID, file, header)
		if err != nil {
			t.Fatalf("ReplaceAvatar() error = %v", err)
		}

		if avatar.UserID != serviceTestUserID ||
			avatar.OwnerType != "user" ||
			avatar.OwnerID != serviceTestUserID ||
			avatar.Type != model.FileTypeAvatar ||
			avatar.Filename != "avatar.jpg" ||
			avatar.OriginalName != "avatar.png" ||
			avatar.MimeType != serviceTestAvatarContentType ||
			avatar.StoragePath != "users/"+serviceTestUserID+"/avatars/"+avatar.ID+".jpg" {
			t.Fatalf("ReplaceAvatar() avatar = %#v, want user-scoped jpeg avatar", avatar)
		}

		if store.putKey != avatar.StoragePath || store.putOptions.ContentType != serviceTestAvatarContentType || len(store.putBody) == 0 {
			t.Fatalf("PutObject() key/options/body = %q/%#v/%d, want processed jpeg upload", store.putKey, store.putOptions, len(store.putBody))
		}

		if repo.replaced == nil || repo.replaced.ID != avatar.ID {
			t.Fatalf("ReplaceAvatar() repo replacement = %#v, want avatar record", repo.replaced)
		}
		if len(store.deletedKeys) != 0 {
			t.Fatalf("ReplaceAvatar() deleted keys = %#v, want deterministic object overwritten in place", store.deletedKeys)
		}
	})

	t.Run("delete removes storage best-effort then database record", func(t *testing.T) {
		t.Parallel()

		repo := newFakeFileRepo()
		repo.files["file-1"] = &model.File{ID: "file-1", UserID: serviceTestUserID, StoragePath: "users/user-1/avatar.jpg"}
		store := &fakeStorage{deleteErr: errAlreadyGone}
		svc := service.NewFileService(repo, store)

		if err := svc.Delete(context.Background(), serviceTestUserID, "file-1"); err != nil {
			t.Fatalf("Delete() returned storage best-effort error = %v", err)
		}

		if repo.deletedUserID != serviceTestUserID || repo.deletedFileID != "file-1" || len(store.deletedKeys) != 1 {
			t.Fatalf("Delete() repo/storage = %q/%q/%#v, want scoped DB delete after storage attempt", repo.deletedUserID, repo.deletedFileID, store.deletedKeys)
		}
	})

	t.Run("delete user avatar missing is idempotent", func(t *testing.T) {
		t.Parallel()

		svc := service.NewFileService(newFakeFileRepo(), &fakeStorage{})
		if err := svc.DeleteUserAvatar(context.Background(), serviceTestUserID); err != nil {
			t.Fatalf("DeleteUserAvatar() missing avatar error = %v, want nil", err)
		}
	})

	t.Run("open delegates to storage object", func(t *testing.T) {
		t.Parallel()

		store := &fakeStorage{object: &storage.Object{Body: io.NopCloser(bytes.NewReader([]byte("avatar"))), ContentType: serviceTestAvatarContentType}}
		svc := service.NewFileService(newFakeFileRepo(), store)
		object, err := svc.Open(context.Background(), &model.File{StoragePath: "users/user-1/avatar.jpg"})
		if err != nil {
			t.Fatalf("Open() error = %v", err)
		}

		if object.ContentType != serviceTestAvatarContentType {
			t.Fatalf("Open() object = %#v, want storage object", object)
		}
	})
}

func TestFileServiceReplaceAvatarDatabaseFailure(t *testing.T) {
	t.Parallel()

	repo := newFakeFileRepo()
	repo.replaceErr = errStorageDown
	store := &fakeStorage{}
	svc := service.NewFileService(repo, store)
	file, header := validPNGMultipartFile(t)

	_, err := svc.ReplaceAvatar(context.Background(), serviceTestUserID, file, header)
	if !errors.Is(err, errStorageDown) {
		t.Fatalf("ReplaceAvatar() error = %v, want wrapped repository error", err)
	}
	if !strings.HasPrefix(store.putKey, "users/"+serviceTestUserID+"/avatars/") || !strings.HasSuffix(store.putKey, ".jpg") || len(store.putBody) == 0 {
		t.Fatalf("PutObject() key/body = %q/%d, want versioned avatar upload", store.putKey, len(store.putBody))
	}
	if len(store.deletedKeys) != 1 || store.deletedKeys[0] != store.putKey {
		t.Fatalf("ReplaceAvatar() deleted keys = %#v, want failed upload cleanup", store.deletedKeys)
	}
}

func TestFileServiceConcurrentAvatarReplacementKeepsCommittedObject(t *testing.T) {
	t.Parallel()

	repo := &serializedFileRepo{fakeFileRepo: newFakeFileRepo()}
	store := &coordinatedStorage{
		objects:  make(map[string][]byte),
		uploaded: make(chan struct{}, 2),
		release:  make(chan struct{}),
	}
	svc := service.NewFileService(repo, store)
	files := make([]multipartUpload, 2)
	for index := range files {
		file, header := validPNGMultipartFile(t)
		files[index] = multipartUpload{file: file, header: header}
	}

	results := make(chan error, 2)
	var wait sync.WaitGroup
	for index := range files {
		wait.Go(func() {
			_, err := svc.ReplaceAvatar(context.Background(), serviceTestUserID, files[index].file, files[index].header)
			results <- err
		})
	}
	<-store.uploaded
	<-store.uploaded
	close(store.release)
	wait.Wait()
	close(results)

	for err := range results {
		if err != nil {
			t.Fatalf("ReplaceAvatar() concurrent error = %v", err)
		}
	}
	current, err := repo.FileByType(context.Background(), serviceTestUserID, "user", serviceTestUserID, model.FileTypeAvatar)
	if err != nil {
		t.Fatalf("FileByType() error = %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()

	if _, ok := store.objects[current.StoragePath]; !ok {
		t.Fatalf("committed avatar object %q is missing", current.StoragePath)
	}
	if len(store.objects) != 1 {
		t.Fatalf("stored avatar objects = %d, want only committed version", len(store.objects))
	}
}

type multipartUpload struct {
	file   multipart.File
	header *multipart.FileHeader
}

type serializedFileRepo struct {
	*fakeFileRepo

	mu sync.Mutex
}

func (r *serializedFileRepo) ReplaceAvatar(ctx context.Context, file *model.File) (*model.File, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.fakeFileRepo.ReplaceAvatar(ctx, file)
}

type coordinatedStorage struct {
	mu       sync.Mutex
	objects  map[string][]byte
	uploaded chan struct{}
	release  chan struct{}
}

func (s *coordinatedStorage) PutObject(_ context.Context, key string, body io.Reader, _ storage.PutObjectOptions) error {
	content, err := io.ReadAll(body)
	if err != nil {
		return fmt.Errorf("read stored object: %w", err)
	}
	s.mu.Lock()
	s.objects[key] = content
	s.mu.Unlock()
	s.uploaded <- struct{}{}
	<-s.release

	return nil
}

func (s *coordinatedStorage) GetObject(_ context.Context, key string) (*storage.Object, error) {
	s.mu.Lock()
	content, ok := s.objects[key]
	s.mu.Unlock()
	if !ok {
		return nil, errMissingObject
	}

	return &storage.Object{Body: io.NopCloser(bytes.NewReader(content)), ContentLength: int64(len(content))}, nil
}

func (s *coordinatedStorage) DeleteObject(_ context.Context, key string) error {
	s.mu.Lock()
	delete(s.objects, key)
	s.mu.Unlock()

	return nil
}

type fakeUserObjectCleanup struct {
	jobs       []*model.ObjectCleanupJob
	processErr error
}

func (s *fakeUserObjectCleanup) Process(
	_ context.Context,
	jobs []*model.ObjectCleanupJob,
	_ timestamp.Time,
) (service.ObjectCleanupResult, error) {
	s.jobs = append(s.jobs, jobs...)

	return service.ObjectCleanupResult{}, s.processErr
}
