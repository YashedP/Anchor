package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

var (
	ErrResponseTokenInvalid = errors.New("response token is invalid")
	ErrResponseTokenExpired = errors.New("response token is expired")
)

type ResponseTokenService struct {
	repo   repository.AnchorDeliveryRepository
	anchor *AnchorService
	clock  Clock
}

func NewResponseTokenService(repo repository.AnchorDeliveryRepository, anchor *AnchorService, clock Clock) *ResponseTokenService {
	return &ResponseTokenService{repo: repo, anchor: anchor, clock: clock}
}

func (s *ResponseTokenService) Issue(ctx context.Context, occurrence *model.NotificationOccurrence) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate response token: %w", err)
	}

	now := timestamp.From(s.clock.Now())
	expiresAt := occurrence.DeadlineAt
	if expiresAt == nil {
		// Maximum prompts is mandatory, so this remains a bounded capability.
		expiresAt = timestamp.Ptr(now.Add(time.Duration(occurrence.MaximumPrompts*occurrence.RepeatSeconds)*time.Second + 24*time.Hour).Time)
	}

	token := base64.RawURLEncoding.EncodeToString(raw)
	record := &model.OccurrenceResponseToken{
		ID: uuid.NewString(), OccurrenceID: occurrence.ID, UserID: occurrence.UserID,
		TokenHash: hashResponseToken(token), CreatedAt: now, ExpiresAt: *expiresAt,
	}
	if err := s.repo.CreateResponseToken(ctx, record); err != nil {
		return "", fmt.Errorf("persist response token: %w", err)
	}

	return token, nil
}

func (s *ResponseTokenService) View(ctx context.Context, publicID, rawToken string) (*model.NotificationOccurrence, error) {
	occurrence, err := s.authorize(ctx, publicID, rawToken)
	if err != nil {
		return nil, err
	}

	return occurrence, nil
}

func (s *ResponseTokenService) Respond(
	ctx context.Context,
	publicID, rawToken, action string,
	snoozedUntil *timestamp.Time,
	note *string,
) (*model.NotificationOccurrence, error) {
	occurrence, err := s.authorize(ctx, publicID, rawToken)
	if err != nil {
		return nil, err
	}

	updated, err := s.anchor.Respond(ctx, occurrence.UserID, occurrence.ID, action, snoozedUntil, note)
	if err != nil {
		return nil, err
	}

	if updated.Terminal() {
		now := timestamp.From(s.clock.Now())
		if err := s.repo.RevokeResponseTokens(ctx, updated.UserID, updated.ID, now); err != nil {
			return nil, fmt.Errorf("revoke terminal response tokens: %w", err)
		}
	}

	return updated, nil
}

func (s *ResponseTokenService) authorize(ctx context.Context, publicID, rawToken string) (*model.NotificationOccurrence, error) {
	if rawToken == "" {
		return nil, ErrResponseTokenInvalid
	}

	occurrence, err := s.anchor.repo.OccurrenceByPublicID(ctx, publicID)
	if err != nil {
		return nil, ErrResponseTokenInvalid
	}

	tokens, err := s.repo.ResponseTokens(ctx, publicID)
	if err != nil {
		return nil, fmt.Errorf("load response tokens: %w", err)
	}

	candidate := hashResponseToken(rawToken)
	now := s.clock.Now()
	matchedExpired := false
	for _, token := range tokens {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token.TokenHash)) != 1 {
			continue
		}
		if occurrence.Terminal() {
			return occurrence, nil
		}
		if token.RevokedAt != nil || !token.ExpiresAt.After(now) {
			matchedExpired = true
			continue
		}

		return occurrence, nil
	}

	if matchedExpired {
		return nil, ErrResponseTokenExpired
	}

	return nil, ErrResponseTokenInvalid
}

func hashResponseToken(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}
