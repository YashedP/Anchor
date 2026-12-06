package identity

import (
	"context"
	"fmt"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// ByID reads the user with the given ID.
func (s *Service) ByID(ctx context.Context, id string) (*model.User, error) {
	user, err := s.userRepository.ByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get user by id: %w", err)
	}

	return user, nil
}

func (s *Service) SignInMethods(ctx context.Context, userID string) (*model.SignInMethods, error) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load sign-in methods user: %w", err)
	}

	identities, err := s.authIdentityRepository.ListByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load sign-in method oauth identities: %w", err)
	}

	return &model.SignInMethods{
		Password: model.PasswordSignInMethod{Enabled: user.HasPasswordConfigured()},
		EmailCode: model.EmailCodeSignInMethod{
			Email: user.Email,
		},
		OAuthIdentities: identities,
	}, nil
}

// DeleteAccount deletes the user, and by cascade every identity row and
// session, in one transaction that first takes the account lock and runs the
// caller's product hook, which may block the deletion. It returns the deleted
// account's email for side effects after commit.
func (s *Service) DeleteAccount(ctx context.Context, userID string, product TxHook) (string, error) {
	email, err := s.userRepository.DeleteAccountIfAllowed(ctx, userID, product)
	if err != nil {
		return "", fmt.Errorf("failed to delete user: %w", err)
	}

	return email, nil
}

// CompleteOnboarding sets users.onboarded_at and runs the caller's product
// hook in the same transaction. It returns the account's email.
func (s *Service) CompleteOnboarding(ctx context.Context, userID string, now timestamp.Time, product TxHook) (string, error) {
	email, err := s.userRepository.CompleteOnboarding(ctx, userID, now, product)
	if err != nil {
		return "", fmt.Errorf("complete onboarding: %w", err)
	}

	return email, nil
}
