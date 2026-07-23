package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrInvalidCurrentPassword     = errors.New("current password is incorrect")
	ErrActiveSubscription         = errors.New("cannot delete account with active subscription")
	ErrPasswordlessPasswordUpdate = errors.New("passwordless account cannot update password")
)

type UserService struct {
	authRepository      repository.AuthRepository
	userRepository      repository.UserRepository
	profileRepository   repository.ProfileRepository
	objectCleanup       userObjectCleanupService
	emailService        userEmailService
	subscriptionService subscriptionReader
}

type userObjectCleanupService interface {
	Process(ctx context.Context, jobs []*model.ObjectCleanupJob, attemptedAt timestamp.Time) (ObjectCleanupResult, error)
}

type userEmailService interface {
	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}

var (
	_ userObjectCleanupService = (*ObjectCleanupService)(nil)
	_ userEmailService         = email.EmailService(nil)
)

func NewUserService(
	authRepository repository.AuthRepository,
	userRepository repository.UserRepository,
	profileRepository repository.ProfileRepository,
	objectCleanup userObjectCleanupService,
	emailService userEmailService,
	subscriptionService subscriptionReader,
) *UserService {
	return &UserService{
		authRepository:      authRepository,
		userRepository:      userRepository,
		profileRepository:   profileRepository,
		objectCleanup:       objectCleanup,
		emailService:        emailService,
		subscriptionService: subscriptionService,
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
	// Delete authoritative database state before external side effects.
	now := timestamp.Now()

	deleted, err := s.userRepository.DeleteAccountIfAllowed(ctx, userID, now)
	if err != nil {
		if errors.Is(err, repository.ErrAccountDeletionBlocked) {
			return ErrActiveSubscription
		}

		if errors.Is(err, repository.ErrAccountCheckoutPending) {
			return ErrCheckoutPending
		}

		return fmt.Errorf("failed to delete user: %w", err)
	}

	_, err = s.objectCleanup.Process(ctx, deleted.CleanupJobs, timestamp.Now())
	if err != nil {
		slog.WarnContext(ctx, "account object cleanup deferred", "user_id", userID, "error", err)
	}

	err = s.emailService.SendAccountDeletedEmail(ctx, deleted.Email, deleted.DisplayName)
	if err != nil {
		slog.WarnContext(ctx, "failed to send account deleted email", "user_id", userID, "email", deleted.Email, "error", err)
	}

	return nil
}
