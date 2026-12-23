package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func (s *Service) StartPasswordReset(ctx context.Context, email string) (*EmailAuthChallengeStart, error) {
	code, err := generateEmailAuthCode()
	if err != nil {
		return nil, err
	}

	browserSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate password reset browser secret: %w", err)
	}

	now := timestamp.Now()
	expiresAt := now.Add(s.emailTokenExpiry)
	challenge := &model.EmailAuthChallenge{
		ID:                uuid.New().String(),
		Email:             email,
		Purpose:           model.EmailAuthChallengePurposePasswordReset,
		BrowserSecretHash: hashOpaqueToken(browserSecret),
		CodeHash:          hashEmailAuthCode(browserSecret, code),
		ExpiresAt:         expiresAt,
		CreatedAt:         now,
	}
	start := &EmailAuthChallengeStart{ChallengeID: challenge.ID, BrowserSecret: browserSecret, ExpiresAt: expiresAt}

	err = s.authRepository.CreatePasswordResetChallenge(ctx, email, challenge)
	// Spend the same password-hash cost for every syntactically valid request.
	_ = s.ComparePassword("forgot-password-probe", dummyPasswordHash)

	if err != nil {
		if errors.Is(err, store.ErrUserNotFound) || errors.Is(err, store.ErrPasswordNotSet) {
			// Which of the two is left out on purpose, and so is the address.
			//
			// The handler's delay hides what this function does, here and below: the
			// statements, the e-mail, the lines and the events. It does not hide what
			// is written after it, the request line and the span's totals. So every
			// branch that is answered 202 records one note with one fact, and the
			// totals have one entry of the same length whichever it was. A code that
			// was not delivered gets its note from the handler. What the notes say
			// differs, and only the log and the trace show it.
			decision.Record(ctx, decision.New(decision.FollowupSkipped, "reset_code_not_needed", decision.ID("challenge_id", challenge.ID)))

			return start, nil
		}

		return nil, fmt.Errorf("create password reset challenge: %w", err)
	}

	err = s.emailService.SendPasswordResetCodeEmail(ctx, email, formatEmailAuthCode(code), s.emailTokenExpiry)
	if err != nil {
		return start, fmt.Errorf("%w: %w", ErrForgotPasswordDelivery, err)
	}

	slog.InfoContext(ctx, "password reset code sent", "email", email, "email_challenge_id", challenge.ID)
	decision.Record(ctx, decision.New(decision.FollowupDone, "reset_code_emailed", decision.ID("challenge_id", challenge.ID)))

	return start, nil
}

func (s *Service) CompletePasswordResetChallenge(
	ctx context.Context,
	challengeID, browserSecret, code string,
) (*PasswordResetStart, error) {
	secret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate password reset grant: %w", err)
	}

	expiresAt := timestamp.Now().Add(passwordResetGrantExpiry)
	grant := &model.AuthGrant{
		ID:        uuid.New().String(),
		Type:      model.AuthGrantTypePasswordReset,
		TokenHash: hashOpaqueToken(secret),
		ExpiresAt: expiresAt,
		CreatedAt: timestamp.Now(),
	}

	if err := s.authRepository.CompletePasswordResetChallenge(
		ctx,
		challengeID,
		hashOpaqueToken(browserSecret),
		hashEmailAuthCode(browserSecret, code),
		emailAuthMaxAttempts,
		grant,
		grant.CreatedAt,
	); err != nil {
		recordCodeRefusal(ctx, err, challengeID, model.EmailAuthChallengePurposePasswordReset)

		switch {
		case errors.Is(err, store.ErrEmailAuthCodeInvalid):
			return nil, ErrEmailAuthCodeInvalid
		case errors.Is(err, store.ErrEmailAuthChallengeNotFound):
			return nil, ErrEmailAuthChallengeInvalid
		}

		return nil, fmt.Errorf("complete password reset challenge: %w", err)
	}

	return &PasswordResetStart{GrantSecret: secret, ExpiresAt: expiresAt}, nil
}

func (s *Service) ResetPassword(
	ctx context.Context,
	grantSecret, newPassword string,
	info SessionRequestInfo,
) (*PasswordResetCompletion, error) {
	passwordHash, err := s.HashPassword(newPassword)
	if err != nil {
		return nil, fmt.Errorf("hash recovered password: %w", err)
	}

	sessionStart, err := s.newSession("", info)
	if err != nil {
		return nil, err
	}

	userID, err := s.authRepository.CompletePasswordReset(
		ctx,
		hashOpaqueToken(grantSecret),
		passwordHash,
		sessionStart.Session,
		timestamp.Now(),
	)
	if err != nil {
		if errors.Is(err, store.ErrAuthGrantNotFound) {
			decision.Record(ctx, decision.New(decision.CredentialRejected, "reset_grant_not_live"))

			return nil, ErrInvalidVerifyToken
		}

		return nil, fmt.Errorf("complete password reset: %w", err)
	}

	slog.InfoContext(ctx, "password reset; sessions replaced", "user_id", userID, "session_id", sessionStart.Session.ID)
	decision.Record(ctx, decision.New(decision.SessionEnded, "password_reset", sessionFacts(sessionStart.Session)...).LoggedElsewhere())

	sessionStart, err = s.withAccessToken(sessionStart)
	if err != nil {
		return nil, err
	}

	return &PasswordResetCompletion{UserID: userID, SessionStart: sessionStart}, nil
}
