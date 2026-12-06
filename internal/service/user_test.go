package service_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
)

var errAccountDeletedEmailUnavailable = errors.New("account deleted email unavailable")

// Hypothesis: a failed goodbye email turns a completed deletion into an
// error, or deletion skips Anchor's provider cleanup or the identity delete.
func TestDeleteAccountSucceedsWhenConfirmationEmailFails(t *testing.T) {
	t.Parallel()

	accounts := newFakeAccountIdentity()
	accounts.users[serviceTestUserID] = &model.User{
		ID:    serviceTestUserID,
		Email: "owner@example.com",
	}
	emailService := &fakeEmailService{err: errAccountDeletedEmailUnavailable}
	cleanup := &accountDeletionPreparerStub{}
	userService := service.NewUserService(accounts, newFakeProfileRepo(), emailService, cleanup)

	if err := userService.DeleteAccount(context.Background(), serviceTestUserID); err != nil {
		t.Fatalf("DeleteAccount() error = %v", err)
	}

	if cleanup.userID != serviceTestUserID {
		t.Fatalf("account cleanup user ID = %q, want %q", cleanup.userID, serviceTestUserID)
	}

	if accounts.deletedID != serviceTestUserID {
		t.Fatalf("deleted user ID = %q, want %q", accounts.deletedID, serviceTestUserID)
	}

	if _, exists := accounts.users[serviceTestUserID]; exists {
		t.Fatal("deleted user remains in identity")
	}

	if len(emailService.accountDeleted) != 1 ||
		emailService.accountDeleted[0].email != "owner@example.com" ||
		emailService.accountDeleted[0].name != fallbackDisplayName {
		t.Fatalf("account-deleted email attempts = %#v, want one owner email with the fallback name", emailService.accountDeleted)
	}
}

// Hypothesis: a provider cleanup failure still deletes the account, leaving
// Pushover retries running for credentials that no longer exist.
func TestDeleteAccountStopsWhenProviderCleanupFails(t *testing.T) {
	t.Parallel()

	accounts := newFakeAccountIdentity()
	accounts.users[serviceTestUserID] = &model.User{ID: serviceTestUserID, Email: "owner@example.com"}
	cleanup := &accountDeletionPreparerStub{err: errProviderCleanupFailed}
	userService := service.NewUserService(accounts, newFakeProfileRepo(), &fakeEmailService{}, cleanup)

	if err := userService.DeleteAccount(context.Background(), serviceTestUserID); !errors.Is(err, errProviderCleanupFailed) {
		t.Fatalf("DeleteAccount() error = %v, want provider cleanup failure", err)
	}

	if accounts.deletedID != "" {
		t.Fatalf("DeleteAccount() deleted %q despite failed provider cleanup", accounts.deletedID)
	}
}

var errProviderCleanupFailed = errors.New("provider cleanup failed")

type accountDeletionPreparerStub struct {
	userID string
	err    error
}

func (s *accountDeletionPreparerStub) PrepareAccountDeletion(_ context.Context, userID string) error {
	s.userID = userID

	return s.err
}

func TestUserServiceCompleteOnboarding(t *testing.T) {
	t.Parallel()

	accounts, profiles := newOnboardingFakes()
	emailService := &fakeEmailService{notificationErr: errWelcomeEmailDown}
	svc := service.NewUserService(accounts, profiles, emailService, nil)

	if err := svc.CompleteOnboarding(context.Background(), serviceTestUserID, serviceTestDisplayName); err != nil {
		t.Fatalf("CompleteOnboarding() returned best-effort email error = %v", err)
	}

	profile := profiles.profiles[serviceTestUserID]
	if profile.Name != serviceTestDisplayName || profile.RequiresOnboarding() ||
		len(emailService.welcomeEmails) != 1 ||
		emailService.welcomeEmails[0].email != serviceTestOnboardingEmail ||
		emailService.welcomeEmails[0].name != serviceTestDisplayName {
		t.Fatalf("CompleteOnboarding() emails=%#v, want updated profile and welcome email attempt", emailService.welcomeEmails)
	}
}

func TestUserServiceOnboardingLogOmitsDisplayName(t *testing.T) { //nolint:paralleltest // Temporarily replaces the process-global slog default.
	const privateDisplayName = "Private Display Name"

	var logs bytes.Buffer

	originalLogger := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(originalLogger) })

	accounts, profiles := newOnboardingFakes()
	emailService := &fakeEmailService{}

	svc := service.NewUserService(accounts, profiles, emailService, nil)
	if err := svc.CompleteOnboarding(context.Background(), serviceTestUserID, privateDisplayName); err != nil {
		t.Fatalf("CompleteOnboarding() error = %v", err)
	}

	output := logs.String()
	if !strings.Contains(output, `"msg":"onboarding completed"`) || !strings.Contains(output, `"user_id":"`+serviceTestUserID+`"`) {
		t.Fatalf("CompleteOnboarding() log = %q, want event and user_id", output)
	}

	if strings.Contains(output, privateDisplayName) || strings.Contains(output, `"name":`) {
		t.Fatalf("CompleteOnboarding() log = %q, want no display name", output)
	}

	if profiles.profiles[serviceTestUserID].Name != privateDisplayName || len(emailService.welcomeEmails) != 1 || emailService.welcomeEmails[0].name != privateDisplayName {
		t.Fatalf("CompleteOnboarding() did not preserve display name persistence and welcome email behavior")
	}
}

// Hypothesis: onboarding fails, or skips the profile update, when the
// best-effort welcome email cannot find the account.
func TestUserServiceCompleteOnboardingWithoutAccountEmail(t *testing.T) {
	t.Parallel()

	_, profiles := newOnboardingFakes()
	emailService := &fakeEmailService{}
	svc := service.NewUserService(newFakeAccountIdentity(), profiles, emailService, nil)

	if err := svc.CompleteOnboarding(context.Background(), serviceTestUserID, serviceTestDisplayName); err != nil {
		t.Fatalf("CompleteOnboarding() error = %v, want nil when only the welcome email is lost", err)
	}

	if profiles.profiles[serviceTestUserID].RequiresOnboarding() || len(emailService.welcomeEmails) != 0 {
		t.Fatalf("CompleteOnboarding() profile/emails = %#v/%#v, want onboarded and no email", profiles.profiles[serviceTestUserID], emailService.welcomeEmails)
	}

	missing := service.NewUserService(newFakeAccountIdentity(), newFakeProfileRepo(), emailService, nil)
	if err := missing.CompleteOnboarding(context.Background(), serviceTestUserID, serviceTestDisplayName); !errors.Is(err, repository.ErrProfileNotFound) {
		t.Fatalf("CompleteOnboarding(no profile) error = %v, want ErrProfileNotFound", err)
	}
}

func newOnboardingFakes() (*fakeAccountIdentity, *fakeProfileRepo) {
	accounts := newFakeAccountIdentity()
	accounts.users[serviceTestUserID] = &model.User{ID: serviceTestUserID, Email: serviceTestOnboardingEmail}

	profiles := newFakeProfileRepo()
	profiles.profiles[serviceTestUserID] = &model.Profile{ID: "onboarding-profile", UserID: serviceTestUserID}

	return accounts, profiles
}
