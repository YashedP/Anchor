package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrAPIKeyInvalid            = errors.New("invalid api key")
	ErrAPIKeyMalformed          = errors.New("malformed api key")
	ErrAPIKeyRevoked            = errors.New("api key revoked")
	ErrAPIKeyExpired            = errors.New("api key expired")
	ErrAPIKeySuspended          = errors.New("api key suspended")
	ErrAPIKeyNotYetValid        = errors.New("api key not yet valid")
	ErrAPIKeyIPNotAllowed       = errors.New("api key ip not allowed")
	ErrAPIKeyActionsInvalid     = errors.New("invalid api key actions")
	ErrAPIKeyNameRequired       = errors.New("api key name required")
	ErrAPIKeyIPAllowlistInvalid = errors.New("invalid api key ip allowlist")
)

const (
	apiKeyIDBytes       = 9
	apiKeySecretBytes   = 32
	apiKeyChecksumBytes = 4
	apiKeyIDLength      = 20
	apiKeySecretLength  = 52
	apiKeyChecksumChars = 8
)

const APIKeyListStatusAll = "all"

type APIKeyCreateInput struct {
	UserID      string
	Name        string
	Actions     []string
	NotBefore   *timestamp.Time
	ExpiresAt   *timestamp.Time
	IPAllowlist []string
}

type APIKeyUpdateInput struct {
	ID          string
	UserID      string
	Name        string
	NotBefore   *timestamp.Time
	ExpiresAt   *timestamp.Time
	IPAllowlist []string
}

type APIKeyAuthenticationInput struct {
	RawKey    string
	IPAddress string
	UserAgent string
}

type APIKeyCreateResult struct {
	APIKey *model.APIKey
	Secret string
}

type APIKeyService struct {
	repo                        repository.APIKeyRepository
	pepper                      []byte
	prefix                      string
	usageMetadataUpdateInterval time.Duration
}

func NewAPIKeyService(repo repository.APIKeyRepository, pepper []byte, prefix string, usageMetadataUpdateInterval time.Duration) *APIKeyService {
	return &APIKeyService{
		repo:                        repo,
		pepper:                      append([]byte(nil), pepper...),
		prefix:                      prefix,
		usageMetadataUpdateInterval: usageMetadataUpdateInterval,
	}
}

func (s *APIKeyService) Create(ctx context.Context, input APIKeyCreateInput) (*APIKeyCreateResult, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, ErrAPIKeyNameRequired
	}

	actions, err := model.NormalizeAPIKeyActions(input.Actions)
	if err != nil {
		return nil, ErrAPIKeyActionsInvalid
	}

	allowlist, err := normalizeIPAllowlist(input.IPAllowlist)
	if err != nil {
		return nil, err
	}

	rawKey, keyID, keyPrefix, err := s.generateRawKey(s.prefix)
	if err != nil {
		return nil, err
	}

	now := timestamp.Now()
	apiKey := &model.APIKey{
		ID:          uuid.New().String(),
		KeyID:       keyID,
		UserID:      input.UserID,
		Name:        name,
		KeyPrefix:   keyPrefix,
		KeyHash:     s.hashRawKey(rawKey),
		HashVersion: model.APIKeyHashVersionHMACSHA256,
		Actions:     actions,
		Status:      model.APIKeyStatusActive,
		NotBefore:   input.NotBefore,
		ExpiresAt:   input.ExpiresAt,
		IPAllowlist: allowlist,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := s.repo.Create(ctx, apiKey); err != nil {
		return nil, fmt.Errorf("create api key: %w", err)
	}

	return &APIKeyCreateResult{APIKey: apiKey, Secret: rawKey}, nil
}

func (s *APIKeyService) List(ctx context.Context, userID, status string, limit, offset int) ([]*model.APIKey, error) {
	keys, err := s.repo.ListByUserID(ctx, userID, status, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}

	return keys, nil
}

func (s *APIKeyService) ByID(ctx context.Context, userID, id string) (*model.APIKey, error) {
	key, err := s.repo.ByID(ctx, userID, id)
	if err != nil {
		return nil, fmt.Errorf("get api key: %w", err)
	}

	return key, nil
}

func (s *APIKeyService) Update(ctx context.Context, input APIKeyUpdateInput) (*model.APIKey, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, ErrAPIKeyNameRequired
	}

	allowlist, err := normalizeIPAllowlist(input.IPAllowlist)
	if err != nil {
		return nil, err
	}

	key := &model.APIKey{
		ID:          input.ID,
		UserID:      input.UserID,
		Name:        name,
		NotBefore:   input.NotBefore,
		ExpiresAt:   input.ExpiresAt,
		IPAllowlist: allowlist,
	}

	updated, err := s.repo.Update(ctx, key)
	if err != nil {
		if errors.Is(err, repository.ErrAPIKeyRevoked) {
			return nil, ErrAPIKeyRevoked
		}

		return nil, fmt.Errorf("update api key: %w", err)
	}

	return updated, nil
}

func (s *APIKeyService) Revoke(ctx context.Context, userID, id, reason string) error {
	if reason == "" {
		reason = "user_revoked"
	}

	if err := s.repo.Revoke(ctx, userID, id, reason, timestamp.Now()); err != nil {
		return fmt.Errorf("revoke api key: %w", err)
	}

	return nil
}

func (s *APIKeyService) Authenticate(ctx context.Context, input APIKeyAuthenticationInput) (*model.APIKey, error) {
	keyID, err := ParseAPIKey(input.RawKey, s.prefix)
	if err != nil {
		return nil, err
	}

	key, err := s.repo.ByKeyID(ctx, keyID)
	if err != nil {
		if errors.Is(err, repository.ErrAPIKeyNotFound) {
			return nil, ErrAPIKeyInvalid
		}

		return nil, fmt.Errorf("get api key by key id: %w", err)
	}

	if key.HashVersion != model.APIKeyHashVersionHMACSHA256 {
		return nil, ErrAPIKeyInvalid
	}

	hash := s.hashRawKey(input.RawKey)
	// Compare credential hashes in constant time so timing does not reveal where a mismatch occurs.
	if subtle.ConstantTimeCompare([]byte(hash), []byte(key.KeyHash)) != 1 {
		return nil, ErrAPIKeyInvalid
	}

	now := timestamp.Now()
	if err := validateAPIKeyUsable(key, now); err != nil {
		return nil, err
	}

	if err := verifyIPAllowlist(key.IPAllowlist, input.IPAddress); err != nil {
		return nil, err
	}

	// Usage metadata is intentionally sampled instead of rewritten on every authenticated
	// request. The repository keeps the stale check in the UPDATE so concurrent requests
	// do one atomic conditional write instead of racing after this service-level read.
	staleBefore := now.Add(-s.usageMetadataUpdateInterval)

	active, usageErr := s.repo.TouchUsageIfActive(ctx, key.ID, input.IPAddress, input.UserAgent, now, staleBefore)
	if usageErr != nil {
		return nil, fmt.Errorf("update api key usage: %w", usageErr)
	}

	if !active {
		return nil, ErrAPIKeyRevoked
	}

	return key, nil
}

func ParseAPIKey(rawKey, apiKeyPrefix string) (string, error) {
	parts := strings.Split(rawKey, "_")
	if len(parts) != 4 || parts[0] != apiKeyPrefix {
		return "", ErrAPIKeyMalformed
	}

	if !validAPIKeyID(parts[1]) || !validAPIKeySecret(parts[2]) || !validAPIKeyChecksum(parts[3]) {
		return "", ErrAPIKeyMalformed
	}

	expected := apiKeyChecksum(parts[1], parts[2], apiKeyPrefix)
	if !hmac.Equal([]byte(expected), []byte(parts[3])) {
		return "", ErrAPIKeyMalformed
	}

	return parts[1], nil
}

func APIKeyIDFromRaw(rawKey, apiKeyPrefix string) string {
	parts := strings.Split(rawKey, "_")
	if len(parts) != 4 || parts[0] != apiKeyPrefix || !validAPIKeyID(parts[1]) {
		return ""
	}

	return parts[1]
}

func (s *APIKeyService) generateRawKey(apiKeyPrefix string) (rawKey string, keyID string, keyPrefix string, err error) {
	idBytes := make([]byte, apiKeyIDBytes)
	if _, err := rand.Read(idBytes); err != nil {
		return "", "", "", fmt.Errorf("generate api key id: %w", err)
	}

	secretBytes := make([]byte, apiKeySecretBytes)
	if _, err := rand.Read(secretBytes); err != nil {
		return "", "", "", fmt.Errorf("generate api key secret: %w", err)
	}

	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secretBytes)
	keyID = "ak" + hex.EncodeToString(idBytes)
	checksum := apiKeyChecksum(keyID, secret, apiKeyPrefix)
	rawKey = strings.Join([]string{apiKeyPrefix, keyID, secret, checksum}, "_")
	keyPrefix = strings.Join([]string{apiKeyPrefix, keyID}, "_")

	return rawKey, keyID, keyPrefix, nil
}

func (s *APIKeyService) hashRawKey(rawKey string) string {
	mac := hmac.New(sha256.New, s.pepper)
	_, _ = mac.Write([]byte(rawKey))

	return hex.EncodeToString(mac.Sum(nil))
}

func apiKeyChecksum(keyID, secret, apiKeyPrefix string) string {
	hash := sha256.Sum256([]byte(strings.Join([]string{apiKeyPrefix, keyID, secret}, "_")))

	return hex.EncodeToString(hash[:apiKeyChecksumBytes])
}

func validAPIKeyID(value string) bool {
	if len(value) != apiKeyIDLength || !strings.HasPrefix(value, "ak") {
		return false
	}

	for _, char := range value[2:] {
		if !isLowerHex(char) {
			return false
		}
	}

	return true
}

func validAPIKeySecret(value string) bool {
	if len(value) != apiKeySecretLength {
		return false
	}

	for _, char := range value {
		if (char < 'A' || char > 'Z') && (char < '2' || char > '7') {
			return false
		}
	}

	_, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(value)

	return err == nil
}

func validAPIKeyChecksum(value string) bool {
	if len(value) != apiKeyChecksumChars {
		return false
	}

	for _, char := range value {
		if !isLowerHex(char) {
			return false
		}
	}

	return true
}

func isLowerHex(char rune) bool {
	return (char >= '0' && char <= '9') || (char >= 'a' && char <= 'f')
}

func validateAPIKeyUsable(key *model.APIKey, now timestamp.Time) error {
	switch key.Status {
	case model.APIKeyStatusActive:
	case model.APIKeyStatusRevoked:
		return ErrAPIKeyRevoked
	case model.APIKeyStatusExpired:
		return ErrAPIKeyExpired
	case model.APIKeyStatusSuspended:
		return ErrAPIKeySuspended
	default:
		return ErrAPIKeyInvalid
	}

	if key.NotBefore != nil && now.Before(key.NotBefore.Time) {
		return ErrAPIKeyNotYetValid
	}

	if key.ExpiresAt != nil && !now.Before(key.ExpiresAt.Time) {
		return ErrAPIKeyExpired
	}

	return nil
}

func normalizeIPAllowlist(values []string) (model.APIKeyIPAllowlist, error) {
	normalized := make(model.APIKeyIPAllowlist, 0, len(values))
	seen := map[string]struct{}{}

	for _, value := range values {
		item := strings.TrimSpace(value)
		if item == "" {
			continue
		}

		_, network, err := net.ParseCIDR(item)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrAPIKeyIPAllowlistInvalid, item)
		}

		cidr := network.String()
		if _, ok := seen[cidr]; ok {
			continue
		}

		seen[cidr] = struct{}{}
		normalized = append(normalized, cidr)
	}

	return normalized, nil
}

func verifyIPAllowlist(allowlist model.APIKeyIPAllowlist, ipAddress string) error {
	if len(allowlist) == 0 {
		return nil
	}

	ip := net.ParseIP(strings.TrimSpace(ipAddress))
	if ip == nil {
		return ErrAPIKeyIPNotAllowed
	}

	for _, value := range allowlist {
		_, network, err := net.ParseCIDR(strings.TrimSpace(value))
		if err != nil {
			return ErrAPIKeyIPNotAllowed
		}

		if network.Contains(ip) {
			return nil
		}
	}

	return ErrAPIKeyIPNotAllowed
}
