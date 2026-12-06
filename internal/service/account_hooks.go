package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// AccountHooks is the product work identity workflows run for an account:
// provisioning a new account's product rows and reading the profile name auth
// emails greet the user by. Identity runs the transactional methods inside its
// own transactions.
type AccountHooks struct {
	profileRepository repository.ProfileRepository
}

func NewAccountHooks(profileRepository repository.ProfileRepository) *AccountHooks {
	return &AccountHooks{profileRepository: profileRepository}
}

// ProvisionAccount inserts the product rows every new account has, an empty
// profile and a free subscription.
func (h *AccountHooks) ProvisionAccount(ctx context.Context, tx *sqlx.Tx, userID string, now timestamp.Time) error {
	provision := &repository.AccountProvisioning{
		Profile: &model.Profile{
			ID:        uuid.New().String(),
			UserID:    userID,
			Name:      "",
			CreatedAt: now,
			UpdatedAt: now,
		},
		Subscription: newFreeSubscription(userID, now),
	}

	return provision.RunInTx(ctx, tx) //nolint:wrapcheck // Identity storage wraps hook errors.
}

// EmailChangeDisplayName loads the greeting name for email-change messages:
// the profile name, or "User" when it is blank or missing.
func (h *AccountHooks) EmailChangeDisplayName(ctx context.Context, tx *sqlx.Tx, userID string) (string, error) {
	displayName := &repository.EmailChangeDisplayName{UserID: userID}
	if err := displayName.RunInTx(ctx, tx); err != nil {
		return "", err //nolint:wrapcheck // Identity storage wraps hook errors.
	}

	return displayName.DisplayName, nil
}

// ProfileName reads the account's profile name for auth notifications.
func (h *AccountHooks) ProfileName(ctx context.Context, userID string) (string, error) {
	profile, err := h.profileRepository.ByUserID(ctx, userID)
	if err != nil {
		return "", err //nolint:wrapcheck // Identity logs the repository error unchanged.
	}

	return profile.Name, nil
}
