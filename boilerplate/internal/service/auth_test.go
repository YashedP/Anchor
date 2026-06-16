package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
)

func TestRequestEmailChangeRejectsCurrentEmail(t *testing.T) {
	t.Parallel()

	userRepo := &authUserRepositoryFake{
		userByID: &model.User{
			ID:    "user-1",
			Email: "current@example.com",
		},
	}
	authService := service.NewAuthService(
		userRepo,
		&authProfileRepositoryFake{},
		&authTokenRepositoryFake{},
		nil,
		nil,
		nil,
		&authEmailServiceFake{},
		false,
		time.Hour,
		time.Hour,
	)

	_, err := authService.RequestEmailChange(context.Background(), "user-1", "current@example.com")
	if !errors.Is(err, service.ErrEmailAlreadySet) {
		t.Fatalf("RequestEmailChange error = %v, want %v", err, service.ErrEmailAlreadySet)
	}

	if userRepo.byEmailCalls != 0 {
		t.Fatalf("ByEmail calls = %d, want 0", userRepo.byEmailCalls)
	}

	if userRepo.updateCalls != 0 {
		t.Fatalf("Update calls = %d, want 0", userRepo.updateCalls)
	}
}

func TestRequestEmailChangeRejectsExistingEmail(t *testing.T) {
	t.Parallel()

	userRepo := &authUserRepositoryFake{
		userByID: &model.User{
			ID:    "user-1",
			Email: "current@example.com",
		},
		userByEmail: &model.User{
			ID:    "user-2",
			Email: "taken@example.com",
		},
	}
	authService := service.NewAuthService(
		userRepo,
		&authProfileRepositoryFake{},
		&authTokenRepositoryFake{},
		nil,
		nil,
		nil,
		&authEmailServiceFake{},
		false,
		time.Hour,
		time.Hour,
	)

	_, err := authService.RequestEmailChange(context.Background(), "user-1", "taken@example.com")
	if !errors.Is(err, service.ErrEmailAlreadyExists) {
		t.Fatalf("RequestEmailChange error = %v, want %v", err, service.ErrEmailAlreadyExists)
	}

	if userRepo.updateCalls != 0 {
		t.Fatalf("Update calls = %d, want 0", userRepo.updateCalls)
	}
}

type authUserRepositoryFake struct {
	userByID     *model.User
	userByEmail  *model.User
	byEmailCalls int
	updateCalls  int
}

func (f *authUserRepositoryFake) Create(_ context.Context, _ *model.User) error {
	return nil
}

func (f *authUserRepositoryFake) ByID(_ context.Context, _ string) (*model.User, error) {
	if f.userByID == nil {
		return nil, repository.ErrUserNotFound
	}

	return f.userByID, nil
}

func (f *authUserRepositoryFake) ByEmail(_ context.Context, _ string) (*model.User, error) {
	f.byEmailCalls++

	if f.userByEmail == nil {
		return nil, repository.ErrUserNotFound
	}

	return f.userByEmail, nil
}

func (f *authUserRepositoryFake) Update(_ context.Context, user *model.User) error {
	f.updateCalls++
	f.userByID = user

	return nil
}

func (f *authUserRepositoryFake) Delete(_ context.Context, _ string) error {
	return nil
}

type authProfileRepositoryFake struct{}

func (f *authProfileRepositoryFake) ByUserID(_ context.Context, _ string) (*model.Profile, error) {
	return nil, repository.ErrProfileNotFound
}

func (f *authProfileRepositoryFake) Create(_ context.Context, _ *model.Profile) error {
	return nil
}

func (f *authProfileRepositoryFake) UpdateName(_ context.Context, _, _ string) error {
	return nil
}

type authTokenRepositoryFake struct{}

func (f *authTokenRepositoryFake) Create(_ context.Context, _ *model.Token) error {
	return nil
}

func (f *authTokenRepositoryFake) ConsumeToken(_ context.Context, _ string) (*model.Token, error) {
	return nil, repository.ErrTokenNotFound
}

func (f *authTokenRepositoryFake) DeleteByUserAndType(_ context.Context, _, _ string) error {
	return nil
}

type authEmailServiceFake struct{}

func (f *authEmailServiceFake) SendForgotPasswordEmail(_ context.Context, _, _, _ string) error {
	return nil
}

func (f *authEmailServiceFake) SendMagicLinkEmail(_ context.Context, _, _, _ string) error {
	return nil
}

func (f *authEmailServiceFake) SendWelcomeEmail(_ context.Context, _, _ string) error {
	return nil
}

func (f *authEmailServiceFake) SendEmailChangeVerification(_ context.Context, _, _, _ string) error {
	return nil
}

func (f *authEmailServiceFake) SendEmailChangeNotification(_ context.Context, _, _, _ string) error {
	return nil
}
