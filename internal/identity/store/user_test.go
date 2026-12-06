//nolint:goconst,paralleltest,wsl_v5 // Repository tests use readable fixture IDs and grouped invariant assertions.
package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestUserRepositoryPersistenceAndSentinelErrors(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := store.NewUserRepository(database)
	now := repositoryTestNow()
	passwordHash := "hash-user-1"

	if _, err := repo.ByID(context.Background(), "missing-user"); !errors.Is(err, store.ErrUserNotFound) {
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

	if err := repo.Update(context.Background(), &model.User{ID: "missing-user", Email: "missing@example.com"}); !errors.Is(err, store.ErrUserNotFound) {
		t.Fatalf("Update() missing error = %v, want ErrUserNotFound", err)
	}

	seedUserWithEmail(t, database, "user-2", "user-2@example.com")
	user.Email = "user-2@example.com"
	if err := repo.Update(context.Background(), user); !errors.Is(err, store.ErrDuplicateEmail) {
		t.Fatalf("Update() duplicate email error = %v, want ErrDuplicateEmail", err)
	}
}

func TestUserRepositoryByEmail(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := store.NewUserRepository(database)

	seedUserWithEmail(t, database, "user-1", "user@example.com")

	user, err := repo.ByEmail(context.Background(), "user@example.com")
	if err != nil {
		t.Fatalf("ByEmail() error = %v", err)
	}
	if _, err := repo.ByEmail(context.Background(), "other@example.com"); !errors.Is(err, store.ErrUserNotFound) {
		t.Fatalf("ByEmail() other email error = %v, want ErrUserNotFound", err)
	}
	if user.ID != "user-1" {
		t.Fatalf("ByEmail() user = %#v, want user-1", user)
	}

	if _, err := repo.ByEmail(context.Background(), "missing@example.com"); !errors.Is(err, store.ErrUserNotFound) {
		t.Fatalf("ByEmail() missing error = %v, want ErrUserNotFound", err)
	}
}

func TestUserRepositoryConditionalPasswordUpdates(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := store.NewUserRepository(database)

	seedUserWithEmail(t, database, "with-password", "with-password@example.com")
	if _, err := repo.SetPasswordIfUnset(context.Background(), "with-password", "new-hash"); !errors.Is(err, store.ErrPasswordAlreadySet) {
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
	if _, err := repo.SetPasswordIfUnset(context.Background(), "missing-user", "hash"); !errors.Is(err, store.ErrUserNotFound) {
		t.Fatalf("SetPasswordIfUnset() missing user error = %v, want ErrUserNotFound", err)
	}

	removed, err := repo.RemovePasswordIfSet(context.Background(), "with-password")
	if err != nil {
		t.Fatalf("RemovePasswordIfSet() error = %v", err)
	}
	if removed.PasswordHash != nil {
		t.Fatalf("RemovePasswordIfSet() user = %#v, want nil password hash", removed)
	}
	if _, err := repo.RemovePasswordIfSet(context.Background(), "with-password"); !errors.Is(err, store.ErrPasswordNotSet) {
		t.Fatalf("RemovePasswordIfSet() passwordless error = %v, want ErrPasswordNotSet", err)
	}
	if _, err := repo.RemovePasswordIfSet(context.Background(), "missing-user"); !errors.Is(err, store.ErrUserNotFound) {
		t.Fatalf("RemovePasswordIfSet() missing user error = %v, want ErrUserNotFound", err)
	}
}

func TestAuthIdentityRepositoryUniquenessAndScoping(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	repo := store.NewAuthIdentityRepository(database)

	seedAuthIdentity(t, database, "identity-google", "user-1", model.OAuthProviderGoogle, "google-subject-1")
	seedAuthIdentity(t, database, "identity-github", "user-1", model.OAuthProviderGitHub, "github-subject-1")

	bySubject, err := repo.ByProviderSubject(context.Background(), model.OAuthProviderGoogle, "google-subject-1")
	if err != nil {
		t.Fatalf("ByProviderSubject() error = %v", err)
	}
	if bySubject.UserID != "user-1" {
		t.Fatalf("ByProviderSubject() userID = %q, want user-1", bySubject.UserID)
	}

	if _, err := repo.ByUserProvider(context.Background(), "user-2", model.OAuthProviderGoogle); !errors.Is(err, store.ErrAuthIdentityNotFound) {
		t.Fatalf("ByUserProvider() wrong user error = %v, want ErrAuthIdentityNotFound", err)
	}

	identities, err := repo.ListByUser(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("ListByUser() error = %v", err)
	}
	if len(identities) != 2 || identities[0].Provider != model.OAuthProviderGitHub || identities[1].Provider != model.OAuthProviderGoogle {
		t.Fatalf("ListByUser() = %#v, want github then google", identities)
	}

	if err := repo.DeleteByUserProvider(context.Background(), "user-2", model.OAuthProviderGoogle); !errors.Is(err, store.ErrAuthIdentityNotFound) {
		t.Fatalf("DeleteByUserProvider() wrong user error = %v, want ErrAuthIdentityNotFound", err)
	}
	if err := repo.DeleteByUserProvider(context.Background(), "user-1", model.OAuthProviderGitHub); err != nil {
		t.Fatalf("DeleteByUserProvider() error = %v", err)
	}
	if _, err := repo.ByUserProvider(context.Background(), "user-1", model.OAuthProviderGitHub); !errors.Is(err, store.ErrAuthIdentityNotFound) {
		t.Fatalf("ByUserProvider() after delete error = %v, want ErrAuthIdentityNotFound", err)
	}
}

func TestAuthIdentityRepositoryMarkUsedWithProviderEmail(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	repo := store.NewAuthIdentityRepository(database)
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

	refreshedAt := now.Add(10 * time.Minute)
	if err := repo.MarkUsedWithProviderEmail(context.Background(), identity.ID, "fresh@example.com", timestamp.From(refreshedAt)); err != nil {
		t.Fatalf("MarkUsedWithProviderEmail() error = %v", err)
	}
	marked, err := repo.ByUserProvider(context.Background(), "user-1", model.OAuthProviderGoogle)
	if err != nil {
		t.Fatalf("ByUserProvider() after MarkUsedWithProviderEmail error = %v", err)
	}
	if marked.ProviderEmail != "fresh@example.com" || marked.LastUsedAt == nil || !marked.LastUsedAt.Equal(refreshedAt) || !marked.UpdatedAt.Equal(refreshedAt) {
		t.Fatalf("marked identity with provider email = %#v", marked)
	}

	if err := repo.MarkUsedWithProviderEmail(context.Background(), "missing-identity", "x@example.com", timestamp.From(refreshedAt)); !errors.Is(err, store.ErrAuthIdentityNotFound) {
		t.Fatalf("MarkUsedWithProviderEmail() missing error = %v, want ErrAuthIdentityNotFound", err)
	}
}
