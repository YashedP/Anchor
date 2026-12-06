package identity_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var errProductBlocked = errors.New("product blocked")

// recordingHook is product work that records whether identity ran it.
type recordingHook struct {
	err error
	ran bool
}

func (h *recordingHook) RunInTx(context.Context, *sqlx.Tx) error {
	h.ran = true

	return h.err
}

func TestAccountDeletionRunsProductHookInsideDeletion(t *testing.T) {
	t.Parallel()

	t.Run("deletes the user after the hook and returns its email", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		fixture.userRepo.users[identityTestUserID] = testUser(t, identityTestUserID, "user@example.com", "", false)
		hook := &recordingHook{}

		email, err := fixture.service.DeleteAccount(context.Background(), identityTestUserID, hook)
		if err != nil || email != "user@example.com" || !hook.ran || fixture.userRepo.deletedID != identityTestUserID {
			t.Fatalf("DeleteAccount() = %q, %v (hook ran %v, deleted %q), want deletion after hook", email, err, hook.ran, fixture.userRepo.deletedID)
		}
	})

	t.Run("a hook error blocks deletion and keeps its sentinel", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		fixture.userRepo.users[identityTestUserID] = testUser(t, identityTestUserID, "user@example.com", "", false)

		_, err := fixture.service.DeleteAccount(context.Background(), identityTestUserID, &recordingHook{err: errProductBlocked})
		if !errors.Is(err, errProductBlocked) || fixture.userRepo.deletedID != "" {
			t.Fatalf("DeleteAccount() error = %v, deleted %q; want blocked deletion", err, fixture.userRepo.deletedID)
		}
	})

	t.Run("a missing user is not found", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		if _, err := fixture.service.DeleteAccount(context.Background(), identityTestUserID, &recordingHook{}); !errors.Is(err, identity.ErrUserNotFound) {
			t.Fatalf("DeleteAccount() error = %v, want ErrUserNotFound", err)
		}
	})
}

func TestCompleteOnboardingRunsProductHook(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	now := timestamp.Now()
	hook := &recordingHook{}

	email, err := fixture.service.CompleteOnboarding(context.Background(), identityTestUserID, now, hook)
	if err != nil || email != identityTestOnboardingEmail || !hook.ran ||
		fixture.userRepo.completedOnboardingUserID != identityTestUserID || fixture.userRepo.completedOnboardingAt != now {
		t.Fatalf("CompleteOnboarding() = %q, %v (hook ran %v), want onboarding recorded with the hook", email, err, hook.ran)
	}

	if _, err := fixture.service.CompleteOnboarding(context.Background(), identityTestUserID, now, &recordingHook{err: errProductBlocked}); !errors.Is(err, errProductBlocked) {
		t.Fatalf("CompleteOnboarding() error = %v, want the hook error", err)
	}
}
