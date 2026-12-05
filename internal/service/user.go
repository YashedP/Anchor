package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrActiveSubscription = errors.New("cannot delete account with active subscription")

// UserService owns the account lifecycle around a user: onboarding and
// deletion. Credentials and sessions belong to AuthService.
type UserService struct {
	userRepository repository.UserRepository
	objectCleanup  userObjectCleanupService
	emailService   userEmailService
}

type userObjectCleanupService interface {
	Process(ctx context.Context, jobs []*model.ObjectCleanupJob, attemptedAt timestamp.Time) (ObjectCleanupResult, error)
}

type userEmailService interface {
	SendWelcomeEmail(ctx context.Context, email, name string) error
	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}

var (
	_ userObjectCleanupService = (*ObjectCleanupService)(nil)
	_ userEmailService         = email.EmailService(nil)
)

func NewUserService(
	userRepository repository.UserRepository,
	objectCleanup userObjectCleanupService,
	emailService userEmailService,
) *UserService {
	return &UserService{
		userRepository: userRepository,
		objectCleanup:  objectCleanup,
		emailService:   emailService,
	}
}

func (s *UserService) ByID(ctx context.Context, id string) (*model.User, error) {
	user, err := s.userRepository.ByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get user by id: %w", err)
	}

	return user, nil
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

// CompleteOnboarding records onboarding and the display name, then sends a
// best-effort welcome email. Onboarding is account UX state, not auth.
func (s *UserService) CompleteOnboarding(ctx context.Context, userID, name string) error {
	email, err := s.userRepository.CompleteOnboarding(ctx, userID, name, timestamp.Now())
	if err != nil {
		return fmt.Errorf("complete onboarding: %w", err)
	}

	err = s.emailService.SendWelcomeEmail(ctx, email, name)
	if err != nil {
		slog.WarnContext(ctx, "failed to send welcome email", "error", err, "email", email)
	}

	slog.InfoContext(ctx, "onboarding completed", "user_id", userID)

	return nil
}
