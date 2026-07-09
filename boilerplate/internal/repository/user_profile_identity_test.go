//nolint:goconst,paralleltest,wsl_v5 // Repository tests use readable fixture IDs and grouped invariant assertions.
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

	user.PrimaryEmail = "updated@example.com"
	user.PendingEmail = stringPtr("pending@example.com")
	onboardedAt := timestamp.Ptr(now.Add(2 * time.Minute))
	user.OnboardedAt = onboardedAt
	if err := repo.Update(context.Background(), user); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	emailRepo := repository.NewUserEmailRepository(database)
	if _, err := emailRepo.ClaimEmail(context.Background(), user.ID, user.PrimaryEmail, timestamp.From(now.Add(time.Minute))); err != nil {
		t.Fatalf("ClaimEmail() updated primary error = %v", err)
	}

	updated, err := repo.ByID(context.Background(), user.ID)
	if err != nil {
		t.Fatalf("ByID() after update error = %v", err)
	}
	if updated.PrimaryEmail != "updated@example.com" || updated.PendingEmail == nil || *updated.PendingEmail != "pending@example.com" ||
		updated.OnboardedAt == nil || !updated.OnboardedAt.Equal(onboardedAt.Time) ||
		updated.RequiresOnboarding() {
		t.Fatalf("updated user = %#v", updated)
	}

	if err := repo.Update(context.Background(), &model.User{ID: "missing-user", PrimaryEmail: "missing@example.com"}); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("Update() missing error = %v, want ErrUserNotFound", err)
	}

	seedUserWithEmail(t, database, "user-2", "user-2@example.com")
	user.PrimaryEmail = "user-2@example.com"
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

func TestUserRepositoryByLoginEmail(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewUserRepository(database)
	emailRepo := repository.NewUserEmailRepository(database)
	now := timestamp.From(repositoryTestNow())

	seedUserWithEmail(t, database, "user-1", "primary@example.com")
	if _, err := emailRepo.ClaimEmail(context.Background(), "user-1", "primary@example.com", now); err != nil {
		t.Fatalf("ClaimEmail() primary error = %v", err)
	}
	if _, err := emailRepo.ClaimEmail(context.Background(), "user-1", "alias@example.com", now); !errors.Is(err, repository.ErrUserEmailNotPrimary) {
		t.Fatalf("ClaimEmail() alias error = %v, want ErrUserEmailNotPrimary", err)
	}

	primaryUser, err := repo.ByLoginEmail(context.Background(), "primary@example.com")
	if err != nil {
		t.Fatalf("ByLoginEmail() primary error = %v", err)
	}
	if _, err := repo.ByLoginEmail(context.Background(), "alias@example.com"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("ByLoginEmail() alias error = %v, want ErrUserNotFound", err)
	}
	if primaryUser.ID != "user-1" {
		t.Fatalf("ByLoginEmail() primary user = %#v, want user-1", primaryUser)
	}

	if _, err := repo.ByLoginEmail(context.Background(), "missing@example.com"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("ByLoginEmail() missing error = %v, want ErrUserNotFound", err)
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
	mustExec(t, database, `INSERT INTO users (id, primary_email, password_hash, created_at) VALUES ($1, $2, $3, $4)`, "passwordless", passwordlessEmail, nil, timestamp.From(repositoryTestNow()))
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
		model.SubscriptionStatusCancelled,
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
	if deleted.Email != "allowed@example.com" || deleted.DisplayName != "Ada" || len(deleted.Files) != 1 || deleted.Files[0].ID != file.ID {
		t.Fatalf("DeleteAccountIfAllowed() = %#v, want deletion side-effect data", deleted)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, "allowed-user"); got != 0 {
		t.Fatalf("allowed user count after delete = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM files WHERE user_id = $1`, "allowed-user"); got != 0 {
		t.Fatalf("allowed user file count after delete = %d, want cascade delete", got)
	}
}

func TestProfileRepositoryUniquenessAndNotFound(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUserWithEmail(t, database, "user-1", "primary@example.com")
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

func TestUserEmailRepositoryOwnershipAndLookup(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUserWithEmail(t, database, "user-1", "primary@example.com")
	seedUserWithEmail(t, database, "user-2", "other@example.com")
	repo := repository.NewUserEmailRepository(database)
	now := timestamp.From(repositoryTestNow())

	if _, err := repo.ClaimEmail(context.Background(), "user-1", "primary@example.com", now); err != nil {
		t.Fatalf("ClaimEmail() primary error = %v", err)
	}

	if _, err := repo.ClaimEmail(context.Background(), "user-1", "alias@example.com", now); !errors.Is(err, repository.ErrUserEmailNotPrimary) {
		t.Fatalf("ClaimEmail() alias error = %v, want ErrUserEmailNotPrimary", err)
	}

	loadedPrimary, err := repo.ByEmail(context.Background(), "primary@example.com")
	if err != nil {
		t.Fatalf("ByEmail() primary error = %v", err)
	}
	if _, err := repo.ByEmail(context.Background(), "alias@example.com"); !errors.Is(err, repository.ErrUserEmailNotFound) {
		t.Fatalf("ByEmail() alias error = %v, want ErrUserEmailNotFound", err)
	}
	if loadedPrimary.UserID != "user-1" {
		t.Fatalf("primary owner = %q, want user-1", loadedPrimary.UserID)
	}

	if _, err := repo.ClaimEmail(context.Background(), "user-2", "primary@example.com", now); !errors.Is(err, repository.ErrUserEmailNotPrimary) {
		t.Fatalf("ClaimEmail() non-primary error = %v, want ErrUserEmailNotPrimary", err)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM user_emails WHERE user_id = $1`, "user-1"); got != 1 {
		t.Fatalf("user-1 email count = %d, want 1", got)
	}
	if _, err := database.ExecContext(context.Background(), `DELETE FROM users WHERE id = $1`, "user-1"); err != nil {
		t.Fatalf("delete owner error = %v", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM user_emails WHERE user_id = $1`, "user-1"); got != 0 {
		t.Fatalf("user-1 email count after delete = %d, want 0", got)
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
