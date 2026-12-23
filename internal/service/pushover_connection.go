package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/logger/logtext"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

type PushoverConnectionService struct {
	repo     repository.AnchorRepository
	anchor   *AnchorService
	provider PushoverProvider
	clock    Clock
}

func NewPushoverConnectionService(
	repo repository.AnchorRepository,
	anchor *AnchorService,
	provider PushoverProvider,
	clock Clock,
) *PushoverConnectionService {
	return &PushoverConnectionService{repo: repo, anchor: anchor, provider: provider, clock: clock}
}

func (s *PushoverConnectionService) Test(ctx context.Context, userID string) error {
	token, userKey, err := s.anchor.PushoverCredentials(ctx, userID)
	if err != nil {
		return err
	}

	_, sendErr := s.provider.Send(ctx, pushover.SendRequest{
		Token: token, User: userKey, Title: "Anchor test notification",
		Message: "Your Anchor Pushover connection is working.", Priority: 0,
	})
	now := timestamp.From(s.clock.Now())
	if sendErr != nil {
		if !interrupted(ctx) {
			slog.WarnContext(ctx, "Pushover connection test failed",
				"user_id", userID, "safe_error", deliveryFailureCode(sendErr), "error_kind", workErrorKind(sendErr))
			if code := shownAsUnavailable(sendErr); code != "" {
				decision.Record(ctx, decision.New(decision.AnswerReclassified, "shown_as_unavailable",
					decision.Name("safe_error", code)).LoggedElsewhere())
			}
		}
		switch {
		case errors.Is(sendErr, pushover.ErrInvalidCredentials):
			// Unhealthy suspends every delivery, so only a credential refusal sets it.
			if err := s.repo.MarkConnectionHealth(ctx, userID, model.ConnectionUnhealthy, now); err != nil {
				connectionHealthNotSaved(ctx, userID, model.ConnectionUnhealthy, err)
			}

			return fmt.Errorf("test Pushover connection: %w", pushover.ErrInvalidCredentials)
		case errors.Is(sendErr, pushover.ErrInvalidContent):
			return fmt.Errorf("test Pushover connection: %w", pushover.ErrInvalidContent)
		default:
			return fmt.Errorf("test Pushover connection: %w", pushover.ErrTemporary)
		}
	}

	if err := s.repo.MarkConnectionHealth(ctx, userID, model.ConnectionHealthy, now); err != nil {
		return fmt.Errorf("record healthy Pushover connection: %w", err)
	}
	slog.InfoContext(ctx, "Pushover connection test passed", "user_id", userID)

	return nil
}

// connectionHealthNotSaved records a failure nobody else hears of. The work goes
// on: sends are held, or go out, by the health that is stored.
func connectionHealthNotSaved(ctx context.Context, userID string, health model.ConnectionHealth, err error) {
	slog.WarnContext(ctx, "Pushover connection health not saved",
		"user_id", userID, "connection_health", health, "error_kind", workErrorKind(err), "error", logtext.Error(err))
}
