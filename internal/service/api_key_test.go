//nolint:wsl_v5 // API-key service tests group setup and assertions tightly for readability.
package service_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const apiKeyTestPrefix = "gbp"

func TestAPIKeyServiceCreateAuthenticateAndRevoke(t *testing.T) {
	t.Parallel()

	repo := newMemoryAPIKeyRepo()
	svc := service.NewAPIKeyService(repo, []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)

	result, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:      "user-1",
		Name:        "Worker",
		Actions:     []string{string(model.APIActionNotificationsCreate)},
		IPAllowlist: []string{"127.0.0.1/32"},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if result.Secret == "" {
		t.Fatal("Create() returned empty secret")
	}

	keyPattern := regexp.MustCompile(`^gbp_ak[0-9a-f]{18}_[A-Z2-7]{52}_[0-9a-f]{8}$`)
	if !keyPattern.MatchString(result.Secret) {
		t.Fatalf("Create() secret = %q, want gbp_<key_id>_<base32_secret>_<checksum>", result.Secret)
	}

	parts := strings.Split(result.Secret, "_")
	if len(parts) != 4 || strings.Contains(parts[2], "_") || len(parts[2]) != 52 {
		t.Fatalf("Create() secret parts = %#v, want delimiter-safe base32 secret", parts)
	}

	if result.APIKey.KeyPrefix != strings.Join(parts[:2], "_") {
		t.Fatalf("Create() key prefix = %q, want %q", result.APIKey.KeyPrefix, strings.Join(parts[:2], "_"))
	}

	if result.APIKey.KeyHash == "" || result.APIKey.KeyHash == result.Secret {
		t.Fatalf("Create() stored unsafe hash %q", result.APIKey.KeyHash)
	}

	verified, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{
		RawKey:    result.Secret,
		IPAddress: "127.0.0.1",
		UserAgent: "test",
	})
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}

	if verified.ID != result.APIKey.ID {
		t.Fatalf("Authenticate() ID = %q, want %q", verified.ID, result.APIKey.ID)
	}

	if repo.keys[result.APIKey.ID].LastUsedAt == nil {
		t.Fatal("Authenticate() did not update usage metadata")
	}

	if err := svc.Revoke(context.Background(), "user-1", result.APIKey.ID, "test"); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}

	firstRevokedAt := repo.keys[result.APIKey.ID].RevokedAt
	firstReason := repo.keys[result.APIKey.ID].RevokedReason
	if err := svc.Revoke(context.Background(), "user-1", result.APIKey.ID, "second"); err != nil {
		t.Fatalf("Revoke() already revoked error = %v", err)
	}

	if repo.keys[result.APIKey.ID].RevokedAt != firstRevokedAt || repo.keys[result.APIKey.ID].RevokedReason != firstReason {
		t.Fatalf("Revoke() already revoked mutated metadata = %#v", repo.keys[result.APIKey.ID])
	}

	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: result.Secret, IPAddress: "127.0.0.1"}); !errors.Is(err, service.ErrAPIKeyRevoked) {
		t.Fatalf("Authenticate() after revoke error = %v, want service.ErrAPIKeyRevoked", err)
	}

	if _, err := svc.Update(context.Background(), service.APIKeyUpdateInput{
		ID:     result.APIKey.ID,
		UserID: "user-1",
		Name:   "Updated after revoke",
	}); !errors.Is(err, service.ErrAPIKeyRevoked) {
		t.Fatalf("Update() after revoke error = %v, want service.ErrAPIKeyRevoked", err)
	}
}

func TestAPIKeyServiceRejectsMalformedAndInvalidInputs(t *testing.T) {
	t.Parallel()

	svc := service.NewAPIKeyService(newMemoryAPIKeyRepo(), []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)

	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: "not-a-key"}); !errors.Is(err, service.ErrAPIKeyMalformed) {
		t.Fatalf("Authenticate() malformed error = %v, want service.ErrAPIKeyMalformed", err)
	}

	if _, err := service.ParseAPIKey("gbp_test_ak000000000000000000_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA_deadbeef", apiKeyTestPrefix); !errors.Is(err, service.ErrAPIKeyMalformed) {
		t.Fatalf("ParseAPIKey() old env format error = %v, want service.ErrAPIKeyMalformed", err)
	}

	if _, err := service.ParseAPIKey("gbp_ak000000000000000000_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA_deadbeef", apiKeyTestPrefix); !errors.Is(err, service.ErrAPIKeyMalformed) {
		t.Fatalf("ParseAPIKey() invalid checksum error = %v, want service.ErrAPIKeyMalformed", err)
	}

	if _, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:  "user-1",
		Name:    "Worker",
		Actions: []string{"unknown:write"},
	}); !errors.Is(err, service.ErrAPIKeyActionsInvalid) {
		t.Fatalf("Create() invalid actions error = %v, want service.ErrAPIKeyActionsInvalid", err)
	}

	if _, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:      "user-1",
		Name:        "Worker",
		Actions:     []string{string(model.APIActionAccountRead)},
		IPAllowlist: []string{"127.0.0.1"},
	}); !errors.Is(err, service.ErrAPIKeyIPAllowlistInvalid) {
		t.Fatalf("Create() invalid cidr error = %v, want service.ErrAPIKeyIPAllowlistInvalid", err)
	}
}

func TestAPIKeyServiceRejectsWrongPepper(t *testing.T) {
	t.Parallel()

	repo := newMemoryAPIKeyRepo()
	creator := service.NewAPIKeyService(repo, []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)
	verifier := service.NewAPIKeyService(repo, []byte("abcdefghijklmnopqrstuvwxyz123456"), apiKeyTestPrefix, time.Hour)

	result, err := creator.Create(context.Background(), service.APIKeyCreateInput{
		UserID:  "user-1",
		Name:    "Worker",
		Actions: []string{string(model.APIActionAccountRead)},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if _, err := verifier.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: result.Secret}); !errors.Is(err, service.ErrAPIKeyInvalid) {
		t.Fatalf("Authenticate() wrong pepper error = %v, want service.ErrAPIKeyInvalid", err)
	}
}

func TestAPIKeyServiceRejectsExpiredAndNotYetValidKeys(t *testing.T) {
	t.Parallel()

	repo := newMemoryAPIKeyRepo()
	svc := service.NewAPIKeyService(repo, []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)
	past := timestamp.Ptr(time.Now().Add(-time.Hour))
	future := timestamp.Ptr(time.Now().Add(time.Hour))

	expired, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:    "user-1",
		Name:      "Expired",
		Actions:   []string{string(model.APIActionAccountRead)},
		ExpiresAt: past,
	})
	if err != nil {
		t.Fatalf("Create() expired setup error = %v", err)
	}

	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: expired.Secret}); !errors.Is(err, service.ErrAPIKeyExpired) {
		t.Fatalf("Authenticate() expired error = %v, want service.ErrAPIKeyExpired", err)
	}

	notYet, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:    "user-1",
		Name:      "Future",
		Actions:   []string{string(model.APIActionAccountRead)},
		NotBefore: future,
	})
	if err != nil {
		t.Fatalf("Create() not-before setup error = %v", err)
	}

	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: notYet.Secret}); !errors.Is(err, service.ErrAPIKeyNotYetValid) {
		t.Fatalf("Authenticate() not-before error = %v, want service.ErrAPIKeyNotYetValid", err)
	}
}

func TestAPIKeyServiceRejectsSuspendedAndDisallowedIPKeys(t *testing.T) {
	t.Parallel()

	repo := newMemoryAPIKeyRepo()
	svc := service.NewAPIKeyService(repo, []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)

	suspended, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:  "user-1",
		Name:    "Suspended",
		Actions: []string{string(model.APIActionAccountRead)},
	})
	if err != nil {
		t.Fatalf("Create() suspended setup error = %v", err)
	}

	repo.keys[suspended.APIKey.ID].Status = model.APIKeyStatusSuspended

	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: suspended.Secret}); !errors.Is(err, service.ErrAPIKeySuspended) {
		t.Fatalf("Authenticate() suspended error = %v, want service.ErrAPIKeySuspended", err)
	}

	ipRestricted, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:      "user-1",
		Name:        "IP restricted",
		Actions:     []string{string(model.APIActionAccountRead)},
		IPAllowlist: []string{"127.0.0.1/32"},
	})
	if err != nil {
		t.Fatalf("Create() ip allowlist setup error = %v", err)
	}

	_, err = svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{
		RawKey:    ipRestricted.Secret,
		IPAddress: "203.0.113.10",
	})
	if !errors.Is(err, service.ErrAPIKeyIPNotAllowed) {
		t.Fatalf("Authenticate() ip allowlist error = %v, want service.ErrAPIKeyIPNotAllowed", err)
	}
}

func TestAPIKeyServiceUpdatePreservesActions(t *testing.T) {
	t.Parallel()

	repo := newMemoryAPIKeyRepo()
	svc := service.NewAPIKeyService(repo, []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)
	result, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:      "user-1",
		Name:        "Worker",
		Actions:     []string{string(model.APIActionNotificationsCreate)},
		IPAllowlist: []string{"127.0.0.1/32"},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	notBefore := timestamp.Ptr(time.Now().Add(time.Hour))
	expiresAt := timestamp.Ptr(time.Now().Add(24 * time.Hour))
	updated, err := svc.Update(context.Background(), service.APIKeyUpdateInput{
		ID:          result.APIKey.ID,
		UserID:      "user-1",
		Name:        "Renamed worker",
		NotBefore:   notBefore,
		ExpiresAt:   expiresAt,
		IPAllowlist: []string{"203.0.113.0/24"},
	})
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	if !model.APIActionAllows(updated.Actions, model.APIActionNotificationsCreate) {
		t.Fatalf("Update() actions = %#v, want preserved notifications:create", updated.Actions)
	}

	if updated.Name != "Renamed worker" ||
		strings.Join(updated.IPAllowlist.Strings(), ",") != "203.0.113.0/24" ||
		updated.NotBefore == nil ||
		updated.ExpiresAt == nil {
		t.Fatalf("Update() updated key = %#v, want mutable metadata changed", updated)
	}
}

func TestAPIKeyServiceUsageMetadataRespectsStaleInterval(t *testing.T) {
	t.Parallel()

	repo := newMemoryAPIKeyRepo()
	svc := service.NewAPIKeyService(repo, []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)
	result, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:  "user-1",
		Name:    "Worker",
		Actions: []string{string(model.APIActionAccountRead)},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: result.Secret, IPAddress: "127.0.0.1", UserAgent: "first"}); err != nil {
		t.Fatalf("Authenticate() first error = %v", err)
	}

	if repo.usageTouches != 1 || repo.usageUpdates != 1 {
		t.Fatalf("usage calls/updates after first verify = %d/%d, want 1/1", repo.usageTouches, repo.usageUpdates)
	}

	firstUsedAt := *repo.keys[result.APIKey.ID].LastUsedAt
	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: result.Secret, IPAddress: "127.0.0.2", UserAgent: "second"}); err != nil {
		t.Fatalf("Authenticate() second error = %v", err)
	}

	if repo.usageTouches != 1 || repo.usageUpdates != 1 {
		t.Fatalf("usage calls/updates after immediate verify = %d/%d, want still 1/1", repo.usageTouches, repo.usageUpdates)
	}

	if !repo.keys[result.APIKey.ID].LastUsedAt.Equal(firstUsedAt.Time) || repo.keys[result.APIKey.ID].LastUsedIP != "127.0.0.1" {
		t.Fatalf("usage metadata changed before stale interval: %#v", repo.keys[result.APIKey.ID])
	}

	old := timestamp.Ptr(time.Now().Add(-2 * time.Hour))
	repo.keys[result.APIKey.ID].LastUsedAt = old
	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: result.Secret, IPAddress: "127.0.0.3", UserAgent: "third"}); err != nil {
		t.Fatalf("Authenticate() stale error = %v", err)
	}

	if repo.usageTouches != 2 || repo.usageUpdates != 2 || repo.keys[result.APIKey.ID].LastUsedIP != "127.0.0.3" {
		t.Fatalf("usage metadata after stale verify calls/updates/ip = %d/%d/%q, want 2/2/127.0.0.3", repo.usageTouches, repo.usageUpdates, repo.keys[result.APIKey.ID].LastUsedIP)
	}
}

func TestAPIKeyServiceAllowsAuthorizedRequestDuringConcurrentRevocation(t *testing.T) {
	t.Parallel()

	repo := newMemoryAPIKeyRepo()
	svc := service.NewAPIKeyService(repo, []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)
	result, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID: "user-1", Name: "Worker", Actions: []string{string(model.APIActionAccountRead)},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	repo.beforeTouch = func(key *model.APIKey) {
		key.Status = model.APIKeyStatusRevoked
	}

	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: result.Secret}); err != nil {
		t.Fatalf("Authenticate() concurrent revoke error = %v", err)
	}
	if repo.usageUpdates != 0 {
		t.Fatalf("usage updates after concurrent revoke = %d, want 0", repo.usageUpdates)
	}
	if _, err := svc.Authenticate(context.Background(), service.APIKeyAuthenticationInput{RawKey: result.Secret}); !errors.Is(err, service.ErrAPIKeyRevoked) {
		t.Fatalf("Authenticate() after revoke error = %v, want ErrAPIKeyRevoked", err)
	}
}

func TestAPIKeyIDFromRaw(t *testing.T) {
	t.Parallel()

	repo := newMemoryAPIKeyRepo()
	svc := service.NewAPIKeyService(repo, []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)
	result, err := svc.Create(context.Background(), service.APIKeyCreateInput{
		UserID:  "user-1",
		Name:    "Worker",
		Actions: []string{string(model.APIActionAccountRead)},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	parts := strings.Split(result.Secret, "_")
	if got := service.APIKeyIDFromRaw(result.Secret, apiKeyTestPrefix); got != parts[1] {
		t.Fatalf("APIKeyIDFromRaw(valid) = %q, want %q", got, parts[1])
	}

	if got := service.APIKeyIDFromRaw("not-a-key", apiKeyTestPrefix); got != "" {
		t.Fatalf("APIKeyIDFromRaw(malformed) = %q, want empty string", got)
	}
}

type memoryAPIKeyRepo struct {
	keys         map[string]*model.APIKey
	usageTouches int
	usageUpdates int
	beforeTouch  func(*model.APIKey)
}

func newMemoryAPIKeyRepo() *memoryAPIKeyRepo {
	return &memoryAPIKeyRepo{keys: map[string]*model.APIKey{}}
}

func (r *memoryAPIKeyRepo) Create(_ context.Context, key *model.APIKey) error {
	keyCopy := *key
	r.keys[key.ID] = &keyCopy

	return nil
}

func (r *memoryAPIKeyRepo) ByID(_ context.Context, userID, id string) (*model.APIKey, error) {
	key, ok := r.keys[id]
	if !ok || key.UserID != userID {
		return nil, repository.ErrAPIKeyNotFound
	}

	keyCopy := *key

	return &keyCopy, nil
}

func (r *memoryAPIKeyRepo) ByKeyID(_ context.Context, keyID string) (*model.APIKey, error) {
	for _, key := range r.keys {
		if key.KeyID == keyID {
			keyCopy := *key

			return &keyCopy, nil
		}
	}

	return nil, repository.ErrAPIKeyNotFound
}

func (r *memoryAPIKeyRepo) ListByUserID(_ context.Context, input repository.APIKeyListQuery) (*repository.APIKeyListResult, error) {
	var keys []*model.APIKey
	for _, key := range r.keys {
		if key.UserID == input.UserID && (input.Status == service.APIKeyListStatusAll || string(key.Status) == input.Status) {
			keyCopy := *key
			keys = append(keys, &keyCopy)
		}
	}

	total := len(keys)
	if input.Limit > 0 && input.Limit < len(keys) {
		keys = keys[:input.Limit]
	}

	return &repository.APIKeyListResult{Items: keys, Total: total}, nil
}

func (r *memoryAPIKeyRepo) Update(_ context.Context, key *model.APIKey) (*model.APIKey, error) {
	existing, ok := r.keys[key.ID]
	if !ok || existing.UserID != key.UserID {
		return nil, repository.ErrAPIKeyNotFound
	}

	if existing.Status == model.APIKeyStatusRevoked {
		return nil, repository.ErrAPIKeyRevoked
	}

	existing.Name = key.Name
	existing.NotBefore = key.NotBefore
	existing.ExpiresAt = key.ExpiresAt
	existing.IPAllowlist = key.IPAllowlist

	keyCopy := *existing

	return &keyCopy, nil
}

func (r *memoryAPIKeyRepo) Revoke(_ context.Context, userID, id, reason string, revokedAt timestamp.Time) error {
	key, ok := r.keys[id]
	if !ok || key.UserID != userID {
		return repository.ErrAPIKeyNotFound
	}

	if key.Status == model.APIKeyStatusRevoked {
		return nil
	}

	key.Status = model.APIKeyStatusRevoked
	key.RevokedReason = reason
	key.RevokedAt = &revokedAt

	return nil
}

func (r *memoryAPIKeyRepo) TouchUsageIfStale(_ context.Context, id, ip, userAgent string, usedAt, staleBefore timestamp.Time) error {
	r.usageTouches++

	key, ok := r.keys[id]
	if !ok {
		return repository.ErrAPIKeyNotFound
	}
	if r.beforeTouch != nil {
		r.beforeTouch(key)
		r.beforeTouch = nil
	}

	if key.Status != model.APIKeyStatusActive {
		return nil
	}

	if key.LastUsedAt != nil && !key.LastUsedAt.Before(staleBefore.Time) {
		return nil
	}

	key.LastUsedAt = &usedAt
	key.LastUsedIP = ip
	key.LastUsedUserAgent = userAgent
	r.usageUpdates++

	return nil
}
