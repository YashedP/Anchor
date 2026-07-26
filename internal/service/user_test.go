package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/service"
)

var errAccountDeletedEmailUnavailable = errors.New("account deleted email unavailable")

func TestDeleteAccountSucceedsWhenConfirmationEmailFails(t *testing.T) {
	t.Parallel()

	userRepository := newFakeUserRepo()
	userRepository.users[serviceTestUserID] = &model.User{
		ID:    serviceTestUserID,
		Email: "owner@example.com",
	}
	emailService := &fakeEmailService{err: errAccountDeletedEmailUnavailable}
	cleanup := &accountDeletionPreparerStub{}
	userService := service.NewUserService(
		newFakeAuthRepo(),
		userRepository,
		newFakeProfileRepo(),
		emailService,
		cleanup,
	)

	if err := userService.DeleteAccount(context.Background(), serviceTestUserID); err != nil {
		t.Fatalf("DeleteAccount() error = %v", err)
	}

	if cleanup.userID != serviceTestUserID {
		t.Fatalf("account cleanup user ID = %q, want %q", cleanup.userID, serviceTestUserID)
	}

	if userRepository.deletedID != serviceTestUserID {
		t.Fatalf("deleted user ID = %q, want %q", userRepository.deletedID, serviceTestUserID)
	}

	if _, exists := userRepository.users[serviceTestUserID]; exists {
		t.Fatal("deleted user remains in repository")
	}

	if len(emailService.accountDeleted) != 1 ||
		emailService.accountDeleted[0].email != "owner@example.com" {
		t.Fatalf("account-deleted email attempts = %#v, want one owner email", emailService.accountDeleted)
	}
}

type accountDeletionPreparerStub struct {
	userID string
}

func (s *accountDeletionPreparerStub) PrepareAccountDeletion(_ context.Context, userID string) error {
	s.userID = userID

	return nil
}
