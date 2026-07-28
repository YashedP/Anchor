package service //nolint:testpackage

import (
	"errors"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestAPIKeyCursorRoundTripAndFingerprintValidation(t *testing.T) {
	t.Parallel()

	evaluatedAt := timestamp.From(time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC))
	createdAt := evaluatedAt.Add(-time.Hour)
	lastUsedAt := evaluatedAt.Add(-time.Minute)
	key := &model.APIKey{
		ID:         "key-1",
		Name:       "Worker",
		CreatedAt:  createdAt,
		LastUsedAt: &lastUsedAt,
	}
	input := APIKeyListInput{
		Status:       APIKeyListStatusAll,
		Availability: string(model.APIKeyAvailabilityActive),
		Search:       "worker",
		Sort:         "last_used_at",
		Direction:    "desc",
		Limit:        25,
	}
	fingerprint := apiKeyListFingerprint(input)

	encoded, err := encodeAPIKeyCursor(apiKeyCursorMoveNext, 25, evaluatedAt, key, input.Sort, fingerprint)
	if err != nil {
		t.Fatalf("encodeAPIKeyCursor() error = %v", err)
	}

	cursor, present, err := decodeAPIKeyCursor(encoded, fingerprint)
	if err != nil {
		t.Fatalf("decodeAPIKeyCursor() error = %v", err)
	}

	if !present ||
		cursor.PageStart != 25 ||
		cursor.ID != key.ID ||
		cursor.Name != "worker" ||
		!cursor.EvaluatedAt.Equal(evaluatedAt.Time) ||
		cursor.LastUsedAt == nil ||
		!cursor.LastUsedAt.Equal(lastUsedAt.Time) {
		t.Fatalf("decodeAPIKeyCursor() = %#v, present %v", cursor, present)
	}

	changed := input
	changed.Search = "different"

	if _, _, err := decodeAPIKeyCursor(encoded, apiKeyListFingerprint(changed)); !errors.Is(err, ErrInvalidAPIKeyCursor) {
		t.Fatalf("decodeAPIKeyCursor(changed view) error = %v, want ErrInvalidAPIKeyCursor", err)
	}

	if _, _, err := decodeAPIKeyCursor("not-a-cursor", fingerprint); !errors.Is(err, ErrInvalidAPIKeyCursor) {
		t.Fatalf("decodeAPIKeyCursor(malformed) error = %v, want ErrInvalidAPIKeyCursor", err)
	}
}

func TestAPIKeyCursorKeepsNullSortValuesInTheirTier(t *testing.T) {
	t.Parallel()

	evaluatedAt := timestamp.From(time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC))
	key := &model.APIKey{
		ID:        "key-never-used",
		Name:      "Never used",
		CreatedAt: evaluatedAt.Add(-time.Hour),
	}
	input := APIKeyListInput{
		Status:    APIKeyListStatusAll,
		Sort:      "last_used_at",
		Direction: "desc",
		Limit:     25,
	}
	fingerprint := apiKeyListFingerprint(input)

	encoded, err := encodeAPIKeyCursor(apiKeyCursorMoveNext, 25, evaluatedAt, key, input.Sort, fingerprint)
	if err != nil {
		t.Fatalf("encodeAPIKeyCursor() error = %v", err)
	}

	cursor, _, err := decodeAPIKeyCursor(encoded, fingerprint)
	if err != nil {
		t.Fatalf("decodeAPIKeyCursor() error = %v", err)
	}

	if cursor.Tier != 1 || cursor.LastUsedAt != nil {
		t.Fatalf("null last-used cursor = %#v, want tier 1 with nil timestamp", cursor)
	}
}
