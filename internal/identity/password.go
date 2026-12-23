package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func (s *Service) Login(ctx context.Context, email, password string) (*model.User, error) {
	email = strings.TrimSpace(strings.ToLower(email))

	user, err := s.userRepository.ByEmail(ctx, email)

	passwordHash := dummyPasswordHash
	if err == nil && user.HasPasswordConfigured() {
		passwordHash = *user.PasswordHash
	}

	passwordErr := s.ComparePassword(password, passwordHash)

	if err != nil {
		if errors.Is(err, store.ErrUserNotFound) {
			return nil, fmt.Errorf("invalid credentials: %w", ErrInvalidCredentials)
		}

		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return nil, ErrPasswordlessAccount
	}

	if passwordErr != nil {
		return nil, fmt.Errorf("invalid credentials: %w", ErrInvalidCredentials)
	}

	return user, nil
}

func (s *Service) HashPassword(password string) (string, error) {
	hashedBytes, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}

	return string(hashedBytes), nil
}

func (s *Service) ComparePassword(password, hash string) error {
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return fmt.Errorf("compare password hash: %w", err)
	}

	return nil
}

func (s *Service) SetPassword(ctx context.Context, userID, newPassword string) error {
	hashedPassword, err := s.HashPassword(newPassword)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}

	if _, err := s.authRepository.SetPasswordIfUnsetAndInvalidateRecovery(ctx, userID, hashedPassword); err != nil {
		if errors.Is(err, store.ErrPasswordAlreadySet) {
			return ErrPasswordAlreadySet
		}

		return fmt.Errorf("failed to set password: %w", err)
	}

	slog.InfoContext(ctx, "password set for passwordless account", "user_id", userID)

	return nil
}

func (s *Service) RemovePassword(ctx context.Context, userID string) (*model.User, error) {
	user, err := s.authRepository.RemovePasswordIfSetAndInvalidateRecovery(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrPasswordNotSet) {
			return nil, ErrAlreadyPasswordless
		}

		return nil, fmt.Errorf("failed to remove password: %w", err)
	}

	slog.InfoContext(ctx, "password removed, account is now passwordless", "user_id", userID)

	return user, nil
}

// UpdatePassword changes a configured password after checking the current
// one. It requires the caller's own session row, and replaces that session
// with a new one (new ID and refresh chain) while deleting every other session
// of the user, all in one transaction, so a revoked but unexpired access token
// cannot change the password and nobody sharing the old refresh chain survives
// the change. The returned start carries the new session's cookies.
func (s *Service) UpdatePassword(
	ctx context.Context,
	userID, currentSessionID, currentPassword, newPassword string,
) (*SessionStart, error) {
	// Check the session before the password, so a revoked session's access
	// token cannot learn whether a guessed password is right.
	if _, err := s.CurrentSession(ctx, userID, currentSessionID); err != nil {
		return nil, err
	}

	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return nil, ErrPasswordlessPasswordUpdate
	}

	err = bcrypt.CompareHashAndPassword([]byte(*user.PasswordHash), []byte(currentPassword))
	if err != nil {
		return nil, ErrInvalidCurrentPassword
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("failed to hash password: %w", err)
	}

	refreshToken, err := generateSessionToken()
	if err != nil {
		return nil, err
	}

	session, err := s.authRepository.UpdatePasswordAndReplaceSession(ctx, store.PasswordChange{
		UserID:               userID,
		CurrentSessionID:     currentSessionID,
		ExpectedPasswordHash: *user.PasswordHash,
		NewPasswordHash:      string(hashedPassword),
		ReplacementID:        uuid.New().String(),
		ReplacementTokenHash: hashOpaqueToken(refreshToken),
		Now:                  timestamp.Now(),
	})

	switch {
	case errors.Is(err, store.ErrPasswordStateChanged):
		return nil, ErrInvalidCurrentPassword
	case errors.Is(err, store.ErrSessionNotFound):
		return nil, ErrSessionNotActive
	case err != nil:
		return nil, fmt.Errorf("failed to update password: %w", err)
	}

	slog.InfoContext(ctx, "password changed; sessions replaced", "user_id", userID, "session_id", session.ID)
	decision.Record(ctx, decision.New(decision.SessionEnded, "password_changed", sessionFacts(session)...).LoggedElsewhere())

	return s.withAccessToken(&SessionStart{RefreshToken: refreshToken, Session: session})
}
