package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func (s *Service) AuthenticateOAuth(ctx context.Context, input OAuthIdentityInput) (*model.User, error) {
	if err := validateOAuthIdentityForExistingUse(input); err != nil {
		return nil, err
	}

	now := timestamp.Now()

	identity, err := s.authIdentityRepository.ByProviderSubject(ctx, input.Provider, input.ProviderSubject)
	switch {
	case err == nil:
		if err := s.markOAuthIdentityUsed(ctx, identity, input, now); err != nil {
			return nil, fmt.Errorf("update oauth identity use: %w", err)
		}

		user, err := s.userRepository.ByID(ctx, identity.UserID)
		if err != nil {
			return nil, fmt.Errorf("load oauth identity user: %w", err)
		}

		slog.InfoContext(ctx, "user authenticated via OAuth identity", "user_id", user.ID, "provider", input.Provider)

		return user, nil
	case errors.Is(err, store.ErrAuthIdentityNotFound):
		// Continue; unknown provider subject may create a new OAuth account.
	default:
		return nil, fmt.Errorf("lookup oauth identity: %w", err)
	}

	if err := validateOAuthIdentityForCreateOrLink(input); err != nil {
		return nil, err
	}

	_, err = s.userRepository.ByEmail(ctx, input.ProviderEmail)
	switch {
	case err == nil:
		return nil, ErrOAuthIdentityNotLinked
	case errors.Is(err, store.ErrUserNotFound):
		// Continue; no existing account owns this email.
	default:
		return nil, fmt.Errorf("lookup oauth email user: %w", err)
	}

	userID := uuid.New().String()
	user := &model.User{
		ID:        userID,
		Email:     input.ProviderEmail,
		CreatedAt: now,
	}
	identity = &model.AuthIdentity{
		ID:              uuid.New().String(),
		UserID:          userID,
		Provider:        input.Provider,
		ProviderSubject: input.ProviderSubject,
		ProviderEmail:   input.ProviderEmail,
		CreatedAt:       now,
		UpdatedAt:       now,
		LastUsedAt:      &now,
	}

	if err := s.authRepository.ProvisionOAuthAccount(ctx, user, identity, s.provisionAccount(userID, now)); err != nil {
		switch {
		case errors.Is(err, store.ErrDuplicateEmail):
			return nil, ErrOAuthIdentityNotLinked
		case errors.Is(err, store.ErrDuplicateAuthIdentityProviderSubject):
			return nil, ErrOAuthIdentityAlreadyLinked
		case errors.Is(err, store.ErrDuplicateAuthIdentityUserProvider):
			return nil, ErrOAuthProviderAlreadyConnected
		default:
			return nil, fmt.Errorf("provision oauth account: %w", err)
		}
	}

	slog.InfoContext(ctx, "new OAuth user created", "email", input.ProviderEmail, "user_id", userID, "provider", input.Provider)

	return user, nil
}

func (s *Service) ConnectOAuthIdentity(ctx context.Context, userID, sessionID string, input OAuthIdentityInput) error {
	if err := validateOAuthIdentityForCreateOrLink(input); err != nil {
		return err
	}

	if err := s.RequireRecentAuth(ctx, userID, sessionID); err != nil {
		return err
	}

	existingForSubject, err := s.authIdentityRepository.ByProviderSubject(ctx, input.Provider, input.ProviderSubject)
	switch {
	case err == nil && existingForSubject.UserID == userID:
		return ErrOAuthProviderAlreadyConnected
	case err == nil:
		return ErrOAuthIdentityAlreadyLinked
	case errors.Is(err, store.ErrAuthIdentityNotFound):
		// Continue; this provider subject is available to connect.
	default:
		return fmt.Errorf("lookup oauth identity for connect: %w", err)
	}

	_, err = s.authIdentityRepository.ByUserProvider(ctx, userID, input.Provider)
	switch {
	case err == nil:
		return ErrOAuthProviderAlreadyConnected
	case errors.Is(err, store.ErrAuthIdentityNotFound):
		// Continue; this user does not already have this provider connected.
	default:
		return fmt.Errorf("lookup user oauth provider: %w", err)
	}

	now := timestamp.Now()

	identity := &model.AuthIdentity{
		ID:              uuid.New().String(),
		UserID:          userID,
		Provider:        input.Provider,
		ProviderSubject: input.ProviderSubject,
		ProviderEmail:   input.ProviderEmail,
		CreatedAt:       now,
		UpdatedAt:       now,
		LastUsedAt:      &now,
	}

	if err := s.authRepository.ConnectOAuthIdentity(ctx, identity); err != nil {
		switch {
		case errors.Is(err, store.ErrDuplicateAuthIdentityProviderSubject):
			return ErrOAuthIdentityAlreadyLinked
		case errors.Is(err, store.ErrDuplicateAuthIdentityUserProvider):
			return ErrOAuthProviderAlreadyConnected
		default:
			return fmt.Errorf("create oauth identity: %w", err)
		}
	}

	s.notifyOAuthIdentityConnected(ctx, userID, input.Provider, input.ProviderEmail)
	slog.InfoContext(ctx, "oauth identity connected", "user_id", userID, "provider", input.Provider)

	return nil
}

func (s *Service) DisconnectOAuthIdentity(ctx context.Context, userID string, provider model.OAuthProvider) error {
	identity, err := s.authIdentityRepository.ByUserProvider(ctx, userID, provider)
	if err != nil {
		if errors.Is(err, store.ErrAuthIdentityNotFound) {
			decision.Record(ctx, decision.New(decision.TreatedAsEmpty, "provider_not_connected", decision.Name("provider", string(provider))))

			return nil
		}

		return fmt.Errorf("load oauth identity for disconnect: %w", err)
	}

	if err := s.authIdentityRepository.DeleteByUserProvider(ctx, userID, provider); err != nil {
		if errors.Is(err, store.ErrAuthIdentityNotFound) {
			decision.Record(ctx, decision.New(decision.TreatedAsEmpty, "provider_not_connected", decision.Name("provider", string(provider))))

			return nil
		}

		return fmt.Errorf("disconnect oauth identity: %w", err)
	}

	s.notifyOAuthIdentityDisconnected(ctx, userID, provider, identity.ProviderEmail)
	slog.InfoContext(ctx, "oauth identity disconnected", "user_id", userID, "provider", provider)

	return nil
}

func (s *Service) markOAuthIdentityUsed(ctx context.Context, identity *model.AuthIdentity, input OAuthIdentityInput, now timestamp.Time) error {
	verifiedProviderEmail := ""
	if input.ProviderEmailVerified {
		verifiedProviderEmail = input.ProviderEmail
	}

	if err := s.authRepository.MarkOAuthIdentityUsed(ctx, identity.ID, identity.UserID, verifiedProviderEmail, now); err != nil {
		return fmt.Errorf("mark oauth identity used: %w", err)
	}

	return nil
}

func validateOAuthIdentityForExistingUse(input OAuthIdentityInput) error {
	if input.ProviderSubject == "" {
		return ErrOAuthIdentityNotLinked
	}

	return nil
}

func validateOAuthIdentityForCreateOrLink(input OAuthIdentityInput) error {
	if err := validateOAuthIdentityForExistingUse(input); err != nil {
		return err
	}

	if !input.ProviderEmailVerified || input.ProviderEmail == "" {
		return ErrEmailNotVerified
	}

	return nil
}

func (s *Service) notifyOAuthIdentityConnected(ctx context.Context, userID string, provider model.OAuthProvider, providerEmail string) {
	user, displayName, ok := s.notificationUser(ctx, userID)
	if !ok {
		return
	}

	if err := s.emailService.SendOAuthIdentityConnectedEmail(ctx, user.Email, string(provider), providerEmail, displayName); err != nil {
		slog.WarnContext(ctx, "failed to send oauth identity connected notification", "error", logtext.Error(err), "user_id", userID, "provider", provider)
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "notice_not_sent", decision.Name("notice", "oauth_connected")).LoggedElsewhere())
	}
}

func (s *Service) notifyOAuthIdentityDisconnected(ctx context.Context, userID string, provider model.OAuthProvider, providerEmail string) {
	user, displayName, ok := s.notificationUser(ctx, userID)
	if !ok {
		return
	}

	if err := s.emailService.SendOAuthIdentityDisconnectedEmail(ctx, user.Email, string(provider), providerEmail, displayName); err != nil {
		slog.WarnContext(ctx, "failed to send oauth identity disconnected notification", "error", logtext.Error(err), "user_id", userID, "provider", provider)
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "notice_not_sent", decision.Name("notice", "oauth_disconnected")).LoggedElsewhere())
	}
}

func (s *Service) notificationUser(ctx context.Context, userID string) (*model.User, string, bool) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		slog.WarnContext(ctx, "failed to load user for auth notification", "error", err, "user_id", userID)
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "notice_not_sent", decision.Name("notice", "oauth_identity")).LoggedElsewhere())

		return nil, "", false
	}

	displayName := "User"

	profileName, err := s.products.ProfileName(ctx, userID)
	if err != nil {
		slog.WarnContext(ctx, "failed to load profile for auth notification", "error", err, "user_id", userID)
	} else if name := strings.TrimSpace(profileName); name != "" {
		displayName = name
	}

	return user, displayName, true
}
