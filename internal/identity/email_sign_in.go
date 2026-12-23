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
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// StartEmailSignIn creates a browser-bound challenge without provisioning an
// account. Unknown emails become users only after a valid code is consumed.
func (s *Service) StartEmailSignIn(ctx context.Context, email string) (*EmailAuthChallengeStart, error) {
	var userID *string

	user, err := s.userRepository.ByEmail(ctx, email)
	switch {
	case err == nil:
		userID = &user.ID
	case errors.Is(err, store.ErrUserNotFound):
		// Leave userID nil. Valid code verification provisions an account if
		// the email is still unclaimed at that time.
	default:
		return nil, fmt.Errorf("lookup email-code owner: %w", err)
	}

	code, err := generateEmailAuthCode()
	if err != nil {
		return nil, err
	}

	expiresAt := timestamp.Now().Add(s.emailTokenExpiry)

	browserSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate email challenge browser secret: %w", err)
	}

	challenge := &model.EmailAuthChallenge{
		UserID:            userID,
		Email:             email,
		Purpose:           model.EmailAuthChallengePurposeSignIn,
		BrowserSecretHash: hashOpaqueToken(browserSecret),
		CodeHash:          hashEmailAuthCode(browserSecret, code),
		ExpiresAt:         expiresAt,
	}
	if err := s.emailAuthChallengeRepository.Create(ctx, challenge); err != nil {
		if !errors.Is(err, store.ErrEmailAuthChallengeOwnerChanged) {
			return nil, fmt.Errorf("create email sign-in challenge: %w", err)
		}

		// The requested address moved away from the initially observed owner.
		// Preserve sign-up semantics without allowing the challenge to authenticate
		// that former owner.
		challenge.ID = ""
		challenge.UserID = nil

		if err := s.emailAuthChallengeRepository.Create(ctx, challenge); err != nil {
			return nil, fmt.Errorf("create unbound email sign-in challenge: %w", err)
		}
	}

	if err := s.emailService.SendSignInCodeEmail(ctx, email, formatEmailAuthCode(code), s.emailTokenExpiry); err != nil {
		return nil, fmt.Errorf("send sign-in code email: %w", err)
	}

	slog.InfoContext(ctx, "sign-in code sent", "email", email, "email_challenge_id", challenge.ID)

	return &EmailAuthChallengeStart{
		ChallengeID:   challenge.ID,
		BrowserSecret: browserSecret,
		ExpiresAt:     expiresAt,
	}, nil
}

func (s *Service) CompleteEmailSignIn(
	ctx context.Context,
	challengeID, browserSecret, code string,
	info SessionRequestInfo,
) (*EmailSignInCompletion, error) {
	now := timestamp.Now()
	userID := uuid.New().String()
	user := &model.User{
		ID:        userID,
		CreatedAt: now,
	}
	provision := s.provisionAccount(userID, now)

	sessionStart, err := s.newSession("", info)
	if err != nil {
		return nil, err
	}

	authenticated, err := s.authRepository.CompleteEmailSignIn(
		ctx,
		challengeID,
		hashOpaqueToken(browserSecret),
		hashEmailAuthCode(browserSecret, code),
		emailAuthMaxAttempts,
		user,
		sessionStart.Session,
		now,
		provision,
	)
	if errors.Is(err, store.ErrDuplicateEmail) {
		decision.Record(ctx, decision.New(decision.RequestRepeated, "address_changed_owner", decision.ID("challenge_id", challengeID)))

		authenticated, err = s.authRepository.CompleteEmailSignIn(
			ctx,
			challengeID,
			hashOpaqueToken(browserSecret),
			hashEmailAuthCode(browserSecret, code),
			emailAuthMaxAttempts,
			user,
			sessionStart.Session,
			now,
			provision,
		)
	}

	if err != nil {
		recordCodeRefusal(ctx, err, challengeID, model.EmailAuthChallengePurposeSignIn)

		switch {
		case errors.Is(err, store.ErrEmailAuthCodeInvalid):
			return nil, ErrEmailAuthCodeInvalid
		case errors.Is(err, store.ErrEmailAuthChallengeNotFound):
			return nil, ErrEmailAuthChallengeInvalid
		}

		return nil, fmt.Errorf("complete email sign-in: %w", err)
	}

	slog.InfoContext(ctx, "user authenticated via email code", "user_id", authenticated.ID, "email", authenticated.Email)

	sessionStart, err = s.withAccessToken(sessionStart)
	if err != nil {
		return nil, err
	}

	return &EmailSignInCompletion{User: authenticated, SessionStart: sessionStart}, nil
}

// provisionAccount returns the product work that gives a new account its
// product rows inside the identity transaction that inserts the user.
func (s *Service) provisionAccount(userID string, now timestamp.Time) txHookFunc {
	return txHookFunc(func(ctx context.Context, tx *sqlx.Tx) error {
		return s.products.ProvisionAccount(ctx, tx, userID, now)
	})
}
