package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
)

var (
	ErrInvalidCurrentPassword     = errors.New("current password is incorrect")
	ErrActiveSubscription         = errors.New("cannot delete account with active subscription")
	ErrPasswordlessPasswordUpdate = errors.New("passwordless account cannot update password")
)

type UserService struct {
	userRepository      repository.UserRepository
	profileRepository   repository.ProfileRepository
	fileService         userFileService
	emailService        userEmailService
	subscriptionService subscriptionReader
}

type userFileService interface {
	DeleteAllUserFilesFromStorage(ctx context.Context, userID string) error
}

type userEmailService interface {
	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}

func NewUserService(
	userRepository repository.UserRepository,
	profileRepository repository.ProfileRepository,
	fileService userFileService,
	emailService userEmailService,
	subscriptionService subscriptionReader,
) *UserService {
	return &UserService{
		userRepository:      userRepository,
		profileRepository:   profileRepository,
		fileService:         fileService,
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

func (s *UserService) UpdatePassword(ctx context.Context, userID, currentPassword, newPassword string) (*model.User, error) {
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

	hashStr := string(hashedPassword)
	user.PasswordHash = &hashStr

	err = s.userRepository.Update(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("failed to update password: %w", err)
	}

	return user, nil
}

func (s *UserService) DeleteAccount(ctx context.Context, userID string) error {
	// Check if user has an active paid subscription or current period is still running
	subscription, err := s.subscriptionService.Subscription(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to check subscription: %w", err)
	}

	// Block deletion if user has paid plan (not free) AND (subscription is active OR period hasn't ended yet)
	if subscription.PlanID != model.SubscriptionPlanFree &&
		(subscription.Status == model.SubscriptionStatusActive ||
			(subscription.CurrentPeriodEnd != nil && subscription.CurrentPeriodEnd.After(time.Now()))) {
		return ErrActiveSubscription
	}

	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to get user: %w", err)
	}

	profile, err := s.profileRepository.ByUserID(ctx, userID)
	if err != nil {
		// Continue without profile name if not found
		slog.WarnContext(ctx, "failed to get profile for deletion email", "user_id", userID, "error", err)
	}

	name := "User"
	if profile != nil {
		name = profile.Name
	}

	err = s.fileService.DeleteAllUserFilesFromStorage(ctx, userID)
	if err != nil {
		// Log warning but don't fail - orphaned files are better than failed deletion
		slog.WarnContext(ctx, "failed to delete user files from storage", "user_id", userID, "error", err)
	}

	err = s.emailService.SendAccountDeletedEmail(ctx, user.Email, name)
	if err != nil {
		slog.WarnContext(ctx, "failed to send account deleted email", "user_id", userID, "email", user.Email, "error", err)
	}

	// Delete user from database
	// Foreign key CASCADE will automatically delete:
	// - profiles (ON DELETE CASCADE)
	// - tokens (ON DELETE CASCADE)
	// - files (ON DELETE CASCADE) - DB records only, physical files already deleted above
	// - subscriptions (ON DELETE CASCADE)
	err = s.userRepository.Delete(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to delete user: %w", err)
	}

	return nil
}
