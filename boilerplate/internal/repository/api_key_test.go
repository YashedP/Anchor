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

func TestAPIKeyRepositoryCreateListUpdateRevokeAndUsage(t *testing.T) {
	t.Parallel()

	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")

	repo := repository.NewAPIKeyRepository(database)
	now := timestamp.From(time.Now().UTC())
	key := &model.APIKey{
		ID:              "key-1",
		KeyID:           "ak123",
		UserID:          "user-1",
		CreatedByUserID: "user-1",
		Name:            "Worker",
		KeyPrefix:       "gbp_ak123",
		KeyHash:         "hash-1",
		HashVersion:     model.APIKeyHashVersionHMACSHA256,
		Actions:         model.APIKeyActions{model.APIActionGoalsRead},
		Status:          model.APIKeyStatusActive,
		IPAllowlist:     "127.0.0.1/32",
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	if err := repo.Create(context.Background(), key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	keys, err := repo.ListByUserID(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("ListByUserID() error = %v", err)
	}

	if len(keys) != 1 || keys[0].ID != key.ID {
		t.Fatalf("ListByUserID() = %#v, want one key", keys)
	}

	loaded, err := repo.ByKeyID(context.Background(), "ak123")
	if err != nil {
		t.Fatalf("ByKeyID() error = %v", err)
	}

	if loaded.KeyHash != "hash-1" {
		t.Fatalf("ByKeyID() hash = %q, want hash-1", loaded.KeyHash)
	}

	key.Name = "Updated"
	key.Actions = model.APIKeyActions{model.APIActionGoalsWrite}
	notBefore := now.Add(time.Hour)
	expiresAt := now.Add(24 * time.Hour)
	key.NotBefore = &notBefore
	key.ExpiresAt = &expiresAt
	key.IPAllowlist = "203.0.113.0/24"

	updated, err := repo.Update(context.Background(), key)
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	if updated.Name != "Updated" || !model.APIActionAllows(updated.Actions, model.APIActionGoalsRead) || model.APIActionAllows(updated.Actions, model.APIActionGoalsWrite) ||
		updated.NotBefore == nil || !updated.NotBefore.Equal(notBefore.Time) ||
		updated.ExpiresAt == nil || !updated.ExpiresAt.Equal(expiresAt.Time) ||
		updated.IPAllowlist != "203.0.113.0/24" {
		t.Fatalf("Update() = %#v", updated)
	}

	usedAt := now.Add(time.Hour)

	updatedUsage, err := repo.UpdateUsageIfStale(context.Background(), key.ID, "127.0.0.1", "agent", usedAt, now)
	if err != nil {
		t.Fatalf("UpdateUsageIfStale() error = %v", err)
	}

	if !updatedUsage {
		t.Fatal("UpdateUsageIfStale() updated = false, want true")
	}

	updatedUsage, err = repo.UpdateUsageIfStale(context.Background(), key.ID, "127.0.0.2", "agent", usedAt.Add(time.Minute), usedAt.Add(-time.Minute))
	if err != nil {
		t.Fatalf("UpdateUsageIfStale() second error = %v", err)
	}

	if updatedUsage {
		t.Fatal("UpdateUsageIfStale() second updated = true, want false")
	}

	if err := repo.Revoke(context.Background(), "user-1", key.ID, "test", now); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}

	revoked, err := repo.ByID(context.Background(), "user-1", key.ID)
	if err != nil {
		t.Fatalf("ByID() after revoke error = %v", err)
	}

	if revoked.Status != model.APIKeyStatusRevoked || revoked.RevokedAt == nil {
		t.Fatalf("revoked key = %#v", revoked)
	}
}

func TestAPIKeyRepositoryScopesByUser(t *testing.T) {
	t.Parallel()

	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")

	repo := repository.NewAPIKeyRepository(database)
	now := timestamp.From(time.Now().UTC())

	key := &model.APIKey{
		ID:              "key-1",
		KeyID:           "ak123",
		UserID:          "user-1",
		CreatedByUserID: "user-1",
		Name:            "Worker",
		KeyPrefix:       "gbp_ak123",
		KeyHash:         "hash-1",
		HashVersion:     model.APIKeyHashVersionHMACSHA256,
		Actions:         model.APIKeyActions{model.APIActionGoalsRead},
		Status:          model.APIKeyStatusActive,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := repo.Create(context.Background(), key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if _, err := repo.ByID(context.Background(), "user-2", key.ID); !errors.Is(err, repository.ErrAPIKeyNotFound) {
		t.Fatalf("ByID() wrong user error = %v, want repository.ErrAPIKeyNotFound", err)
	}

	if _, err := repo.Update(context.Background(), &model.APIKey{ID: key.ID, UserID: "user-2", Name: "Nope"}); !errors.Is(err, repository.ErrAPIKeyNotFound) {
		t.Fatalf("Update() wrong user error = %v, want repository.ErrAPIKeyNotFound", err)
	}

	if err := repo.Revoke(context.Background(), "user-2", key.ID, "test", now); !errors.Is(err, repository.ErrAPIKeyNotFound) {
		t.Fatalf("Revoke() wrong user error = %v, want repository.ErrAPIKeyNotFound", err)
	}
}

func TestAPIKeyRepositoryUniqueConstraintsUseRealMigration(t *testing.T) {
	t.Parallel()

	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	repo := repository.NewAPIKeyRepository(database)
	now := timestamp.From(repositoryTestNow())

	key := &model.APIKey{
		ID:              "key-1",
		KeyID:           "ak123",
		UserID:          "user-1",
		CreatedByUserID: "user-1",
		Name:            "Worker",
		KeyPrefix:       "gbp_ak123",
		KeyHash:         "hash-1",
		HashVersion:     model.APIKeyHashVersionHMACSHA256,
		Actions:         model.APIKeyActions{model.APIActionGoalsRead},
		Status:          model.APIKeyStatusActive,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := repo.Create(context.Background(), key); err != nil {
		t.Fatalf("Create() first error = %v", err)
	}

	duplicateKeyID := *key
	duplicateKeyID.ID = "key-2"

	duplicateKeyID.KeyHash = "hash-2"
	if err := repo.Create(context.Background(), &duplicateKeyID); err == nil {
		t.Fatal("Create() duplicate key_id error = nil, want unique constraint error")
	}

	duplicateHash := *key
	duplicateHash.ID = "key-3"

	duplicateHash.KeyID = "ak456"
	if err := repo.Create(context.Background(), &duplicateHash); err == nil {
		t.Fatal("Create() duplicate key_hash error = nil, want unique constraint error")
	}
}
