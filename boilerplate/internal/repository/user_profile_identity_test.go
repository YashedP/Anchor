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
	nowTimestamp := timestamp.From(now)
	passwordHash := "hash-user-1"

	if _, err := repo.ByID(context.Background(), "missing-user"); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("ByID() missing error = %v, want ErrUserNotFound", err)
	}

	user := &model.User{
		ID:           "user-1",
		Email:        "user-1@example.com",
		PasswordHash: &passwordHash,
		CreatedAt:    nowTimestamp,
	}
	if err := repo.Create(context.Background(), user); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	loaded, err := repo.ByEmail(context.Background(), "user-1@example.com")
	if err != nil {
		t.Fatalf("ByEmail() error = %v", err)
	}
	if loaded.ID != user.ID || loaded.PasswordHash == nil || *loaded.PasswordHash != passwordHash {
		t.Fatalf("ByEmail() = %#v, want created user", loaded)
	}
	if !loaded.RequiresOnboarding() {
		t.Fatal("ByEmail() RequiresOnboarding() = false, want true for nil onboarded_at")
	}

	duplicate := &model.User{ID: "user-duplicate", Email: user.Email, PasswordHash: &passwordHash, CreatedAt: nowTimestamp}
	if err := repo.Create(context.Background(), duplicate); !errors.Is(err, repository.ErrDuplicateEmail) {
		t.Fatalf("Create() duplicate error = %v, want ErrDuplicateEmail", err)
	}

	user.Email = "updated@example.com"
	user.PendingEmail = stringPtr("pending@example.com")
	verifiedAt := now.Add(time.Minute)
	user.EmailVerifiedAt = timestamp.Ptr(verifiedAt)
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
		updated.EmailVerifiedAt == nil || !updated.EmailVerifiedAt.Equal(verifiedAt) ||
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

func TestProfileRepositoryUniquenessAndNotFound(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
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

func TestAuthIdentityRepositoryUniquenessScopingAndUsage(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	repo := repository.NewAuthIdentityRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	google := &model.AuthIdentity{
		ID:                    "identity-google",
		UserID:                "user-1",
		Provider:              model.OAuthProviderGoogle,
		ProviderSubject:       "google-subject-1",
		ProviderEmail:         "google@example.com",
		ProviderEmailVerified: true,
		CreatedAt:             nowTimestamp,
		UpdatedAt:             nowTimestamp,
	}
	if err := repo.Create(context.Background(), google); err != nil {
		t.Fatalf("Create() google error = %v", err)
	}

	duplicateSubject := *google
	duplicateSubject.ID = "identity-duplicate-subject"
	duplicateSubject.UserID = "user-2"
	if err := repo.Create(context.Background(), &duplicateSubject); !errors.Is(err, repository.ErrDuplicateAuthIdentityProviderSubject) {
		t.Fatalf("Create() duplicate subject error = %v, want ErrDuplicateAuthIdentityProviderSubject", err)
	}

	duplicateUserProvider := *google
	duplicateUserProvider.ID = "identity-duplicate-user-provider"
	duplicateUserProvider.ProviderSubject = "google-subject-2"
	if err := repo.Create(context.Background(), &duplicateUserProvider); !errors.Is(err, repository.ErrDuplicateAuthIdentityUserProvider) {
		t.Fatalf("Create() duplicate user provider error = %v, want ErrDuplicateAuthIdentityUserProvider", err)
	}

	github := &model.AuthIdentity{
		ID:                    "identity-github",
		UserID:                "user-1",
		Provider:              model.OAuthProviderGitHub,
		ProviderSubject:       "github-subject-1",
		ProviderEmail:         "github@example.com",
		ProviderEmailVerified: false,
		CreatedAt:             nowTimestamp,
		UpdatedAt:             nowTimestamp,
	}
	if err := repo.Create(context.Background(), github); err != nil {
		t.Fatalf("Create() github error = %v", err)
	}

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

	usedAt := now.Add(5 * time.Minute)
	if err := repo.MarkUsed(context.Background(), google.ID, "fresh@example.com", false, timestamp.From(usedAt)); err != nil {
		t.Fatalf("MarkUsed() error = %v", err)
	}
	marked, err := repo.ByUserProvider(context.Background(), "user-1", model.OAuthProviderGoogle)
	if err != nil {
		t.Fatalf("ByUserProvider() after MarkUsed error = %v", err)
	}
	if marked.ProviderEmail != "fresh@example.com" || marked.ProviderEmailVerified || marked.LastUsedAt == nil || !marked.LastUsedAt.Equal(usedAt) {
		t.Fatalf("marked identity = %#v", marked)
	}

	if err := repo.MarkUsed(context.Background(), "missing-identity", "x@example.com", true, timestamp.From(usedAt)); !errors.Is(err, repository.ErrAuthIdentityNotFound) {
		t.Fatalf("MarkUsed() missing error = %v, want ErrAuthIdentityNotFound", err)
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
