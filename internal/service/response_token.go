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
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

const responseCapabilityLifetime = 7 * 24 * time.Hour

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

func (s *ResponseTokenService) Issue(ctx context.Context, notification *model.Notification) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate response token: %w", err)
	}

	now := timestamp.From(s.clock.Now())
	expiresAt := notification.DeadlineAt
	if expiresAt == nil {
		expiresAt = timestamp.Ptr(now.Add(responseCapabilityLifetime).Time)
	}

	token := base64.RawURLEncoding.EncodeToString(raw)
	record := &model.NotificationResponseToken{
		ID: uuid.NewString(), NotificationID: notification.ID, UserID: notification.UserID,
		TokenHash: hashResponseToken(token), CreatedAt: now, ExpiresAt: *expiresAt,
	}
	if err := s.repo.CreateResponseToken(ctx, record); err != nil {
		return "", fmt.Errorf("persist response token: %w", err)
	}

	return token, nil
}

func (s *ResponseTokenService) View(ctx context.Context, publicID, rawToken string) (*model.Notification, error) {
	notification, err := s.authorize(ctx, publicID, rawToken)
	if err != nil {
		return nil, err
	}

	return notification, nil
}

func (s *ResponseTokenService) Respond(
	ctx context.Context,
	publicID, rawToken, action string,
	snoozedUntil *timestamp.Time,
	note *string,
) (*model.Notification, error) {
	notification, err := s.authorize(ctx, publicID, rawToken)
	if err != nil {
		return nil, err
	}

	updated, err := s.anchor.Respond(ctx, notification.UserID, notification.ID, action, snoozedUntil, note)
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

func (s *ResponseTokenService) authorize(ctx context.Context, publicID, rawToken string) (*model.Notification, error) {
	if rawToken == "" {
		return nil, linkRefused(ctx, linkMissing, ErrResponseTokenInvalid)
	}

	notification, err := s.anchor.repo.NotificationByPublicID(ctx, publicID)
	if errors.Is(err, repository.ErrNotificationNotFound) {
		return nil, linkRefused(ctx, linkUnknownNotification, ErrResponseTokenInvalid)
	}
	if err != nil {
		if !interrupted(ctx) {
			// The caller is told the link is invalid, so this is the only record. The
			// text is left out: a database can quote what it was given.
			slog.ErrorContext(ctx, "Anchor response link not checked", "error_kind", workErrorKind(err))
		}

		return nil, linkRefused(ctx, linkNotChecked, ErrResponseTokenInvalid)
	}
	noteWork(ctx, notificationAttributes(notification)...)

	tokens, err := s.repo.ResponseTokens(ctx, publicID)
	if err != nil {
		return nil, fmt.Errorf("load response tokens: %w", err)
	}

	candidate := hashResponseToken(rawToken)
	now := s.clock.Now()
	matchedExpired := false
	refusal := linkUnknownToken
	for _, token := range tokens {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token.TokenHash)) != 1 {
			continue
		}
		if token.RevokedAt != nil || !token.ExpiresAt.After(now) || notification.Terminal() {
			matchedExpired = true
			switch {
			case notification.Terminal():
				refusal = reasonNotificationEnded
			case token.RevokedAt != nil:
				refusal = linkRevoked
			default:
				refusal = linkExpired
			}
			continue
		}

		return notification, nil
	}

	if matchedExpired {
		return nil, linkRefused(ctx, refusal, ErrResponseTokenExpired)
	}

	return nil, linkRefused(ctx, refusal, ErrResponseTokenInvalid)
}

// Why a response link was refused, on the request's span.
const (
	linkMissing             = "missing"
	linkUnknownNotification = "unknown_notification"
	linkUnknownToken        = "unknown_token"
	linkExpired             = "link_expired"
	linkRevoked             = "link_revoked"
	linkNotChecked          = "database_error"
)

// linkRefused records why a response link was refused. The caller only learns that
// it is invalid or no longer available. None of the notes has a fact, so that
// recording one costs the same for every cause a caller must not tell apart; the
// notification's id is on the span when it is known.
func linkRefused(ctx context.Context, reason string, err error) error {
	noteWork(ctx, linkRefusedKey.String(reason))
	decision.Record(ctx, linkRefusal(reason))

	return err
}

func linkRefusal(reason string) decision.Note {
	switch reason {
	case linkMissing:
		return decision.New(vocabulary.RequestRefused, "link_missing")
	case linkUnknownNotification:
		return decision.New(vocabulary.RequestRefused, "link_unknown_notification")
	case linkExpired:
		return decision.New(vocabulary.RequestRefused, "link_expired")
	case linkRevoked:
		return decision.New(vocabulary.RequestRefused, "link_revoked")
	case reasonNotificationEnded:
		return decision.New(vocabulary.RequestRefused, "link_notification_ended")
	case linkNotChecked:
		// Its line says so already.
		return decision.New(vocabulary.RequestRefused, "link_not_checked").LoggedElsewhere()
	default:
		return decision.New(vocabulary.RequestRefused, "link_unknown_token")
	}
}

func hashResponseToken(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}
