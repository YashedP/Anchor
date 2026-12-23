package service

import (
	"context"
	"errors"
	"log/slog"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrActiveSubscription = errors.New("cannot delete account with active subscription")

// UserService owns the account lifecycle around a user: onboarding and
// deletion. Identity owns the user row; deletion runs the product side inside
// identity's transaction, and onboarding touches only the profile.
type UserService struct {
	accounts      userAccounts
	profiles      userProfiles
	objectCleanup userObjectCleanupService
	emailService  userEmailService
}

// userAccounts is the identity half of the account lifecycle.
type userAccounts interface {
	ByID(ctx context.Context, userID string) (*model.User, error)
	DeleteAccount(ctx context.Context, userID string, product identity.TxHook) (string, error)
}

type userProfiles interface {
	CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) error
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
	_ userProfiles             = repository.ProfileRepository(nil)
	_ userObjectCleanupService = (*ObjectCleanupService)(nil)
	_ userEmailService         = email.EmailService(nil)
)

func NewUserService(
	accounts userAccounts,
	profiles userProfiles,
	objectCleanup userObjectCleanupService,
	emailService userEmailService,
) *UserService {
	return &UserService{
		accounts:      accounts,
		profiles:      profiles,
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

	slog.InfoContext(ctx, "account deleted", "user_id", userID, "objects_queued", len(deletion.CleanupJobs))

	result, err := s.objectCleanup.Process(ctx, deletion.CleanupJobs, timestamp.Now())
	if err != nil {
		slog.WarnContext(ctx, "account object cleanup deferred", "user_id", userID, "error", logtext.Error(err))
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "object_deletion_put_off",
			decision.Int("count", len(deletion.CleanupJobs)-int(result.Deleted))).LoggedElsewhere())
	}

	err = s.emailService.SendAccountDeletedEmail(ctx, email, deletion.DisplayName)
	if err != nil {
		slog.WarnContext(ctx, "failed to send account deleted email", "user_id", userID, "email", email, "error", logtext.Error(err))
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "notice_not_sent", decision.Name("notice", "account_deleted")).LoggedElsewhere())
	}

	return nil
}

// CompleteOnboarding records onboarding and the display name, then sends a
// best-effort welcome email. Onboarding is account UX state, not auth.
func (s *UserService) CompleteOnboarding(ctx context.Context, userID, name string) error {
	if err := s.profiles.CompleteOnboarding(ctx, userID, name, timestamp.Now()); err != nil {
		return err //nolint:wrapcheck // The repository wraps it as the onboarding failure.
	}

	slog.InfoContext(ctx, "onboarding completed", "user_id", userID)

	// The welcome email is best effort: onboarding is already recorded.
	user, err := s.accounts.ByID(ctx, userID)
	if err != nil {
		slog.WarnContext(ctx, "failed to load user for welcome email", "error", err, "user_id", userID)
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "notice_not_sent", decision.Name("notice", "welcome")).LoggedElsewhere())

		return nil
	}

	err = s.emailService.SendWelcomeEmail(ctx, user.Email, name)
	if err != nil {
		slog.WarnContext(ctx, "failed to send welcome email", "error", logtext.Error(err), "email", user.Email)
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "notice_not_sent", decision.Name("notice", "welcome")).LoggedElsewhere())
	}

	return nil
}
