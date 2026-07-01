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
	authRepository      repository.AuthRepository
	userRepository      repository.UserRepository
	profileRepository   repository.ProfileRepository
	fileService         userFileService
	emailService        userEmailService
	subscriptionService subscriptionReader
}

type userFileService interface {
	AllUserFiles(ctx context.Context, userID string) ([]*model.File, error)
	DeleteFilesFromStorage(ctx context.Context, files []*model.File) error
}

type userEmailService interface {
	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}

func NewUserService(
	authRepository repository.AuthRepository,
	userRepository repository.UserRepository,
	profileRepository repository.ProfileRepository,
	fileService userFileService,
	emailService userEmailService,
	subscriptionService subscriptionReader,
) *UserService {
	return &UserService{
		authRepository:      authRepository,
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

func (s *UserService) UpdatePassword(
	ctx context.Context,
	userID, currentSessionID, currentPassword, newPassword string,
) (*model.User, error) {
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
	if err := s.authRepository.UpdatePasswordAndRevokeOtherSessions(
		ctx,
		userID,
		currentSessionID,
		*user.PasswordHash,
		hashStr,
		time.Now(),
	); err != nil {
		if errors.Is(err, repository.ErrPasswordStateChanged) {
			return nil, ErrInvalidCurrentPassword
		}

		return nil, fmt.Errorf("failed to update password: %w", err)
	}

	user.PasswordHash = &hashStr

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
	if err != nil && !errors.Is(err, repository.ErrProfileNotFound) {
		return fmt.Errorf("failed to preload profile for account deletion: %w", err)
	}

	if errors.Is(err, repository.ErrProfileNotFound) {
		slog.WarnContext(ctx, "failed to get profile for deletion email", "user_id", userID, "error", err)
	}

	name := "User"
	if profile != nil {
		name = profile.Name
	}

	files, err := s.fileService.AllUserFiles(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to preload user files: %w", err)
	}

	// Delete authoritative database state before external side effects.
	err = s.userRepository.Delete(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to delete user: %w", err)
	}

	err = s.fileService.DeleteFilesFromStorage(ctx, files)
	if err != nil {
		slog.WarnContext(ctx, "failed to delete user files from storage", "user_id", userID, "error", err)
	}

	err = s.emailService.SendAccountDeletedEmail(ctx, user.Email, name)
	if err != nil {
		slog.WarnContext(ctx, "failed to send account deleted email", "user_id", userID, "email", user.Email, "error", err)
	}

	return nil
}
