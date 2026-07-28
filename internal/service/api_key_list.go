package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrInvalidAPIKeyCursor = errors.New("invalid api key cursor")

const (
	apiKeyCursorVersion      = 1
	apiKeyCursorMoveNext     = "next"
	apiKeyCursorMovePrevious = "previous"
)

type APIKeyListInput struct {
	Status       string
	Availability string
	Search       string
	Sort         string
	Direction    string
	Limit        int
	Cursor       string
	EvaluatedAt  timestamp.Time
}

type APIKeyListPage struct {
	Items          []*model.APIKey
	Limit          int
	TotalCount     int
	PageStart      int
	NextCursor     string
	PreviousCursor string
}

type apiKeyCursor struct {
	Version     int             `json:"v"`
	Move        string          `json:"move"`
	Fingerprint string          `json:"fingerprint"`
	PageStart   int             `json:"page_start"`
	EvaluatedAt timestamp.Time  `json:"evaluated_at"`
	Tier        int             `json:"tier,omitempty"`
	CreatedAt   timestamp.Time  `json:"created_at"`
	LastUsedAt  *timestamp.Time `json:"last_used_at,omitempty"`
	ExpiresAt   *timestamp.Time `json:"expires_at,omitempty"`
	Name        string          `json:"name"`
	ID          string          `json:"id"`
}

func (s *APIKeyService) List(ctx context.Context, userID string, input APIKeyListInput) (*APIKeyListPage, error) {
	fingerprint := apiKeyListFingerprint(input)

	cursor, hasCursor, err := decodeAPIKeyCursor(input.Cursor, fingerprint)
	if err != nil {
		return nil, err
	}

	evaluatedAt := input.EvaluatedAt
	if hasCursor {
		evaluatedAt = cursor.EvaluatedAt
	}

	if evaluatedAt.IsZero() {
		evaluatedAt = timestamp.Now()
	}

	query := repository.APIKeyListQuery{
		UserID:       userID,
		Status:       input.Status,
		Availability: input.Availability,
		Search:       input.Search,
		Sort:         input.Sort,
		Direction:    input.Direction,
		Limit:        input.Limit,
		EvaluatedAt:  evaluatedAt,
	}

	pageStart := 0
	if hasCursor {
		pageStart = cursor.PageStart
		query.Backward = cursor.Move == apiKeyCursorMovePrevious
		query.Boundary = &repository.APIKeyListBoundary{
			Tier:       cursor.Tier,
			Name:       cursor.Name,
			ID:         cursor.ID,
			CreatedAt:  cursor.CreatedAt,
			LastUsedAt: cursor.LastUsedAt,
			ExpiresAt:  cursor.ExpiresAt,
		}
	}

	result, err := s.repo.ListByUserID(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}

	page := &APIKeyListPage{
		Items:      result.Items,
		Limit:      input.Limit,
		TotalCount: result.Total,
		PageStart:  pageStart,
	}
	if len(result.Items) == 0 {
		return page, nil
	}

	if pageStart > 0 {
		page.PreviousCursor, err = encodeAPIKeyCursor(
			apiKeyCursorMovePrevious,
			max(0, pageStart-input.Limit),
			evaluatedAt,
			result.Items[0],
			input.Sort,
			fingerprint,
		)
		if err != nil {
			return nil, err
		}
	}

	if pageStart+len(result.Items) < result.Total {
		page.NextCursor, err = encodeAPIKeyCursor(
			apiKeyCursorMoveNext,
			pageStart+len(result.Items),
			evaluatedAt,
			result.Items[len(result.Items)-1],
			input.Sort,
			fingerprint,
		)
		if err != nil {
			return nil, err
		}
	}

	return page, nil
}

func apiKeyListFingerprint(input APIKeyListInput) string {
	value := strings.Join([]string{
		input.Status,
		input.Availability,
		input.Search,
		input.Sort,
		input.Direction,
		strconv.Itoa(input.Limit),
	}, "\x00")
	sum := sha256.Sum256([]byte(value))

	return hex.EncodeToString(sum[:16])
}

func decodeAPIKeyCursor(encoded, fingerprint string) (apiKeyCursor, bool, error) {
	if encoded == "" {
		return apiKeyCursor{}, false, nil
	}

	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return apiKeyCursor{}, false, ErrInvalidAPIKeyCursor
	}

	var cursor apiKeyCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return apiKeyCursor{}, false, ErrInvalidAPIKeyCursor
	}

	if cursor.Version != apiKeyCursorVersion ||
		(cursor.Move != apiKeyCursorMoveNext && cursor.Move != apiKeyCursorMovePrevious) ||
		cursor.Fingerprint != fingerprint ||
		cursor.PageStart < 0 ||
		cursor.EvaluatedAt.IsZero() ||
		cursor.CreatedAt.IsZero() ||
		cursor.Name == "" ||
		cursor.ID == "" {
		return apiKeyCursor{}, false, ErrInvalidAPIKeyCursor
	}

	return cursor, true, nil
}

func encodeAPIKeyCursor(
	move string,
	pageStart int,
	evaluatedAt timestamp.Time,
	key *model.APIKey,
	sortBy, fingerprint string,
) (string, error) {
	cursor := apiKeyCursor{
		Version:     apiKeyCursorVersion,
		Move:        move,
		Fingerprint: fingerprint,
		PageStart:   pageStart,
		EvaluatedAt: evaluatedAt,
		CreatedAt:   key.CreatedAt,
		LastUsedAt:  key.LastUsedAt,
		ExpiresAt:   key.ExpiresAt,
		Name:        strings.ToLower(key.Name),
		ID:          key.ID,
	}

	switch sortBy {
	case "last_used_at":
		if key.LastUsedAt == nil {
			cursor.Tier = 1
		}
	case "expires_at":
		if key.ExpiresAt == nil {
			cursor.Tier = 1
		}
	}

	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", fmt.Errorf("encode api key cursor: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(raw), nil
}
