//nolint:paralleltest,wsl_v5 // Migration-backed transaction tests serialize goose and group state assertions.
package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestEmailAuthChallengeSignInProvisioningAndReplay(t *testing.T) {
	database := newRepositoryTestDB(t)
	challengeRepo := store.NewEmailAuthChallengeRepository(database)
	authRepo := store.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())

	challenge := newEmailAuthChallenge("challenge-new", "new@example.com", nil, nil, model.EmailAuthChallengePurposeSignIn, now)
	if err := challengeRepo.Create(context.Background(), challenge); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	user, provision, session := newEmailAuthProvisioning("new-user", now)
	authenticated, err := authRepo.CompleteEmailSignIn(
		context.Background(), challenge.ID, challenge.BrowserSecretHash, challenge.CodeHash,
		5, user, session, now, provision,
	)
	if err != nil {
		t.Fatalf("CompleteEmailSignIn() error = %v", err)
	}
	if provision.runs != 1 {
		t.Fatalf("provisioning hook runs = %d, want 1 for a new account", provision.runs)
	}
	if authenticated.ID != user.ID || authenticated.Email != challenge.Email || session.UserID != user.ID {
		t.Fatalf("authenticated/session = %#v/%#v, want provisioned user", authenticated, session)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE email = $1`, challenge.Email); got != 1 {
		t.Fatalf("provisioned user count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE id = $1 AND user_id = $2`, session.ID, user.ID); got != 1 {
		t.Fatalf("created session count = %d, want 1", got)
	}

	_, err = authRepo.CompleteEmailSignIn(
		context.Background(), challenge.ID, challenge.BrowserSecretHash, challenge.CodeHash,
		5, user, session, now, provision,
	)
	if !errors.Is(err, store.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("replay error = %v, want ErrEmailAuthChallengeNotFound", err)
	}
}

func TestEmailAuthChallengePostgresCompatibility(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	challengeRepo := store.NewEmailAuthChallengeRepository(database)
	authRepo := store.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	challenge := newEmailAuthChallenge("challenge-postgres", "postgres@example.com", nil, nil, model.EmailAuthChallengePurposeSignIn, now)
	if err := challengeRepo.Create(context.Background(), challenge); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	user, provision, session := newEmailAuthProvisioning("postgres-user", now)
	if _, err := authRepo.CompleteEmailSignIn(context.Background(), challenge.ID, challenge.BrowserSecretHash, "wrong-code", 5, user, session, now, provision); !errors.Is(err, store.ErrEmailAuthCodeInvalid) {
		t.Fatalf("wrong-code error = %v, want ErrEmailAuthCodeInvalid", err)
	}
	if _, err := authRepo.CompleteEmailSignIn(context.Background(), challenge.ID, challenge.BrowserSecretHash, challenge.CodeHash, 5, user, session, now, provision); err != nil {
		t.Fatalf("CompleteEmailSignIn() error = %v", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, user.ID); got != 1 {
		t.Fatalf("postgres session count = %d, want 1", got)
	}
}

func TestEmailAuthChallengeWrongCodeExhaustionAndBrowserBinding(t *testing.T) {
	database := newRepositoryTestDB(t)
	challengeRepo := store.NewEmailAuthChallengeRepository(database)
	authRepo := store.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())

	challenge := newEmailAuthChallenge("challenge-attempts", "attempts@example.com", nil, nil, model.EmailAuthChallengePurposeSignIn, now)
	if err := challengeRepo.Create(context.Background(), challenge); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	user, provision, session := newEmailAuthProvisioning("attempt-user", now)

	if _, err := authRepo.CompleteEmailSignIn(context.Background(), challenge.ID, "wrong-browser", challenge.CodeHash, 5, user, session, now, provision); !errors.Is(err, store.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("wrong browser error = %v, want terminal challenge error", err)
	}
	if failed := emailChallengeFailedAttempts(t, database, challenge.ID); failed != 0 {
		t.Fatalf("wrong-browser failed attempts = %d, want 0", failed)
	}

	for attempt := 1; attempt <= 5; attempt++ {
		_, err := authRepo.CompleteEmailSignIn(context.Background(), challenge.ID, challenge.BrowserSecretHash, "wrong-code", 5, user, session, now, provision)
		if attempt < 5 && !errors.Is(err, store.ErrEmailAuthCodeInvalid) {
			t.Fatalf("wrong code attempt %d error = %v, want retryable code error", attempt, err)
		}
		if attempt == 5 && !errors.Is(err, store.ErrEmailAuthChallengeNotFound) {
			t.Fatalf("exhausting attempt error = %v, want terminal challenge error", err)
		}
	}
	if failed := emailChallengeFailedAttempts(t, database, challenge.ID); failed != 5 {
		t.Fatalf("failed attempts = %d, want 5", failed)
	}
	if _, err := authRepo.CompleteEmailSignIn(context.Background(), challenge.ID, challenge.BrowserSecretHash, challenge.CodeHash, 5, user, session, now, provision); !errors.Is(err, store.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("correct code after exhaustion error = %v, want terminal challenge error", err)
	}

	expired := newEmailAuthChallenge("challenge-expired", "expired@example.com", nil, nil, model.EmailAuthChallengePurposeSignIn, now)
	expired.ExpiresAt = now.Add(-time.Minute)
	if err := challengeRepo.Create(context.Background(), expired); err != nil {
		t.Fatalf("Create(expired) error = %v", err)
	}
	if _, err := authRepo.CompleteEmailSignIn(context.Background(), expired.ID, expired.BrowserSecretHash, expired.CodeHash, 5, user, session, now, provision); !errors.Is(err, store.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("expired challenge error = %v, want terminal challenge error", err)
	}
}

func TestEmailAuthChallengeResolvesCurrentEmailOwnerInsteadOfStaleUser(t *testing.T) {
	database := newRepositoryTestDB(t)
	challengeRepo := store.NewEmailAuthChallengeRepository(database)
	authRepo := store.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	staleUserID := "stale-user"
	seedUserWithEmail(t, database, staleUserID, "proof@example.com")

	challenge := newEmailAuthChallenge("challenge-stale-owner", "proof@example.com", &staleUserID, nil, model.EmailAuthChallengePurposeSignIn, now)
	if err := challengeRepo.Create(context.Background(), challenge); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	mustExec(t, database, `UPDATE users SET email = $1 WHERE id = $2`, "changed@example.com", staleUserID)

	user, provision, session := newEmailAuthProvisioning("current-proof-owner", now)
	authenticated, err := authRepo.CompleteEmailSignIn(context.Background(), challenge.ID, challenge.BrowserSecretHash, challenge.CodeHash, 5, user, session, now, provision)
	if err != nil {
		t.Fatalf("CompleteEmailSignIn() error = %v", err)
	}
	if authenticated.ID != user.ID || authenticated.Email != challenge.Email {
		t.Fatalf("authenticated user = %#v, want newly resolved proof owner", authenticated)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND email = $2`, staleUserID, "changed@example.com"); got != 1 {
		t.Fatalf("stale user changed-email count = %d, want 1", got)
	}
}

func TestEmailAuthChallengeCreationHandlesChangedOwnerByPurpose(t *testing.T) {
	database := newRepositoryTestDB(t)
	challengeRepo := store.NewEmailAuthChallengeRepository(database)
	now := timestamp.From(repositoryTestNow())
	userID, sessionID := "changed-owner", "changed-owner-session"
	seedUserWithEmail(t, database, userID, "new@example.com")
	seedSession(t, database, sessionID, userID, "changed-owner-session-hash")

	signIn := newEmailAuthChallenge("changed-owner-sign-in", "old@example.com", &userID, nil, model.EmailAuthChallengePurposeSignIn, now)
	if err := challengeRepo.Create(context.Background(), signIn); !errors.Is(err, store.ErrEmailAuthChallengeOwnerChanged) {
		t.Fatalf("Create(sign-in) error = %v, want ErrEmailAuthChallengeOwnerChanged", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, signIn.ID); got != 0 {
		t.Fatalf("stale sign-in challenge count = %d, want 0", got)
	}

	recent := newEmailAuthChallenge("changed-owner-recent", "old@example.com", &userID, &sessionID, model.EmailAuthChallengePurposeRecentAuth, now)
	recent.BrowserSecretHash = "changed-owner-recent-browser"
	if err := challengeRepo.Create(context.Background(), recent); err != nil {
		t.Fatalf("Create(recent) error = %v", err)
	}
	if recent.Email != "new@example.com" {
		t.Fatalf("recent challenge email = %q, want current owner email", recent.Email)
	}
}

func TestEmailAuthChallengeCompletionRollsBackConsumptionAndProvisioningOnSessionFailure(t *testing.T) {
	database := newRepositoryTestDB(t)
	challengeRepo := store.NewEmailAuthChallengeRepository(database)
	authRepo := store.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUser(t, database, "session-owner")
	seedSession(t, database, "duplicate-session", "session-owner", "existing-session-hash")

	challenge := newEmailAuthChallenge("challenge-rollback", "rollback@example.com", nil, nil, model.EmailAuthChallengePurposeSignIn, now)
	if err := challengeRepo.Create(context.Background(), challenge); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	user, provision, session := newEmailAuthProvisioning("rollback-user", now)
	session.ID = "duplicate-session"
	if _, err := authRepo.CompleteEmailSignIn(context.Background(), challenge.ID, challenge.BrowserSecretHash, challenge.CodeHash, 5, user, session, now, provision); err == nil {
		t.Fatal("CompleteEmailSignIn() error = nil, want session insertion failure")
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, challenge.ID); got != 1 {
		t.Fatalf("challenge count after rollback = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, user.ID); got != 0 {
		t.Fatalf("provisioned user count after rollback = %d, want 0", got)
	}
}

func TestEmailAuthChallengesAreIndependentAndConcurrentVerificationWinsOnce(t *testing.T) {
	database := newRepositoryTestDB(t)
	challengeRepo := store.NewEmailAuthChallengeRepository(database)
	authRepo := store.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())

	first := newEmailAuthChallenge("challenge-first", "shared@example.com", nil, nil, model.EmailAuthChallengePurposeSignIn, now)
	second := newEmailAuthChallenge("challenge-second", "shared@example.com", nil, nil, model.EmailAuthChallengePurposeSignIn, now)
	second.BrowserSecretHash = "browser-hash-second"
	second.CodeHash = "code-hash-second"
	for _, challenge := range []*model.EmailAuthChallenge{first, second} {
		if err := challengeRepo.Create(context.Background(), challenge); err != nil {
			t.Fatalf("Create(%s) error = %v", challenge.ID, err)
		}
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE email = $1`, first.Email); got != 2 {
		t.Fatalf("independent challenge count = %d, want 2", got)
	}

	var wait sync.WaitGroup
	results := make(chan error, 2)
	for index := range 2 {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			user, provision, session := newEmailAuthProvisioning("race-user-"+[]string{"a", "b"}[index], now)
			_, err := authRepo.CompleteEmailSignIn(context.Background(), first.ID, first.BrowserSecretHash, first.CodeHash, 5, user, session, now, provision)
			results <- err
		}(index)
	}
	wait.Wait()
	close(results)

	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else if !errors.Is(err, store.ErrEmailAuthChallengeNotFound) {
			t.Fatalf("concurrent verification error = %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent successes = %d, want 1", successes)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, second.ID); got != 1 {
		t.Fatalf("other browser challenge count = %d, want 1", got)
	}
	var firstOwnerID string
	if err := database.GetContext(context.Background(), &firstOwnerID, `SELECT id FROM users WHERE email = $1`, first.Email); err != nil {
		t.Fatalf("load first verified owner: %v", err)
	}
	otherUser, otherProvision, otherSession := newEmailAuthProvisioning("other-candidate", now)
	secondAuthenticated, err := authRepo.CompleteEmailSignIn(context.Background(), second.ID, second.BrowserSecretHash, second.CodeHash, 5, otherUser, otherSession, now, otherProvision)
	if err != nil {
		t.Fatalf("verify independent challenge error = %v", err)
	}
	if secondAuthenticated.ID != firstOwnerID || mustCount(t, database, `SELECT COUNT(*) FROM users WHERE email = $1`, first.Email) != 1 {
		t.Fatalf("second authenticated owner = %q, want existing owner %q without duplicate", secondAuthenticated.ID, firstOwnerID)
	}
	if otherProvision.runs != 0 {
		t.Fatalf("provisioning hook runs for an existing owner = %d, want 0", otherProvision.runs)
	}
}

func TestRecentEmailAuthRequiresInitiatingUserAndSession(t *testing.T) {
	database := newRepositoryTestDB(t)
	challengeRepo := store.NewEmailAuthChallengeRepository(database)
	authRepo := store.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	userID, sessionID := "recent-user", "recent-session"
	seedUser(t, database, userID)
	seedSession(t, database, sessionID, userID, "recent-session-hash")
	seedSession(t, database, "other-session", userID, "other-session-hash")

	challenge := newEmailAuthChallenge("challenge-recent", "recent-user@example.com", &userID, &sessionID, model.EmailAuthChallengePurposeRecentAuth, now)
	if err := challengeRepo.Create(context.Background(), challenge); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := authRepo.CompleteRecentEmailAuth(context.Background(), challenge.ID, challenge.BrowserSecretHash, challenge.CodeHash, userID, "other-session", 5, now); !errors.Is(err, store.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("wrong session error = %v, want terminal challenge error", err)
	}
	verifiedAt := now.Add(time.Minute)
	if _, err := authRepo.CompleteRecentEmailAuth(context.Background(), challenge.ID, challenge.BrowserSecretHash, challenge.CodeHash, userID, sessionID, 5, verifiedAt); err != nil {
		t.Fatalf("CompleteRecentEmailAuth() error = %v", err)
	}
	var refreshed timestamp.Time
	if err := database.GetContext(context.Background(), &refreshed, `SELECT recent_auth_verified_at FROM sessions WHERE id = $1`, sessionID); err != nil {
		t.Fatalf("load refreshed session: %v", err)
	}
	if !refreshed.Equal(verifiedAt.Time) {
		t.Fatalf("recent auth timestamp = %s, want %s", refreshed, verifiedAt)
	}
}

func newEmailAuthChallenge(id, email string, userID, sessionID *string, purpose model.EmailAuthChallengePurpose, now timestamp.Time) *model.EmailAuthChallenge {
	return &model.EmailAuthChallenge{
		ID:                id,
		UserID:            userID,
		SessionID:         sessionID,
		Email:             email,
		Purpose:           purpose,
		BrowserSecretHash: "browser-hash-" + id,
		CodeHash:          "code-hash-" + id,
		ExpiresAt:         now.Add(10 * time.Minute),
		CreatedAt:         now,
	}
}

// recordingHook stands in for the product hooks the application supplies:
// it counts its runs inside identity transactions and returns err.
type recordingHook struct {
	runs int
	err  error
}

func (h *recordingHook) RunInTx(context.Context, *sqlx.Tx) error {
	h.runs++

	return h.err
}

func newEmailAuthProvisioning(id string, now timestamp.Time) (*model.User, *recordingHook, *model.Session) {
	user := &model.User{ID: id, CreatedAt: now}
	session := &model.Session{
		ID: "session-" + id, TokenHash: "session-hash-" + id,
		ExpiresAt: now.Add(time.Hour), CreatedAt: now, LastSeenAt: now,
		RecentAuthVerifiedAt: now,
	}

	return user, &recordingHook{}, session
}

func emailChallengeFailedAttempts(t *testing.T, database repositoryGetter, challengeID string) int {
	t.Helper()

	var failed int
	if err := database.GetContext(context.Background(), &failed, `SELECT failed_attempts FROM email_auth_challenges WHERE id = $1`, challengeID); err != nil {
		t.Fatalf("load failed attempts: %v", err)
	}

	return failed
}
