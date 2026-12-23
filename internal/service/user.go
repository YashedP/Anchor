package service

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/logger/logtext"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service/email"
	"github.com/YashedP/Anchor/internal/timestamp"
)

// UserService owns the account lifecycle around a user: onboarding and
// deletion. Identity owns the user row; deletion runs the product side inside
// identity's transaction, and onboarding touches only the profile.
type UserService struct {
	accounts       userAccounts
	profiles       userProfiles
	emailService   userEmailService
	accountCleanup accountDeletionPreparer
}

// userAccounts is the identity half of the account lifecycle.
type userAccounts interface {
	ByID(ctx context.Context, userID string) (*model.User, error)
	DeleteAccount(ctx context.Context, userID string, product identity.TxHook) (string, error)
}

type userProfiles interface {
	CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) error
}

type userEmailService interface {
	SendWelcomeEmail(ctx context.Context, email, name string) error
	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}

// accountDeletionPreparer cancels Anchor's outstanding provider work before
// the account cascade removes the credentials it needs.
type accountDeletionPreparer interface {
	PrepareAccountDeletion(ctx context.Context, userID string) error
}

var (
	_ userAccounts            = (*identity.Service)(nil)
	_ userProfiles            = repository.ProfileRepository(nil)
	_ userEmailService        = email.EmailService(nil)
	_ accountDeletionPreparer = (*AnchorService)(nil)
)

func NewUserService(
	accounts userAccounts,
	profiles userProfiles,
	emailService userEmailService,
	accountCleanup accountDeletionPreparer,
) *UserService {
	return &UserService{
		accounts:       accounts,
		profiles:       profiles,
		emailService:   emailService,
		accountCleanup: accountCleanup,
	}
}

func (s *UserService) DeleteAccount(ctx context.Context, userID string) error {
	if s.accountCleanup != nil {
		if err := s.accountCleanup.PrepareAccountDeletion(ctx, userID); err != nil {
			return fmt.Errorf("prepare Anchor account deletion: %w", err)
		}
	}

	// Delete authoritative database state before external side effects.
	deletion := &repository.AccountDeletion{UserID: userID}

	email, err := s.accounts.DeleteAccount(ctx, userID, deletion)
	if err != nil {
		return err //nolint:wrapcheck // Identity wraps it as the user deletion failure.
	}

	slog.InfoContext(ctx, "account deleted", "user_id", userID)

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
