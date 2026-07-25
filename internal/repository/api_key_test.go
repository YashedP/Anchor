package repository_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestAPIKeyRepositoryCreateListUpdateRevokeAndUsage(t *testing.T) {
	t.Parallel()

	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")

	repo := repository.NewAPIKeyRepository(database)
	now := timestamp.From(time.Now().UTC())
	key := &model.APIKey{
		ID:          "key-1",
		KeyID:       "ak123",
		UserID:      "user-1",
		Name:        "Worker",
		KeyPrefix:   "gbp_ak123",
		KeyHash:     "hash-1",
		HashVersion: model.APIKeyHashVersionHMACSHA256,
		Actions:     model.APIKeyActions{model.APIActionAccountRead},
		Status:      model.APIKeyStatusActive,
		IPAllowlist: model.APIKeyIPAllowlist{"127.0.0.1/32"},
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := repo.Create(context.Background(), key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	assertAPIKeyRepositoryCreatedKey(t, repo, key)
	updateAPIKeyRepositoryKey(t, repo, key, now)
	assertAPIKeyRepositoryUsageUpdates(t, repo, key, now)
	assertAPIKeyRepositoryRevokeIsIdempotent(t, repo, key, now)
	assertAPIKeyRepositoryRevokedKeyIsImmutable(t, repo, key)
}

func assertAPIKeyRepositoryCreatedKey(t *testing.T, repo repository.APIKeyRepository, key *model.APIKey) {
	t.Helper()

	keys, err := repo.ListByUserID(context.Background(), "user-1", "all", 100, 0)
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
}

func updateAPIKeyRepositoryKey(t *testing.T, repo repository.APIKeyRepository, key *model.APIKey, now timestamp.Time) {
	t.Helper()

	key.Name = "Updated"
	key.Actions = model.APIKeyActions{model.APIActionNotificationsCreate}
	notBefore := now.Add(time.Hour)
	expiresAt := now.Add(24 * time.Hour)
	key.NotBefore = &notBefore
	key.ExpiresAt = &expiresAt
	key.IPAllowlist = model.APIKeyIPAllowlist{"203.0.113.0/24"}

	updated, err := repo.Update(context.Background(), key)
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	if updated.Name != "Updated" || !model.APIActionAllows(updated.Actions, model.APIActionAccountRead) || model.APIActionAllows(updated.Actions, model.APIActionNotificationsCreate) ||
		updated.NotBefore == nil || !updated.NotBefore.Equal(notBefore.Time) ||
		updated.ExpiresAt == nil || !updated.ExpiresAt.Equal(expiresAt.Time) ||
		strings.Join(updated.IPAllowlist.Strings(), ",") != "203.0.113.0/24" {
		t.Fatalf("Update() = %#v", updated)
	}
}

func assertAPIKeyRepositoryUsageUpdates(t *testing.T, repo repository.APIKeyRepository, key *model.APIKey, now timestamp.Time) {
	t.Helper()

	usedAt := now.Add(time.Hour)

	if err := repo.TouchUsageIfStale(context.Background(), key.ID, "127.0.0.1", "agent", usedAt, now); err != nil {
		t.Fatalf("TouchUsageIfStale() error = %v", err)
	}

	first, err := repo.ByID(context.Background(), key.UserID, key.ID)
	if err != nil {
		t.Fatalf("ByID() after usage touch error = %v", err)
	}

	if first.LastUsedAt == nil || !first.LastUsedAt.Equal(usedAt.Time) || first.LastUsedIP != "127.0.0.1" || first.LastUsedUserAgent != "agent" {
		t.Fatalf("usage after first touch = %#v", first)
	}

	if err := repo.TouchUsageIfStale(context.Background(), key.ID, "127.0.0.2", "new-agent", usedAt.Add(time.Minute), usedAt.Add(-time.Minute)); err != nil {
		t.Fatalf("TouchUsageIfStale() fresh error = %v", err)
	}

	fresh, err := repo.ByID(context.Background(), key.UserID, key.ID)
	if err != nil {
		t.Fatalf("ByID() after fresh touch error = %v", err)
	}

	if fresh.LastUsedAt == nil || !fresh.LastUsedAt.Equal(usedAt.Time) || fresh.LastUsedIP != first.LastUsedIP ||
		fresh.LastUsedUserAgent != first.LastUsedUserAgent || !fresh.UpdatedAt.Equal(first.UpdatedAt.Time) {
		t.Fatalf("fresh usage touch changed metadata: before=%#v after=%#v", first, fresh)
	}
}

func assertAPIKeyRepositoryRevokeIsIdempotent(t *testing.T, repo repository.APIKeyRepository, key *model.APIKey, now timestamp.Time) {
	t.Helper()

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

	if err := repo.TouchUsageIfStale(context.Background(), key.ID, "127.0.0.9", "late-agent", now.Add(time.Hour), now); err != nil {
		t.Fatalf("TouchUsageIfStale() revoked error = %v", err)
	}

	firstRevokedAt := *revoked.RevokedAt
	firstUpdatedAt := revoked.UpdatedAt

	if err := repo.Revoke(context.Background(), "user-1", key.ID, "second", now.Add(time.Hour)); err != nil {
		t.Fatalf("Revoke() already revoked error = %v", err)
	}

	stillRevokedAfterDelete, err := repo.ByID(context.Background(), "user-1", key.ID)
	if err != nil {
		t.Fatalf("ByID() after second revoke error = %v", err)
	}

	if stillRevokedAfterDelete.RevokedAt == nil ||
		!stillRevokedAfterDelete.RevokedAt.Equal(firstRevokedAt.Time) ||
		stillRevokedAfterDelete.RevokedReason != "test" ||
		!stillRevokedAfterDelete.UpdatedAt.Equal(firstUpdatedAt.Time) {
		t.Fatalf("second Revoke() mutated revoked metadata: %#v", stillRevokedAfterDelete)
	}
}

func assertAPIKeyRepositoryRevokedKeyIsImmutable(t *testing.T, repo repository.APIKeyRepository, key *model.APIKey) {
	t.Helper()

	key.Name = "Should not update"
	if _, err := repo.Update(context.Background(), key); !errors.Is(err, repository.ErrAPIKeyRevoked) {
		t.Fatalf("Update() revoked key error = %v, want repository.ErrAPIKeyRevoked", err)
	}

	stillRevoked, err := repo.ByID(context.Background(), "user-1", key.ID)
	if err != nil {
		t.Fatalf("ByID() after revoked update error = %v", err)
	}

	if stillRevoked.Name == "Should not update" {
		t.Fatal("revoked key name changed after Update(), want immutable revoked key")
	}
}

func TestAPIKeyRepositoryListByUserIDFiltersAndPaginates(t *testing.T) {
	t.Parallel()

	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")

	repo := repository.NewAPIKeyRepository(database)
	now := timestamp.From(repositoryTestNow())

	keys := []*model.APIKey{
		apiKeyRepositoryFixture("active-new", "akactive2", "user-1", model.APIKeyStatusActive, now.Add(2*time.Minute)),
		apiKeyRepositoryFixture("revoked", "akrevoked1", "user-1", model.APIKeyStatusRevoked, now.Add(time.Minute)),
		apiKeyRepositoryFixture("active-old", "akactive1", "user-1", model.APIKeyStatusActive, now),
		apiKeyRepositoryFixture("other-user", "akother01", "user-2", model.APIKeyStatusActive, now.Add(3*time.Minute)),
	}
	for _, key := range keys {
		if err := repo.Create(context.Background(), key); err != nil {
			t.Fatalf("Create(%s) error = %v", key.ID, err)
		}
	}

	active, err := repo.ListByUserID(context.Background(), "user-1", string(model.APIKeyStatusActive), 10, 0)
	if err != nil {
		t.Fatalf("ListByUserID(active) error = %v", err)
	}

	if got := apiKeyIDs(active); strings.Join(got, ",") != "active-new,active-old" {
		t.Fatalf("active IDs = %#v, want active-new,active-old", got)
	}

	revoked, err := repo.ListByUserID(context.Background(), "user-1", string(model.APIKeyStatusRevoked), 10, 0)
	if err != nil {
		t.Fatalf("ListByUserID(revoked) error = %v", err)
	}

	if got := apiKeyIDs(revoked); strings.Join(got, ",") != "revoked" {
		t.Fatalf("revoked IDs = %#v, want revoked", got)
	}

	all, err := repo.ListByUserID(context.Background(), "user-1", "all", 2, 1)
	if err != nil {
		t.Fatalf("ListByUserID(all) error = %v", err)
	}

	if got := apiKeyIDs(all); strings.Join(got, ",") != "revoked,active-old" {
		t.Fatalf("all paginated IDs = %#v, want revoked,active-old", got)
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
		ID:          "key-1",
		KeyID:       "ak123",
		UserID:      "user-1",
		Name:        "Worker",
		KeyPrefix:   "gbp_ak123",
		KeyHash:     "hash-1",
		HashVersion: model.APIKeyHashVersionHMACSHA256,
		Actions:     model.APIKeyActions{model.APIActionAccountRead},
		Status:      model.APIKeyStatusActive,
		CreatedAt:   now,
		UpdatedAt:   now,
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
		ID:          "key-1",
		KeyID:       "ak123",
		UserID:      "user-1",
		Name:        "Worker",
		KeyPrefix:   "gbp_ak123",
		KeyHash:     "hash-1",
		HashVersion: model.APIKeyHashVersionHMACSHA256,
		Actions:     model.APIKeyActions{model.APIActionAccountRead},
		Status:      model.APIKeyStatusActive,
		CreatedAt:   now,
		UpdatedAt:   now,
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

func apiKeyRepositoryFixture(id, keyID, userID string, status model.APIKeyStatus, createdAt timestamp.Time) *model.APIKey {
	return &model.APIKey{
		ID:          id,
		KeyID:       keyID,
		UserID:      userID,
		Name:        id,
		KeyPrefix:   "gbp_" + keyID,
		KeyHash:     "hash-" + id,
		HashVersion: model.APIKeyHashVersionHMACSHA256,
		Actions:     model.APIKeyActions{model.APIActionAccountRead},
		Status:      status,
		CreatedAt:   createdAt,
		UpdatedAt:   createdAt,
	}
}

func apiKeyIDs(keys []*model.APIKey) []string {
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.ID)
	}

	return ids
}
