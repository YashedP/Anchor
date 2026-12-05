//nolint:paralleltest,wsl_v5 // Migration-backed tests favor compact setup/action/assertion flows.
package repository_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	emailChangeTestNewEmail = "new@example.com"
	passwordResetTestUserID = "reset-user"
	onboardingTestName      = "Ada"
)

func TestAuthRepositoryCompleteOnboarding(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	seedUserWithEmail(t, database, "onboarding-user", "onboarding@example.com")
	mustExec(t, database, `UPDATE users SET onboarded_at = NULL WHERE id = $1`, "onboarding-user")
	now := timestamp.From(repositoryTestNow())
	mustExec(t, database, `INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES ($1, $2, '', $3, $3)`, "onboarding-profile", "onboarding-user", now)

	email, err := repo.CompleteOnboarding(context.Background(), "onboarding-user", onboardingTestName, now)
	if err != nil {
		t.Fatalf("CompleteOnboarding() error = %v", err)
	}
	if email != "onboarding@example.com" {
		t.Fatalf("CompleteOnboarding() email = %q", email)
	}

	var name string
	if err := database.GetContext(context.Background(), &name, `SELECT name FROM profiles WHERE user_id = $1`, "onboarding-user"); err != nil {
		t.Fatalf("load onboarding profile: %v", err)
	}
	if name != onboardingTestName {
		t.Fatalf("onboarding profile name = %q, want Ada", name)
	}
}

func TestAuthRepositoryPasswordResetChallengeLifecycle(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUserWithEmail(t, database, passwordResetTestUserID, "reset@example.com")

	oldChallenge := passwordResetChallenge("old-reset", "reset@example.com", "old-browser", "old-code", now)
	if err := repo.CreatePasswordResetChallenge(context.Background(), oldChallenge.Email, oldChallenge); err != nil {
		t.Fatalf("CreatePasswordResetChallenge(old) error = %v", err)
	}
	oldGrant := seedAuthGrant(t, database, "old-reset-grant", passwordResetTestUserID, "old-grant-hash")

	challenge := passwordResetChallenge("new-reset", "reset@example.com", "browser-hash", "code-hash", now)
	if err := repo.CreatePasswordResetChallenge(context.Background(), challenge.Email, challenge); err != nil {
		t.Fatalf("CreatePasswordResetChallenge() error = %v", err)
	}
	if challenge.UserID == nil || *challenge.UserID != passwordResetTestUserID {
		t.Fatalf("challenge user = %v, want reset-user", challenge.UserID)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE user_id = $1 AND purpose = $2`, passwordResetTestUserID, model.EmailAuthChallengePurposePasswordReset); got != 1 {
		t.Fatalf("active reset challenge count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, oldGrant.ID); got != 0 {
		t.Fatalf("old reset grant count = %d, want 0", got)
	}

	grant := &model.AuthGrant{
		ID:        "verified-reset-grant",
		Type:      model.AuthGrantTypePasswordReset,
		TokenHash: "verified-grant-hash",
		ExpiresAt: now.Add(time.Hour),
		CreatedAt: now,
	}
	if err := repo.CompletePasswordResetChallenge(context.Background(), challenge.ID, "browser-hash", "wrong-code", 5, grant, now); !errors.Is(err, repository.ErrEmailAuthCodeInvalid) {
		t.Fatalf("wrong code error = %v, want ErrEmailAuthCodeInvalid", err)
	}
	if failed := emailChallengeFailedAttempts(t, database, challenge.ID); failed != 1 {
		t.Fatalf("failed attempts = %d, want 1", failed)
	}
	if err := repo.CompletePasswordResetChallenge(context.Background(), challenge.ID, "wrong-browser", "code-hash", 5, grant, now); !errors.Is(err, repository.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("wrong browser error = %v, want ErrEmailAuthChallengeNotFound", err)
	}
	if err := repo.CompletePasswordResetChallenge(context.Background(), challenge.ID, "browser-hash", "code-hash", 5, grant, now); err != nil {
		t.Fatalf("CompletePasswordResetChallenge() error = %v", err)
	}
	if grant.UserID != passwordResetTestUserID || mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, challenge.ID) != 0 {
		t.Fatalf("grant/challenge state = %#v, want consumed challenge for reset-user", grant)
	}
	if err := repo.CompletePasswordResetChallenge(context.Background(), challenge.ID, "browser-hash", "code-hash", 5, grant, now); !errors.Is(err, repository.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("replay error = %v, want ErrEmailAuthChallengeNotFound", err)
	}

	seedSession(t, database, "old-reset-session", passwordResetTestUserID, "old-reset-session-hash")
	newSession := &model.Session{
		ID:         "new-reset-session",
		TokenHash:  strings.Repeat("a", 64),
		ExpiresAt:  now.Add(24 * time.Hour),
		CreatedAt:  now,
		LastSeenAt: now,
	}
	userID, err := repo.CompletePasswordReset(context.Background(), grant.TokenHash, "new-password-hash", newSession, now)
	if err != nil {
		t.Fatalf("CompletePasswordReset() error = %v", err)
	}
	if userID != passwordResetTestUserID || newSession.UserID != passwordResetTestUserID {
		t.Fatalf("reset user/session = %q/%q", userID, newSession.UserID)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, passwordResetTestUserID); got != 1 {
		t.Fatalf("reset-user session count = %d, want 1", got)
	}
}

func TestAuthRepositoryPasswordResetChallengeRejectsStaleAndPasswordlessEmail(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUserWithEmail(t, database, "passwordless", "passwordless@example.com")
	mustExec(t, database, `UPDATE users SET password_hash = NULL WHERE id = $1`, "passwordless")

	challenge := passwordResetChallenge("passwordless-reset", "passwordless@example.com", "browser", "code", now)
	if err := repo.CreatePasswordResetChallenge(context.Background(), challenge.Email, challenge); !errors.Is(err, repository.ErrPasswordNotSet) {
		t.Fatalf("passwordless reset error = %v, want ErrPasswordNotSet", err)
	}
	if err := repo.CreatePasswordResetChallenge(context.Background(), "missing@example.com", challenge); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("missing reset error = %v, want ErrUserNotFound", err)
	}
}

func TestAuthRepositoryEmailChangeChallengeInvalidatesOldAddressRecovery(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	challengeRepo := repository.NewEmailAuthChallengeRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUserWithEmail(t, database, "email-owner", "old@example.com")
	seedSession(t, database, "email-session", "email-owner", "email-session-hash")
	seedSession(t, database, "email-other-session", "email-owner", "email-other-session-hash")

	resetChallenge := passwordResetChallenge("stale-reset", "old@example.com", "reset-browser", "reset-code", now)
	if err := repo.CreatePasswordResetChallenge(context.Background(), resetChallenge.Email, resetChallenge); err != nil {
		t.Fatalf("create stale reset challenge: %v", err)
	}
	staleGrant := seedAuthGrant(t, database, "stale-reset-grant", "email-owner", "stale-reset-grant-hash")
	userID, sessionID := "email-owner", "email-session"
	signInChallenge := newEmailAuthChallenge("stale-sign-in", "old@example.com", &userID, nil, model.EmailAuthChallengePurposeSignIn, now)
	recentChallenge := newEmailAuthChallenge("stale-recent", "old@example.com", &userID, &sessionID, model.EmailAuthChallengePurposeRecentAuth, now)
	recentChallenge.BrowserSecretHash = "stale-recent-browser"
	recentChallenge.CodeHash = "stale-recent-code"
	for _, challenge := range []*model.EmailAuthChallenge{signInChallenge, recentChallenge} {
		if err := challengeRepo.Create(context.Background(), challenge); err != nil {
			t.Fatalf("create stale %s challenge: %v", challenge.Purpose, err)
		}
	}

	emailChallenge := &model.EmailAuthChallenge{
		ID:                "email-change",
		Email:             emailChangeTestNewEmail,
		Purpose:           model.EmailAuthChallengePurposeEmailChange,
		BrowserSecretHash: "email-browser",
		CodeHash:          "email-code",
		ExpiresAt:         now.Add(time.Hour),
		CreatedAt:         now,
	}
	request, err := repo.RequestEmailChange(context.Background(), "email-owner", "email-session", emailChallenge)
	if err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}
	if request.OldEmail != "old@example.com" || emailChallenge.SessionID == nil || *emailChallenge.SessionID != "email-session" {
		t.Fatalf("email change request/challenge = %#v/%#v", request, emailChallenge)
	}

	if _, err := repo.CompleteEmailChange(context.Background(), emailChallenge.ID, "email-browser", "email-code", "email-owner", "wrong-session", 5, now); !errors.Is(err, repository.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("wrong session error = %v, want ErrEmailAuthChallengeNotFound", err)
	}
	if _, err := repo.CompleteEmailChange(context.Background(), emailChallenge.ID, "email-browser", "wrong-code", "email-owner", "email-session", 5, now); !errors.Is(err, repository.ErrEmailAuthCodeInvalid) {
		t.Fatalf("wrong code error = %v, want ErrEmailAuthCodeInvalid", err)
	}

	user, err := repo.CompleteEmailChange(context.Background(), emailChallenge.ID, "email-browser", "email-code", "email-owner", "email-session", 5, now)
	if err != nil {
		t.Fatalf("CompleteEmailChange() error = %v", err)
	}
	if user.Email != emailChangeTestNewEmail || user.PendingEmail != nil {
		t.Fatalf("completed email user = %#v", user)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, resetChallenge.ID); got != 0 {
		t.Fatalf("old-address reset challenge count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, staleGrant.ID); got != 0 {
		t.Fatalf("old-address reset grant count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE user_id = $1`, "email-owner"); got != 0 {
		t.Fatalf("old-address user-bound challenge count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, "email-owner"); got != 2 {
		t.Fatalf("preserved session count = %d, want 2", got)
	}

	grant := &model.AuthGrant{ //nolint:gosec // Test-only opaque grant fixture.
		ID:        "replayed-reset-grant",
		Type:      model.AuthGrantTypePasswordReset,
		TokenHash: "replayed-reset-grant-hash",
		ExpiresAt: now.Add(time.Hour),
		CreatedAt: now,
	}
	if err := repo.CompletePasswordResetChallenge(context.Background(), resetChallenge.ID, resetChallenge.BrowserSecretHash, resetChallenge.CodeHash, 5, grant, now); !errors.Is(err, repository.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("stale password reset challenge error = %v, want ErrEmailAuthChallengeNotFound", err)
	}
	if err := repo.CompleteRecentEmailAuth(context.Background(), recentChallenge.ID, recentChallenge.BrowserSecretHash, recentChallenge.CodeHash, userID, sessionID, 5, now); !errors.Is(err, repository.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("stale recent-auth challenge error = %v, want ErrEmailAuthChallengeNotFound", err)
	}
	provisionedUser, profile, subscription, signInSession := newEmailAuthProvisioning("stale-sign-in-user", now)
	if _, err := repo.CompleteEmailSignIn(context.Background(), signInChallenge.ID, signInChallenge.BrowserSecretHash, signInChallenge.CodeHash, 5, provisionedUser, profile, subscription, signInSession, now); !errors.Is(err, repository.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("stale sign-in challenge error = %v, want ErrEmailAuthChallengeNotFound", err)
	}
}

func TestAuthRepositoryEmailChangeWinsAgainstOldCredentialConsumersPostgres(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	primePostgresConnectionPool(t, database, 7)
	authRepo := repository.NewAuthRepository(database)
	challengeRepo := repository.NewEmailAuthChallengeRepository(database)
	now := timestamp.From(repositoryTestNow())
	userID, sessionID := "credential-race-user", "credential-race-session"

	seedUserWithEmail(t, database, userID, "old@example.com")
	seedSession(t, database, sessionID, userID, "credential-race-session-hash")

	resetChallenge := passwordResetChallenge("credential-race-reset", "old@example.com", "reset-browser", "reset-code", now)
	if err := authRepo.CreatePasswordResetChallenge(context.Background(), resetChallenge.Email, resetChallenge); err != nil {
		t.Fatalf("CreatePasswordResetChallenge() error = %v", err)
	}
	resetGrant := seedAuthGrant(t, database, "credential-race-reset-grant", userID, "credential-race-reset-grant-hash")
	recentChallenge := newEmailAuthChallenge("credential-race-recent", "old@example.com", &userID, &sessionID, model.EmailAuthChallengePurposeRecentAuth, now)
	recentChallenge.BrowserSecretHash = "credential-race-recent-browser"
	recentChallenge.CodeHash = "credential-race-recent-code"
	if err := challengeRepo.Create(context.Background(), recentChallenge); err != nil {
		t.Fatalf("Create(recent challenge) error = %v", err)
	}

	emailChangeChallenge := &model.EmailAuthChallenge{ //nolint:gosec // Test-only opaque challenge fixture.
		ID:                "credential-race-email-change",
		Email:             emailChangeTestNewEmail,
		Purpose:           model.EmailAuthChallengePurposeEmailChange,
		BrowserSecretHash: "credential-race-email-browser",
		CodeHash:          "credential-race-email-code",
		ExpiresAt:         now.Add(time.Hour),
		CreatedAt:         now,
	}
	if _, err := authRepo.RequestEmailChange(context.Background(), userID, sessionID, emailChangeChallenge); err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	locker, err := database.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatalf("begin credential lock transaction: %v", err)
	}
	defer func() { _ = locker.Rollback() }()
	if _, err := locker.ExecContext(ctx, `SELECT id FROM email_auth_challenges WHERE id = $1 FOR UPDATE`, resetChallenge.ID); err != nil {
		t.Fatalf("lock reset challenge: %v", err)
	}
	if _, err := locker.ExecContext(ctx, `SELECT id FROM auth_grants WHERE id = $1 FOR UPDATE`, resetGrant.ID); err != nil {
		t.Fatalf("lock reset grant: %v", err)
	}

	emailChangeResult := make(chan error, 1)
	go func() {
		_, completionErr := authRepo.CompleteEmailChange(
			ctx,
			emailChangeChallenge.ID,
			emailChangeChallenge.BrowserSecretHash,
			emailChangeChallenge.CodeHash,
			userID,
			sessionID,
			5,
			now,
		)
		emailChangeResult <- completionErr
	}()

	probe, err := database.Connx(ctx)
	if err != nil {
		t.Fatalf("open user-lock probe: %v", err)
	}
	if _, err := probe.ExecContext(ctx, `SET lock_timeout = '100ms'`); err != nil {
		_ = probe.Close()
		t.Fatalf("set user-lock probe timeout: %v", err)
	}
	lockObserved := false
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		_, updateErr := probe.ExecContext(ctx, `UPDATE users SET id = id WHERE id = $1`, userID)
		if isPostgresLockTimeout(updateErr) {
			lockObserved = true

			break
		}
		if updateErr != nil {
			_ = probe.Close()
			t.Fatalf("probe email change user lock: %v", updateErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = probe.Close()
	if !lockObserved {
		t.Fatal("email change did not acquire the user lock before credential invalidation")
	}

	resetChallengeResult := make(chan error, 1)
	go func() {
		grant := &model.AuthGrant{ //nolint:gosec // Test-only opaque grant fixture.
			ID:        "credential-race-new-grant",
			Type:      model.AuthGrantTypePasswordReset,
			TokenHash: "credential-race-new-grant-hash",
			ExpiresAt: now.Add(time.Hour),
			CreatedAt: now,
		}
		resetChallengeResult <- authRepo.CompletePasswordResetChallenge(
			ctx,
			resetChallenge.ID,
			resetChallenge.BrowserSecretHash,
			resetChallenge.CodeHash,
			5,
			grant,
			now,
		)
	}()
	resetGrantResult := make(chan error, 1)
	go func() {
		session := &model.Session{
			ID:         "credential-race-reset-session",
			TokenHash:  strings.Repeat("f", 64),
			ExpiresAt:  now.Add(time.Hour),
			CreatedAt:  now,
			LastSeenAt: now,
		}
		_, resetErr := authRepo.CompletePasswordReset(ctx, resetGrant.TokenHash, "credential-race-password-hash", session, now)
		resetGrantResult <- resetErr
	}()
	recentResult := make(chan error, 1)
	go func() {
		recentResult <- authRepo.CompleteRecentEmailAuth(
			ctx,
			recentChallenge.ID,
			recentChallenge.BrowserSecretHash,
			recentChallenge.CodeHash,
			userID,
			sessionID,
			5,
			now,
		)
	}()

	if err := locker.Rollback(); err != nil {
		t.Fatalf("release credential locks: %v", err)
	}
	if err := <-emailChangeResult; err != nil {
		t.Fatalf("CompleteEmailChange() error = %v", err)
	}
	if err := <-resetChallengeResult; !errors.Is(err, repository.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("racing reset challenge error = %v, want ErrEmailAuthChallengeNotFound", err)
	}
	if err := <-resetGrantResult; !errors.Is(err, repository.ErrAuthGrantNotFound) {
		t.Fatalf("racing reset grant error = %v, want ErrAuthGrantNotFound", err)
	}
	if err := <-recentResult; !errors.Is(err, repository.ErrEmailAuthChallengeNotFound) {
		t.Fatalf("racing recent challenge error = %v, want ErrEmailAuthChallengeNotFound", err)
	}
}

func isPostgresLockTimeout(err error) bool {
	var pgErr *pgconn.PgError

	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

func TestAuthRepositoryEmailChangeConflictRollsBackChallengeConsumption(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUserWithEmail(t, database, "email-owner", "old@example.com")
	seedSession(t, database, "email-session", "email-owner", "email-session-hash")

	challenge := &model.EmailAuthChallenge{
		ID:                "conflicting-email-change",
		Email:             emailChangeTestNewEmail,
		Purpose:           model.EmailAuthChallengePurposeEmailChange,
		BrowserSecretHash: "email-browser",
		CodeHash:          "email-code",
		ExpiresAt:         now.Add(time.Hour),
		CreatedAt:         now,
	}
	if _, err := repo.RequestEmailChange(context.Background(), "email-owner", "email-session", challenge); err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}
	seedUserWithEmail(t, database, "new-owner", emailChangeTestNewEmail)

	if _, err := repo.CompleteEmailChange(context.Background(), challenge.ID, "email-browser", "email-code", "email-owner", "email-session", 5, now); !errors.Is(err, repository.ErrDuplicateEmail) {
		t.Fatalf("conflicting completion error = %v, want ErrDuplicateEmail", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, challenge.ID); got != 1 {
		t.Fatalf("rolled-back challenge count = %d, want 1", got)
	}

	var user model.User
	if err := database.GetContext(context.Background(), &user, `SELECT id, email, password_hash, pending_email, onboarded_at, created_at FROM users WHERE id = $1`, "email-owner"); err != nil {
		t.Fatalf("load rolled-back user: %v", err)
	}
	if user.Email != "old@example.com" || user.PendingEmail == nil || *user.PendingEmail != emailChangeTestNewEmail {
		t.Fatalf("rolled-back email state = %#v", user)
	}
}

func TestAuthRepositoryEmailChangePendingMismatchRollsBackChallengeConsumption(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUserWithEmail(t, database, "email-owner", "old@example.com")
	seedSession(t, database, "email-session", "email-owner", "email-session-hash")

	challenge := &model.EmailAuthChallenge{
		ID:                "mismatched-email-change",
		Email:             emailChangeTestNewEmail,
		Purpose:           model.EmailAuthChallengePurposeEmailChange,
		BrowserSecretHash: "email-browser",
		CodeHash:          "email-code",
		ExpiresAt:         now.Add(time.Hour),
		CreatedAt:         now,
	}
	if _, err := repo.RequestEmailChange(context.Background(), "email-owner", "email-session", challenge); err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}
	mustExec(t, database, `UPDATE users SET pending_email = $1 WHERE id = $2`, "different@example.com", "email-owner")

	if _, err := repo.CompleteEmailChange(context.Background(), challenge.ID, "email-browser", "email-code", "email-owner", "email-session", 5, now); !errors.Is(err, repository.ErrPendingEmailMismatch) {
		t.Fatalf("mismatched completion error = %v, want ErrPendingEmailMismatch", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, challenge.ID); got != 1 {
		t.Fatalf("rolled-back challenge count = %d, want 1", got)
	}
}

func TestAuthRepositoryPasswordMethodChangesInvalidateRecovery(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUserWithEmail(t, database, "password-method", "password-method@example.com")

	challenge := passwordResetChallenge("remove-reset", "password-method@example.com", "browser", "code", now)
	if err := repo.CreatePasswordResetChallenge(context.Background(), challenge.Email, challenge); err != nil {
		t.Fatalf("create password reset challenge: %v", err)
	}
	grant := seedAuthGrant(t, database, "remove-grant", "password-method", "remove-grant-hash")
	if _, err := repo.RemovePasswordIfSetAndInvalidateRecovery(context.Background(), "password-method"); err != nil {
		t.Fatalf("RemovePasswordIfSetAndInvalidateRecovery() error = %v", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE id = $1`, challenge.ID); got != 0 {
		t.Fatalf("reset challenge count after password removal = %d", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, grant.ID); got != 0 {
		t.Fatalf("reset grant count after password removal = %d", got)
	}
}

func passwordResetChallenge(id, email, browserHash, codeHash string, now timestamp.Time) *model.EmailAuthChallenge {
	return &model.EmailAuthChallenge{
		ID:                id,
		Email:             email,
		Purpose:           model.EmailAuthChallengePurposePasswordReset,
		BrowserSecretHash: browserHash,
		CodeHash:          codeHash,
		ExpiresAt:         now.Add(time.Hour),
		CreatedAt:         now,
	}
}
