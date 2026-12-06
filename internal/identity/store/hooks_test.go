//nolint:paralleltest,wsl_v5 // Migration-backed transaction tests serialize goose and group state assertions.
package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var errHookVeto = errors.New("product hook veto")

// Hypothesis: a product hook that fails inside an identity transaction must
// leave no identity write behind, and its error must reach the caller intact
// so product sentinels still map at the service boundary.
func TestTxHookFailureRollsBackIdentityWrites(t *testing.T) {
	database := newRepositoryTestDB(t)
	users := store.NewUserRepository(database)
	auth := store.NewAuthRepository(database)
	ctx := context.Background()
	now := timestamp.From(repositoryTestNow())

	seedUserWithEmail(t, database, "veto-user", "veto@example.com")
	mustExec(t, database, `UPDATE users SET onboarded_at = NULL WHERE id = $1`, "veto-user")
	seedSession(t, database, "veto-session", "veto-user", "veto-session-hash")

	veto := &recordingHook{err: errHookVeto}
	if _, err := users.DeleteAccountIfAllowed(ctx, "veto-user", veto); !errors.Is(err, errHookVeto) || veto.runs != 1 {
		t.Fatalf("DeleteAccountIfAllowed() error/runs = %v/%d, want hook veto after one run", err, veto.runs)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, "veto-user"); got != 1 {
		t.Fatalf("vetoed deletion user count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, "veto-user"); got != 1 {
		t.Fatalf("vetoed deletion session count = %d, want 1", got)
	}

	veto = &recordingHook{err: errHookVeto}
	if _, err := users.CompleteOnboarding(ctx, "veto-user", now, veto); !errors.Is(err, errHookVeto) || veto.runs != 1 {
		t.Fatalf("CompleteOnboarding() error/runs = %v/%d, want hook veto after one run", err, veto.runs)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND onboarded_at IS NULL`, "veto-user"); got != 1 {
		t.Fatalf("vetoed onboarding left onboarded_at set")
	}

	veto = &recordingHook{err: errHookVeto}
	user := &model.User{ID: "veto-oauth-user", Email: "veto-oauth@example.com", CreatedAt: now}
	identity := &model.AuthIdentity{
		ID: "veto-identity", UserID: user.ID, Provider: model.OAuthProviderGoogle,
		ProviderSubject: "veto-subject", ProviderEmail: user.Email, CreatedAt: now, UpdatedAt: now,
	}
	if err := auth.ProvisionOAuthAccount(ctx, user, identity, veto); !errors.Is(err, errHookVeto) || veto.runs != 1 {
		t.Fatalf("ProvisionOAuthAccount() error/runs = %v/%d, want hook veto after one run", err, veto.runs)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, user.ID); got != 0 {
		t.Fatalf("vetoed provisioning user count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_identities WHERE id = $1`, identity.ID); got != 0 {
		t.Fatalf("vetoed provisioning identity count = %d, want 0", got)
	}

	challenge := &model.EmailAuthChallenge{
		ID: "veto-email-change", Email: "veto-new@example.com", Purpose: model.EmailAuthChallengePurposeEmailChange,
		BrowserSecretHash: "veto-browser", CodeHash: "veto-code", ExpiresAt: now, CreatedAt: now,
	}
	veto = &recordingHook{err: errHookVeto}
	if _, err := auth.RequestEmailChange(ctx, "veto-user", "veto-session", challenge, veto); !errors.Is(err, errHookVeto) || veto.runs != 1 {
		t.Fatalf("RequestEmailChange() error/runs = %v/%d, want hook veto after one run", err, veto.runs)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND pending_email IS NULL`, "veto-user"); got != 1 {
		t.Fatal("vetoed email change left a pending email")
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, challenge.ID); got != 0 {
		t.Fatalf("vetoed email change challenge count = %d, want 0", got)
	}
}

// Hypothesis: account deletion and onboarding must not run product hooks for
// an account that does not exist, and must report the identity sentinel.
func TestTxHookSkippedForMissingUser(t *testing.T) {
	database := newRepositoryTestDB(t)
	users := store.NewUserRepository(database)
	ctx := context.Background()

	hook := &recordingHook{}
	if _, err := users.DeleteAccountIfAllowed(ctx, "missing-user", hook); !errors.Is(err, store.ErrUserNotFound) || hook.runs != 0 {
		t.Fatalf("DeleteAccountIfAllowed(missing) error/runs = %v/%d, want ErrUserNotFound without hook", err, hook.runs)
	}
	if _, err := users.CompleteOnboarding(ctx, "missing-user", timestamp.From(repositoryTestNow()), hook); !errors.Is(err, store.ErrUserNotFound) || hook.runs != 0 {
		t.Fatalf("CompleteOnboarding(missing) error/runs = %v/%d, want ErrUserNotFound without hook", err, hook.runs)
	}
}

// Hypothesis: the account lock offered to product transactions must report
// whether an account matched, for direct IDs and owner subqueries alike.
func TestUserRepositoryLocksAccountForProductTransactions(t *testing.T) {
	database := newRepositoryTestDB(t)
	users := store.NewUserRepository(database)
	ctx := context.Background()
	seedUser(t, database, "lock-user")

	lock := func(name string, fn func(*sqlx.Tx) (bool, error), want bool) {
		t.Helper()

		tx, err := database.BeginTxx(ctx, nil)
		if err != nil {
			t.Fatalf("%s begin: %v", name, err)
		}
		defer func() { _ = tx.Rollback() }()

		found, err := fn(tx)
		if err != nil || found != want {
			t.Fatalf("%s = %v/%v, want %v/nil", name, found, err, want)
		}
	}

	lock("LockUser(existing)", func(tx *sqlx.Tx) (bool, error) {
		return users.LockUser(ctx, tx, "lock-user")
	}, true)
	lock("LockUser(missing)", func(tx *sqlx.Tx) (bool, error) {
		return users.LockUser(ctx, tx, "missing-user")
	}, false)
	lock("LockUserOwning(existing)", func(tx *sqlx.Tx) (bool, error) {
		return users.LockUserOwning(ctx, tx, `SELECT id FROM users WHERE email = $1`, "lock-user@example.com")
	}, true)
	lock("LockUserOwning(missing)", func(tx *sqlx.Tx) (bool, error) {
		return users.LockUserOwning(ctx, tx, `SELECT id FROM users WHERE email = $1`, "missing@example.com")
	}, false)
}
