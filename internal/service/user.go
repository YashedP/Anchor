package service

import (
	"context"
	"errors"
	"log/slog"

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrActiveSubscription = errors.New("cannot delete account with active subscription")

// UserService owns the account lifecycle around a user: onboarding and
// deletion. Identity owns the user row; this service runs the product side
// inside identity's transactions and the side effects after them.
type UserService struct {
	accounts      userAccounts
	objectCleanup userObjectCleanupService
	emailService  userEmailService
}

// userAccounts is the identity half of the account lifecycle.
type userAccounts interface {
	DeleteAccount(ctx context.Context, userID string, product identity.TxHook) (string, error)
	CompleteOnboarding(ctx context.Context, userID string, now timestamp.Time, product identity.TxHook) (string, error)
}

type userObjectCleanupService interface {
	Process(ctx context.Context, jobs []*model.ObjectCleanupJob, attemptedAt timestamp.Time) (ObjectCleanupResult, error)
}

type userEmailService interface {
	SendWelcomeEmail(ctx context.Context, email, name string) error
	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}

var (
	_ userAccounts             = (*identity.Service)(nil)
	_ userObjectCleanupService = (*ObjectCleanupService)(nil)
	_ userEmailService         = email.EmailService(nil)
)

func NewUserService(
	accounts userAccounts,
	objectCleanup userObjectCleanupService,
	emailService userEmailService,
) *UserService {
	return &UserService{
		accounts:      accounts,
		objectCleanup: objectCleanup,
		emailService:  emailService,
	}
}

func (s *UserService) DeleteAccount(ctx context.Context, userID string) error {
	// Delete authoritative database state before external side effects.
	now := timestamp.Now()

	deletion := &repository.AccountDeletion{UserID: userID, Now: now}

	email, err := s.accounts.DeleteAccount(ctx, userID, deletion)
	if err != nil {
		if errors.Is(err, repository.ErrAccountDeletionBlocked) {
			return ErrActiveSubscription
		}

		if errors.Is(err, repository.ErrAccountCheckoutPending) {
			return ErrCheckoutPending
		}

		return err //nolint:wrapcheck // Identity wraps it as the user deletion failure.
	}

	_, err = s.objectCleanup.Process(ctx, deletion.CleanupJobs, timestamp.Now())
	if err != nil {
		slog.WarnContext(ctx, "account object cleanup deferred", "user_id", userID, "error", err)
	}

	err = s.emailService.SendAccountDeletedEmail(ctx, email, deletion.DisplayName)
	if err != nil {
		slog.WarnContext(ctx, "failed to send account deleted email", "user_id", userID, "email", email, "error", err)
	}

	return nil
}

// CompleteOnboarding records onboarding and the display name, then sends a
// best-effort welcome email. Onboarding is account UX state, not auth.
func (s *UserService) CompleteOnboarding(ctx context.Context, userID, name string) error {
	now := timestamp.Now()

	email, err := s.accounts.CompleteOnboarding(ctx, userID, now, &repository.OnboardingProfile{UserID: userID, Name: name, Now: now})
	if err != nil {
		return err //nolint:wrapcheck // Identity wraps it as the onboarding failure.
	}

	err = s.emailService.SendWelcomeEmail(ctx, email, name)
	if err != nil {
		slog.WarnContext(ctx, "failed to send welcome email", "error", err, "email", email)
	}

	slog.InfoContext(ctx, "onboarding completed", "user_id", userID)

	return nil
}
