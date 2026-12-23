package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func (s *Service) RequestEmailChange(ctx context.Context, userID, sessionID, newEmail string) (*EmailAuthChallengeStart, error) {
	code, err := generateEmailAuthCode()
	if err != nil {
		return nil, err
	}

	now := timestamp.Now()
	expiresAt := now.Add(s.emailTokenExpiry)

	browserSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate email change browser secret: %w", err)
	}

	challenge := &model.EmailAuthChallenge{
		ID:                uuid.New().String(),
		Email:             newEmail,
		Purpose:           model.EmailAuthChallengePurposeEmailChange,
		BrowserSecretHash: hashOpaqueToken(browserSecret),
		CodeHash:          hashEmailAuthCode(browserSecret, code),
		ExpiresAt:         expiresAt,
		CreatedAt:         now,
	}

	var displayName string

	loadDisplayName := txHookFunc(func(ctx context.Context, tx *sqlx.Tx) error {
		name, err := s.products.EmailChangeDisplayName(ctx, tx, userID)
		if err != nil {
			return err //nolint:wrapcheck // Identity storage wraps hook errors.
		}

		displayName = name

		return nil
	})

	oldEmail, err := s.authRepository.RequestEmailChange(
		ctx, userID, sessionID, challenge, loadDisplayName,
	)
	switch {
	case err == nil:
		// Continue to side effects after the DB state commits.
	case errors.Is(err, store.ErrEmailAlreadySet):
		return nil, ErrEmailAlreadySet
	case errors.Is(err, store.ErrDuplicateEmail):
		return nil, fmt.Errorf("email already in use: %w", ErrEmailAlreadyExists)
	default:
		return nil, fmt.Errorf("request email change: %w", err)
	}

	err = s.emailService.SendEmailChangeCodeEmail(ctx, newEmail, formatEmailAuthCode(code), displayName, s.emailTokenExpiry)
	if err != nil {
		return nil, fmt.Errorf("failed to send email change code: %w", err)
	}

	err = s.emailService.SendEmailChangeNotification(ctx, oldEmail, newEmail, displayName)
	if err != nil {
		// Log error but don't fail the request
		slog.WarnContext(ctx, "failed to send email change notification", "error", logtext.Error(err), "user_id", userID)
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "notice_not_sent", decision.Name("notice", "email_change")).LoggedElsewhere())
	}

	return &EmailAuthChallengeStart{ChallengeID: challenge.ID, BrowserSecret: browserSecret, ExpiresAt: expiresAt}, nil
}

func (s *Service) CompleteEmailChange(
	ctx context.Context,
	challengeID, browserSecret, code, userID, sessionID string,
) (*model.User, error) {
	user, err := s.authRepository.CompleteEmailChange(
		ctx,
		challengeID,
		hashOpaqueToken(browserSecret),
		hashEmailAuthCode(browserSecret, code),
		userID,
		sessionID,
		emailAuthMaxAttempts,
		timestamp.Now(),
	)
	recordCodeRefusal(ctx, err, challengeID, model.EmailAuthChallengePurposeEmailChange)

	switch {
	case err == nil:
		slog.InfoContext(ctx, "account email changed", "user_id", userID, "email_challenge_id", challengeID)

		return user, nil
	case errors.Is(err, store.ErrEmailAuthCodeInvalid):
		return nil, ErrEmailAuthCodeInvalid
	case errors.Is(err, store.ErrEmailAuthChallengeNotFound):
		return nil, ErrEmailAuthChallengeInvalid
	case errors.Is(err, store.ErrPendingEmailMissing):
		return nil, ErrPendingEmailMissing
	case errors.Is(err, store.ErrPendingEmailMismatch):
		return nil, ErrPendingEmailMismatch
	case errors.Is(err, store.ErrDuplicateEmail):
		return nil, fmt.Errorf("email already in use: %w", ErrEmailAlreadyExists)
	default:
		return nil, fmt.Errorf("complete email change: %w", err)
	}
}
