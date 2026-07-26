package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service/email"
)

var (
	ErrInvalidCurrentPassword     = errors.New("current password is incorrect")
	ErrPasswordlessPasswordUpdate = errors.New("passwordless account cannot update password")
)

type UserService struct {
	authRepository    repository.AuthRepository
	userRepository    repository.UserRepository
	profileRepository repository.ProfileRepository
	emailService      userEmailService
	accountCleanup    accountDeletionPreparer
}

type userEmailService interface {
	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}

type accountDeletionPreparer interface {
	PrepareAccountDeletion(ctx context.Context, userID string) error
}

var _ userEmailService = email.EmailService(nil)

func NewUserService(
	authRepository repository.AuthRepository,
	userRepository repository.UserRepository,
	profileRepository repository.ProfileRepository,
	emailService userEmailService,
	accountCleanup accountDeletionPreparer,
) *UserService {
	return &UserService{
		authRepository:    authRepository,
		userRepository:    userRepository,
		profileRepository: profileRepository,
		emailService:      emailService,
		accountCleanup:    accountCleanup,
	}
}

func (s *UserService) ByID(ctx context.Context, id string) (*model.User, error) {
	user, err := s.userRepository.ByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get user by id: %w", err)
	}

	return user, nil
}

func (s *UserService) UpdatePassword(
	ctx context.Context,
	userID, currentSessionID, currentPassword, newPassword string,
) error {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to get user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return ErrPasswordlessPasswordUpdate
	}

	err = bcrypt.CompareHashAndPassword([]byte(*user.PasswordHash), []byte(currentPassword))
	if err != nil {
		return ErrInvalidCurrentPassword
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}

	hashStr := string(hashedPassword)
	if err := s.authRepository.UpdatePasswordAndDeleteOtherSessions(
		ctx,
		userID,
		currentSessionID,
		*user.PasswordHash,
		hashStr,
	); err != nil {
		if errors.Is(err, repository.ErrPasswordStateChanged) {
			return ErrInvalidCurrentPassword
		}

		return fmt.Errorf("failed to update password: %w", err)
	}

	return nil
}

func (s *UserService) DeleteAccount(ctx context.Context, userID string) error {
	if s.accountCleanup != nil {
		if err := s.accountCleanup.PrepareAccountDeletion(ctx, userID); err != nil {
			return fmt.Errorf("prepare Anchor account deletion: %w", err)
		}
	}

	// Delete authoritative database state before external side effects.
	deleted, err := s.userRepository.DeleteAccount(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to delete user: %w", err)
	}

	if err := s.emailService.SendAccountDeletedEmail(ctx, deleted.Email, deleted.DisplayName); err != nil {
		slog.WarnContext(ctx, "failed to send account deleted email",
			"user_id", userID,
			"email", deleted.Email,
			"error", err,
		)
	}

	return nil
}
