//nolint:goconst,paralleltest,wsl_v5 // Auth repository tests group transaction/state invariants intentionally.
package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestSessionRepositoryLifecycle(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	repo := repository.NewSessionRepository(database)
	now := time.Now().UTC()
	nowTs := timestamp.From(now)

	if _, err := repo.ByID(context.Background(), "missing-session"); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ByID() missing error = %v, want ErrSessionNotFound", err)
	}
	if _, err := repo.ByTokenHash(context.Background(), "missing-token"); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ByTokenHash() missing error = %v, want ErrSessionNotFound", err)
	}

	session := &model.Session{
		ID:                   "session-1",
		UserID:               "user-1",
		TokenHash:            "session-token-hash-1",
		UserAgent:            "repository-test-agent",
		IPAddress:            "203.0.113.10",
		ExpiresAt:            timestamp.From(now.Add(24 * time.Hour)),
		CreatedAt:            nowTs,
		LastSeenAt:           nowTs,
		RecentAuthVerifiedAt: nowTs,
	}
	if err := repo.Create(context.Background(), session); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	loaded, err := repo.ByTokenHash(context.Background(), session.TokenHash)
	if err != nil {
		t.Fatalf("ByTokenHash() error = %v", err)
	}
	if loaded.ID != session.ID || loaded.UserID != "user-1" {
		t.Fatalf("ByTokenHash() = %#v", loaded)
	}
	if !loaded.RecentAuthVerifiedAt.Equal(nowTs.Time) {
		t.Fatalf("RecentAuthVerifiedAt = %v, want %v", loaded.RecentAuthVerifiedAt, nowTs)
	}

	duplicate := *session
	duplicate.ID = "session-duplicate"
	if err := repo.Create(context.Background(), &duplicate); err == nil {
		t.Fatal("Create() duplicate token hash error = nil, want unique constraint error")
	}

	newLastSeen := now.Add(2 * time.Minute)
	updated, err := repo.UpdateLastSeenIfStale(context.Background(), session.ID, timestamp.From(newLastSeen), timestamp.From(now.Add(time.Minute)))
	if err != nil {
		t.Fatalf("UpdateLastSeenIfStale() error = %v", err)
	}
	if !updated {
		t.Fatal("UpdateLastSeenIfStale() updated = false, want true")
	}

	updated, err = repo.UpdateLastSeenIfStale(context.Background(), session.ID, timestamp.From(now.Add(3*time.Minute)), timestamp.From(newLastSeen.Add(-time.Second)))
	if err != nil {
		t.Fatalf("UpdateLastSeenIfStale() second error = %v", err)
	}
	if updated {
		t.Fatal("UpdateLastSeenIfStale() second updated = true, want false")
	}

	recentAuthAt := timestamp.From(now.Add(4 * time.Minute))
	if err := repo.UpdateRecentAuthVerifiedAt(context.Background(), session.ID, "wrong-user", recentAuthAt); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("UpdateRecentAuthVerifiedAt() wrong user error = %v, want ErrSessionNotFound", err)
	}
	if err := repo.UpdateRecentAuthVerifiedAt(context.Background(), session.ID, session.UserID, recentAuthAt); err != nil {
		t.Fatalf("UpdateRecentAuthVerifiedAt() error = %v", err)
	}
	refreshed, err := repo.ByID(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ByID() after recent auth refresh error = %v", err)
	}
	if !refreshed.RecentAuthVerifiedAt.Equal(recentAuthAt.Time) || !refreshed.CreatedAt.Equal(nowTs.Time) {
		t.Fatalf("refreshed session = %#v, want recent auth updated and created_at preserved", refreshed)
	}
}

func TestSessionRepositoryListActiveAndOwnerScopedDelete(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	repo := repository.NewSessionRepository(database)
	now := time.Now().UTC()
	nowTs := timestamp.From(now)

	current := &model.Session{
		ID:                   "session-current",
		UserID:               "user-1",
		TokenHash:            "session-token-hash-current",
		UserAgent:            "repository-test-agent",
		IPAddress:            "203.0.113.10",
		ExpiresAt:            timestamp.From(now.Add(24 * time.Hour)),
		CreatedAt:            nowTs,
		LastSeenAt:           nowTs,
		RecentAuthVerifiedAt: nowTs,
	}
	if err := repo.Create(context.Background(), current); err != nil {
		t.Fatalf("Create() current error = %v", err)
	}

	older := *current
	older.ID = "session-older"
	older.TokenHash = "session-token-hash-older"
	older.CreatedAt = timestamp.From(now.Add(-4 * time.Hour))
	older.LastSeenAt = timestamp.From(now.Add(-3 * time.Hour))
	older.ExpiresAt = timestamp.From(now.Add(-time.Hour))
	if err := repo.Create(context.Background(), &older); err != nil {
		t.Fatalf("Create() older error = %v", err)
	}

	otherUser := *current
	otherUser.ID = "session-other-user"
	otherUser.UserID = "user-2"
	otherUser.TokenHash = "session-token-hash-other-user"
	if err := repo.Create(context.Background(), &otherUser); err != nil {
		t.Fatalf("Create() other user error = %v", err)
	}
	listed, err := repo.ListActiveByUser(context.Background(), "user-1", timestamp.From(now))
	if err != nil {
		t.Fatalf("ListActiveByUser() error = %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("ListActiveByUser() count = %d, want 1", len(listed))
	}
	if listed[0].ID != current.ID {
		t.Fatalf("ListActiveByUser() first ID = %q, want current", listed[0].ID)
	}
	for _, session := range listed {
		if session.UserID != "user-1" {
			t.Fatalf("ListActiveByUser() returned session for user %q", session.UserID)
		}
	}

	if err := repo.DeleteByIDAndUser(context.Background(), otherUser.ID, "user-1"); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("DeleteByIDAndUser() wrong user error = %v, want ErrSessionNotFound", err)
	}
	if err := repo.DeleteByIDAndUser(context.Background(), current.ID, "user-1"); err != nil {
		t.Fatalf("DeleteByIDAndUser() current error = %v", err)
	}
	if _, err := repo.ByID(context.Background(), current.ID); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ByID() deleted session error = %v, want ErrSessionNotFound", err)
	}
	if err := repo.DeleteByIDAndUser(context.Background(), current.ID, "user-1"); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("DeleteByIDAndUser() repeated delete error = %v, want ErrSessionNotFound", err)
	}
}

func TestAuthRepositoryCompleteOnboarding(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUserWithEmail(t, database, "user-1", "onboarding@example.com")
	now := timestamp.From(repositoryTestNow())
	mustExec(
		t,
		database,
		`INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES ($1, $2, $3, $4, $5)`,
		"profile-1",
		"user-1",
		"",
		now,
		now,
	)

	repo := repository.NewAuthRepository(database)
	completeAt := timestamp.From(repositoryTestNow().Add(time.Hour))
	email, err := repo.CompleteOnboarding(context.Background(), "user-1", "Ada Lovelace", completeAt)
	if err != nil {
		t.Fatalf("CompleteOnboarding() error = %v", err)
	}
	if email != "onboarding@example.com" {
		t.Fatalf("CompleteOnboarding() email = %q, want onboarding@example.com", email)
	}

	var onboardedAt timestamp.Time
	if err := database.GetContext(context.Background(), &onboardedAt, `SELECT onboarded_at FROM users WHERE id = $1`, "user-1"); err != nil {
		t.Fatalf("load onboarded_at: %v", err)
	}
	if !onboardedAt.Equal(completeAt.Time) {
		t.Fatalf("onboarded_at = %v, want %v", onboardedAt, completeAt)
	}

	var profile struct {
		Name      string         `db:"name"`
		UpdatedAt timestamp.Time `db:"updated_at"`
	}
	if err := database.GetContext(context.Background(), &profile, `SELECT name, updated_at FROM profiles WHERE user_id = $1`, "user-1"); err != nil {
		t.Fatalf("load profile: %v", err)
	}
	if profile.Name != "Ada Lovelace" || !profile.UpdatedAt.Equal(completeAt.Time) {
		t.Fatalf("profile = %#v, want updated name and timestamp", profile)
	}

	if _, err := repo.CompleteOnboarding(context.Background(), "missing-user", "Missing", completeAt); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("CompleteOnboarding() missing user error = %v, want ErrUserNotFound", err)
	}

	seedUser(t, database, "missing-profile")
	if _, err := repo.CompleteOnboarding(context.Background(), "missing-profile", "Missing Profile", completeAt); !errors.Is(err, repository.ErrProfileNotFound) {
		t.Fatalf("CompleteOnboarding() missing profile error = %v, want ErrProfileNotFound", err)
	}

	var rolledBack sql.NullString
	if err := database.GetContext(context.Background(), &rolledBack, `SELECT onboarded_at FROM users WHERE id = $1`, "missing-profile"); err != nil {
		t.Fatalf("load rolled back onboarded_at: %v", err)
	}
	if rolledBack.Valid {
		t.Fatalf("missing profile onboarded_at = %q, want rolled back null", rolledBack.String)
	}
}

func TestTokenRepositoryReplaceByUserAndType(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	repo := repository.NewTokenRepository(database)
	now := repositoryTestNow()
	future := now.Add(time.Hour)

	oldToken := seedToken(t, database, "old-reset-token", "user-1", model.TokenTypeForgotPassword, "old-reset-hash", future)
	otherType := seedToken(t, database, "email-change-token", "user-1", model.TokenTypeEmailChange, "email-change-existing-hash", future)
	seedToken(t, database, "expired-token", "user-2", model.TokenTypeForgotPassword, "expired-hash", repositoryTestNow().Add(-time.Minute))

	conflicting := &model.Token{
		ID:        "new-reset-conflict",
		UserID:    "user-1",
		Type:      model.TokenTypeForgotPassword,
		TokenHash: otherType.TokenHash,
		ExpiresAt: timestamp.From(future),
		CreatedAt: timestamp.From(now),
	}
	if err := repo.ReplaceByUserAndType(context.Background(), conflicting); err == nil {
		t.Fatal("ReplaceByUserAndType() duplicate token hash error = nil, want transaction failure")
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, oldToken.ID); got != 1 {
		t.Fatalf("old token count after failed replacement = %d, want rollback to keep 1", got)
	}

	replacement := &model.Token{
		ID:        "replacement-record",
		UserID:    "user-1",
		Type:      model.TokenTypeForgotPassword,
		TokenHash: "replacement-digest",
		ExpiresAt: timestamp.From(future),
		CreatedAt: timestamp.From(now),
	}
	if err := repo.ReplaceByUserAndType(context.Background(), replacement); err != nil {
		t.Fatalf("ReplaceByUserAndType() error = %v", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, oldToken.ID); got != 0 {
		t.Fatalf("old token count = %d, want deleted", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, replacement.ID); got != 1 {
		t.Fatalf("replacement token count = %d, want inserted", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, otherType.ID); got != 1 {
		t.Fatalf("other-type token count = %d, want preserved", got)
	}
}

func TestTokenRepositoryConcurrentReplacementLeavesOneActiveToken(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	repo := repository.NewTokenRepository(database)

	var waitGroup sync.WaitGroup
	errorsByAttempt := make(chan error, 2)
	for _, id := range []string{"replacement-a", "replacement-b"} {
		waitGroup.Go(func() {
			errorsByAttempt <- repo.ReplaceByUserAndType(context.Background(), &model.Token{
				ID:        id,
				UserID:    "user-1",
				Type:      model.TokenTypeForgotPassword,
				TokenHash: id + "-hash",
				ExpiresAt: timestamp.From(repositoryTestNow().Add(time.Hour)),
			})
		})
	}
	waitGroup.Wait()
	close(errorsByAttempt)
	for err := range errorsByAttempt {
		if err != nil {
			t.Fatalf("ReplaceByUserAndType() concurrent error = %v", err)
		}
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE user_id = $1 AND type = $2`, "user-1", model.TokenTypeForgotPassword); got != 1 {
		t.Fatalf("recovery token count = %d, want 1", got)
	}
}

func TestAuthRepositoryRequestEmailChange(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)
	expiresAt := timestamp.From(now.Add(time.Hour))

	seedUserWithEmail(t, database, "user-1", "old@example.com")
	mustExec(
		t,
		database,
		`INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES ($1, $2, $3, $4, $5)`,
		"profile-1",
		"user-1",
		"Ada",
		nowTimestamp,
		nowTimestamp,
	)
	oldToken := seedToken(t, database, "old-email-change-token", "user-1", model.TokenTypeEmailChange, "old-email-change-hash", now.Add(time.Hour))

	request, err := repo.RequestEmailChange(context.Background(), "user-1", "session-1", "new@example.com", "new-email-change-hash", expiresAt, nowTimestamp)
	if err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}
	if request.OldEmail != "old@example.com" || request.DisplayName != "Ada" {
		t.Fatalf("RequestEmailChange() = %#v, want old email and profile display name", request)
	}

	var pendingEmail string
	if err := database.GetContext(context.Background(), &pendingEmail, `SELECT pending_email FROM users WHERE id = $1`, "user-1"); err != nil {
		t.Fatalf("load pending email: %v", err)
	}
	if pendingEmail != "new@example.com" {
		t.Fatalf("pending_email = %q, want new@example.com", pendingEmail)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, oldToken.ID); got != 0 {
		t.Fatalf("old email-change token count = %d, want deleted", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE user_id = $1 AND type = $2 AND token_hash = $3`, "user-1", model.TokenTypeEmailChange, "new-email-change-hash"); got != 1 {
		t.Fatalf("new email-change token count = %d, want inserted", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE user_id = $1 AND type = $2 AND token_hash = $3 AND session_id = $4`, "user-1", model.TokenTypeEmailChange, "new-email-change-hash", "session-1"); got != 1 {
		t.Fatalf("session-bound email-change token count = %d, want 1", got)
	}

	if _, err := repo.RequestEmailChange(context.Background(), "user-1", "session-1", "old@example.com", "same-email-hash", expiresAt, nowTimestamp); !errors.Is(err, repository.ErrEmailAlreadySet) {
		t.Fatalf("RequestEmailChange() same email error = %v, want ErrEmailAlreadySet", err)
	}
}

func TestAuthRepositoryRequestEmailChangeReplacesPendingStateAndToken(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)
	expiresAt := timestamp.From(now.Add(time.Hour))

	seedUserWithEmail(t, database, "user-1", "old@example.com")

	if _, err := repo.RequestEmailChange(context.Background(), "user-1", "session-1", "first@example.com", "first-hash", expiresAt, nowTimestamp); err != nil {
		t.Fatalf("RequestEmailChange() first error = %v", err)
	}
	if _, err := repo.RequestEmailChange(context.Background(), "user-1", "session-1", "first@example.com", "same-email-new-hash", expiresAt, nowTimestamp); err != nil {
		t.Fatalf("RequestEmailChange() same pending email error = %v", err)
	}
	assertPendingEmailAndOnlyToken(t, database, "user-1", "session-1", "first@example.com", "same-email-new-hash")

	if _, err := repo.CompleteEmailChange(context.Background(), "user-1", "session-1", "first-hash", nowTimestamp); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("CompleteEmailChange() replaced same-email token error = %v, want ErrTokenNotFound", err)
	}

	if _, err := repo.RequestEmailChange(context.Background(), "user-1", "session-2", "second@example.com", "second-hash", expiresAt, nowTimestamp); err != nil {
		t.Fatalf("RequestEmailChange() different pending email error = %v", err)
	}
	assertPendingEmailAndOnlyToken(t, database, "user-1", "session-2", "second@example.com", "second-hash")

	if _, err := repo.CompleteEmailChange(context.Background(), "user-1", "session-1", "same-email-new-hash", nowTimestamp); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("CompleteEmailChange() replaced different-email token error = %v, want ErrTokenNotFound", err)
	}
}

func TestAuthRepositoryRequestEmailChangeRollsBackOnTokenInsertFailure(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	seedUserWithEmail(t, database, "user-1", "old@example.com")
	oldToken := seedToken(t, database, "old-email-change-token", "user-1", model.TokenTypeEmailChange, "old-email-change-hash", now.Add(time.Hour))
	conflict := seedToken(t, database, "conflicting-token", "user-1", model.TokenTypeForgotPassword, "conflicting-token-hash", now.Add(time.Hour))

	if _, err := repo.RequestEmailChange(context.Background(), "user-1", "session-1", "new@example.com", conflict.TokenHash, timestamp.From(now.Add(time.Hour)), nowTimestamp); err == nil {
		t.Fatal("RequestEmailChange() duplicate token hash error = nil, want transaction failure")
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, oldToken.ID); got != 1 {
		t.Fatalf("old email-change token count after failed request = %d, want rollback to keep 1", got)
	}
	var pendingEmail sql.NullString
	if err := database.GetContext(context.Background(), &pendingEmail, `SELECT pending_email FROM users WHERE id = $1`, "user-1"); err != nil {
		t.Fatalf("load rolled back pending email: %v", err)
	}
	if pendingEmail.Valid {
		t.Fatalf("pending_email after failed request = %q, want null", pendingEmail.String)
	}
}

func TestAuthRepositoryRequestEmailChangeRejectsOwnedEmail(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	seedUserWithEmail(t, database, "user-1", "old@example.com")
	seedUserWithEmail(t, database, "user-2", "taken-owner@example.com")
	oldToken := seedToken(t, database, "old-email-change-token", "user-1", model.TokenTypeEmailChange, "old-email-change-hash", now.Add(time.Hour))

	if _, err := repo.RequestEmailChange(context.Background(), "user-1", "session-1", "taken-owner@example.com", "new-email-change-hash", timestamp.From(now.Add(time.Hour)), nowTimestamp); !errors.Is(err, repository.ErrDuplicateEmail) {
		t.Fatalf("RequestEmailChange() duplicate owner error = %v, want ErrDuplicateEmail", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, oldToken.ID); got != 1 {
		t.Fatalf("old token count after duplicate owner = %d, want untouched", got)
	}
}

func TestAuthRepositoryCompleteEmailChange(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	completeAt := timestamp.From(now.Add(time.Minute))

	seedUserWithEmail(t, database, "user-1", "old@example.com")
	mustExec(t, database, `UPDATE users SET pending_email = $1 WHERE id = $2`, "new@example.com", "user-1")
	token := seedTokenWithSession(t, database, "token-email-change", "user-1", "session-1", model.TokenTypeEmailChange, "email-change-hash", now.Add(time.Hour))

	if _, err := repo.CompleteEmailChange(context.Background(), "user-1", "wrong-session", token.TokenHash, completeAt); !errors.Is(err, repository.ErrEmailChangeSessionMismatch) {
		t.Fatalf("CompleteEmailChange() wrong session error = %v, want ErrEmailChangeSessionMismatch", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, token.ID); got != 1 {
		t.Fatalf("wrong-session token count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND email = $2 AND pending_email = $3`, "user-1", "old@example.com", "new@example.com"); got != 1 {
		t.Fatalf("wrong-session unchanged user count = %d, want 1", got)
	}

	user, err := repo.CompleteEmailChange(context.Background(), "user-1", "session-1", token.TokenHash, completeAt)
	if err != nil {
		t.Fatalf("CompleteEmailChange() error = %v", err)
	}
	if user.Email != "new@example.com" || user.PendingEmail != nil {
		t.Fatalf("CompleteEmailChange() user = %#v, want email moved and pending cleared", user)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, token.ID); got != 0 {
		t.Fatalf("consumed email change token count = %d, want 0", got)
	}
	if _, err := repo.CompleteEmailChange(context.Background(), "user-1", "session-1", token.TokenHash, completeAt); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("CompleteEmailChange() reused token error = %v, want ErrTokenNotFound", err)
	}
}

func TestAuthRepositoryCompleteEmailChangeRejectsMissingUserBeforeTokenConsumption(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)

	if _, err := repo.CompleteEmailChange(
		context.Background(),
		"missing-user",
		"session-1",
		"email-change-hash",
		timestamp.From(repositoryTestNow()),
	); !errors.Is(err, repository.ErrUserNotFound) {
		t.Fatalf("CompleteEmailChange() missing user error = %v, want ErrUserNotFound", err)
	}
}

func TestAuthRepositoryCompleteEmailChangePostgresLockOrder(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	completeAt := timestamp.From(now.Add(time.Minute))

	seedUserWithEmail(t, database, "lock-order-user", "old@example.com")
	mustExec(t, database, `UPDATE users SET pending_email = $1 WHERE id = $2`, "new@example.com", "lock-order-user")
	token := seedTokenWithSession(t, database, "lock-order-token", "lock-order-user", "lock-order-session", model.TokenTypeEmailChange, "lock-order-hash", now.Add(time.Hour))

	// The repository test helper normally needs one connection. This regression
	// coordinates three PostgreSQL sessions, so prime each connection with the
	// isolated test schema before allowing repository calls to borrow them.
	database.SetMaxOpenConns(3)
	database.SetMaxIdleConns(3)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tokenConn, err := database.Connx(ctx)
	if err != nil {
		t.Fatalf("open token lock connection: %v", err)
	}
	defer func() { _ = tokenConn.Close() }()

	var schema string
	if err := tokenConn.GetContext(ctx, &schema, `SELECT current_schema()`); err != nil {
		t.Fatalf("load postgres test schema: %v", err)
	}

	completionConn, err := database.Connx(ctx)
	if err != nil {
		t.Fatalf("open completion connection: %v", err)
	}
	contenderConn, err := database.Connx(ctx)
	if err != nil {
		_ = completionConn.Close()
		t.Fatalf("open contender connection: %v", err)
	}

	quotedSchema := `"` + schema + `"`
	for name, conn := range map[string]repositoryTestConnection{
		"completion": completionConn,
		"contender":  contenderConn,
	} {
		if _, err := conn.ExecContext(ctx, `SET search_path TO `+quotedSchema); err != nil {
			_ = completionConn.Close()
			_ = contenderConn.Close()
			t.Fatalf("set %s connection search path: %v", name, err)
		}
	}
	_ = completionConn.Close()
	_ = contenderConn.Close()

	locker, err := tokenConn.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatalf("begin token lock transaction: %v", err)
	}
	if _, err := locker.ExecContext(ctx, `SELECT id FROM tokens WHERE id = $1 FOR UPDATE`, token.ID); err != nil {
		_ = locker.Rollback()
		t.Fatalf("lock email change token: %v", err)
	}

	completionResult := make(chan error, 1)
	go func() {
		_, completionErr := repo.CompleteEmailChange(ctx, "lock-order-user", "lock-order-session", token.TokenHash, completeAt)
		completionResult <- completionErr
	}()

	contender, err := database.Connx(ctx)
	if err != nil {
		_ = locker.Rollback()
		t.Fatalf("borrow contender connection: %v", err)
	}
	if _, err := contender.ExecContext(ctx, `SET lock_timeout = '100ms'`); err != nil {
		_ = contender.Close()
		_ = locker.Rollback()
		t.Fatalf("set postgres lock timeout: %v", err)
	}

	lockObserved := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		_, updateErr := contender.ExecContext(ctx, `UPDATE users SET id = id WHERE id = $1`, "lock-order-user")
		if isPostgresLockTimeout(updateErr) {
			lockObserved = true

			break
		}
		if updateErr != nil {
			_ = contender.Close()
			_ = locker.Rollback()
			t.Fatalf("probe email change user lock: %v", updateErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = contender.Close()

	if err := locker.Rollback(); err != nil {
		t.Fatalf("release token lock: %v", err)
	}

	if err := <-completionResult; err != nil {
		t.Fatalf("CompleteEmailChange() error = %v", err)
	}
	if !lockObserved {
		t.Fatal("CompleteEmailChange() did not lock the user before waiting on the token")
	}
}

type repositoryTestConnection interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func isPostgresLockTimeout(err error) bool {
	var pgErr *pgconn.PgError

	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

func TestAuthRepositoryCompleteEmailChangeExpiredTokenIsInvalid(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	completeAt := timestamp.From(now.Add(time.Minute))

	seedUserWithEmail(t, database, "user-1", "old@example.com")
	mustExec(t, database, `UPDATE users SET pending_email = $1 WHERE id = $2`, "new@example.com", "user-1")
	token := seedTokenWithSession(t, database, "token-email-change-expired", "user-1", "session-1", model.TokenTypeEmailChange, "email-change-expired-hash", now.Add(-time.Minute))

	if _, err := repo.CompleteEmailChange(context.Background(), "user-1", "wrong-session", token.TokenHash, completeAt); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("CompleteEmailChange() expired wrong session error = %v, want ErrTokenNotFound", err)
	}
}

func TestAuthRepositoryCompleteEmailChangeRollsBackOnConflict(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	completeAt := timestamp.From(now.Add(time.Minute))

	seedUserWithEmail(t, database, "user-1", "old@example.com")
	seedUserWithEmail(t, database, "user-2", "taken@example.com")
	mustExec(t, database, `UPDATE users SET pending_email = $1 WHERE id = $2`, "taken@example.com", "user-1")
	token := seedTokenWithSession(t, database, "token-email-change-conflict", "user-1", "session-1", model.TokenTypeEmailChange, "email-change-conflict-hash", now.Add(time.Hour))

	if _, err := repo.CompleteEmailChange(context.Background(), "user-1", "session-1", token.TokenHash, completeAt); !errors.Is(err, repository.ErrDuplicateEmail) {
		t.Fatalf("CompleteEmailChange() conflict error = %v, want ErrDuplicateEmail", err)
	}
	assertEmailChangeRolledBack(t, database, token.ID, "user-1", "old@example.com", "taken@example.com")
}

func TestAuthRepositoryPendingEmailClaimedByMagicLinkBlocksCompletion(t *testing.T) {
	database := newRepositoryTestDB(t)
	authRepo := repository.NewAuthRepository(database)
	loginAttemptRepo := repository.NewLoginAttemptRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	seedUserWithEmail(t, database, "changing-user", "old@example.com")
	if _, err := authRepo.RequestEmailChange(
		context.Background(),
		"changing-user",
		"changing-session",
		"claimed@example.com",
		"email-change-hash",
		timestamp.From(now.Add(time.Hour)),
		nowTimestamp,
	); err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}
	var emailChangeTokenID string
	if err := database.GetContext(context.Background(), &emailChangeTokenID, `SELECT id FROM tokens WHERE token_hash = $1`, "email-change-hash"); err != nil {
		t.Fatalf("load email change token ID: %v", err)
	}

	attempt := &model.LoginAttempt{
		Email:          "claimed@example.com",
		Purpose:        model.LoginAttemptPurposeSignIn,
		SecretHash:     "claim-secret-hash",
		MagicTokenHash: "claim-magic-hash",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := loginAttemptRepo.Replace(context.Background(), attempt); err != nil {
		t.Fatalf("Replace() claim attempt error = %v", err)
	}

	claimedUser := &model.User{ID: "claimed-user", CreatedAt: nowTimestamp}
	claimedProfile := &model.Profile{ID: "claimed-profile", UserID: claimedUser.ID, Name: "", CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	claimedSubscription := &model.Subscription{
		ID:        "claimed-subscription",
		UserID:    claimedUser.ID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: nowTimestamp,
		UpdatedAt: nowTimestamp,
	}
	approvedUserID, err := authRepo.ApproveMagicLinkAndProvisionAccount(
		context.Background(),
		attempt.MagicTokenHash,
		claimedUser,
		claimedProfile,
		claimedSubscription,
		nowTimestamp,
	)
	if err != nil {
		t.Fatalf("ApproveMagicLinkAndProvisionAccount() error = %v", err)
	}
	if approvedUserID != claimedUser.ID {
		t.Fatalf("approved user ID = %q, want %q", approvedUserID, claimedUser.ID)
	}

	if _, err := authRepo.CompleteEmailChange(context.Background(), "changing-user", "changing-session", "email-change-hash", timestamp.From(now.Add(time.Minute))); !errors.Is(err, repository.ErrDuplicateEmail) {
		t.Fatalf("CompleteEmailChange() claimed email error = %v, want ErrDuplicateEmail", err)
	}
	assertEmailChangeRolledBack(t, database, emailChangeTokenID, "changing-user", "old@example.com", "claimed@example.com")

	var ownerID string
	if err := database.GetContext(context.Background(), &ownerID, `SELECT id FROM users WHERE email = $1`, "claimed@example.com"); err != nil {
		t.Fatalf("load claimed email owner: %v", err)
	}
	if ownerID != claimedUser.ID {
		t.Fatalf("claimed email owner = %q, want %q", ownerID, claimedUser.ID)
	}

	if _, err := authRepo.RequestEmailChange(
		context.Background(),
		"changing-user",
		"replacement-session",
		"replacement@example.com",
		"replacement-email-change-hash",
		timestamp.From(now.Add(time.Hour)),
		nowTimestamp,
	); err != nil {
		t.Fatalf("RequestEmailChange() after claimed conflict error = %v", err)
	}
	assertPendingEmailAndOnlyToken(
		t,
		database,
		"changing-user",
		"replacement-session",
		"replacement@example.com",
		"replacement-email-change-hash",
	)
}

func TestAuthRepositoryCompleteEmailChangeRollsBackWithoutPendingEmail(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	completeAt := timestamp.From(now.Add(time.Minute))

	seedUserWithEmail(t, database, "user-1", "old@example.com")
	token := seedTokenWithSession(t, database, "token-email-change-missing-pending", "user-1", "session-1", model.TokenTypeEmailChange, "email-change-missing-pending-hash", now.Add(time.Hour))

	if _, err := repo.CompleteEmailChange(context.Background(), "user-1", "session-1", token.TokenHash, completeAt); !errors.Is(err, repository.ErrPendingEmailMissing) {
		t.Fatalf("CompleteEmailChange() missing pending error = %v, want ErrPendingEmailMissing", err)
	}
	assertEmailChangeRolledBack(t, database, token.ID, "user-1", "old@example.com", "")
}

func TestAuthRepositoryMarkOAuthIdentityUsed(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	identityRepo := repository.NewAuthIdentityRepository(database)
	now := repositoryTestNow()
	usedAt := timestamp.From(now.Add(time.Minute))

	seedUser(t, database, "user-1")
	seedAuthIdentity(t, database, "identity-google", "user-1", model.OAuthProviderGoogle, "google-subject")

	if err := repo.MarkOAuthIdentityUsed(context.Background(), "identity-google", "user-1", "fresh@example.com", usedAt); err != nil {
		t.Fatalf("MarkOAuthIdentityUsed() error = %v", err)
	}
	identity, err := identityRepo.ByUserProvider(context.Background(), "user-1", model.OAuthProviderGoogle)
	if err != nil {
		t.Fatalf("ByUserProvider() after mark used error = %v", err)
	}
	if identity.ProviderEmail != "fresh@example.com" || identity.LastUsedAt == nil || !identity.LastUsedAt.Equal(usedAt.Time) {
		t.Fatalf("identity after mark used = %#v, want refreshed provider email and last-used timestamp", identity)
	}
}

func TestAuthRepositoryMarkOAuthIdentityUsedAcceptsOtherOwnerProviderEmailAsMetadata(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	identityRepo := repository.NewAuthIdentityRepository(database)
	now := repositoryTestNow()
	usedAt := timestamp.From(now.Add(time.Minute))

	seedUser(t, database, "user-1")
	seedUserWithEmail(t, database, "user-2", "fresh@example.com")
	seedAuthIdentity(t, database, "identity-google", "user-1", model.OAuthProviderGoogle, "google-subject")

	if err := repo.MarkOAuthIdentityUsed(context.Background(), "identity-google", "user-1", "fresh@example.com", usedAt); err != nil {
		t.Fatalf("MarkOAuthIdentityUsed() other owner error = %v", err)
	}
	identity, err := identityRepo.ByUserProvider(context.Background(), "user-1", model.OAuthProviderGoogle)
	if err != nil {
		t.Fatalf("ByUserProvider() after other-owner mark used error = %v", err)
	}
	if identity.ProviderEmail != "fresh@example.com" || identity.LastUsedAt == nil || !identity.LastUsedAt.Equal(usedAt.Time) {
		t.Fatalf("identity after other-owner mark used = %#v, want provider metadata and updated last-used timestamp", identity)
	}

	if err := repo.MarkOAuthIdentityUsed(context.Background(), "identity-google", "user-2", "unowned@example.com", usedAt); !errors.Is(err, repository.ErrAuthIdentityNotFound) {
		t.Fatalf("MarkOAuthIdentityUsed() wrong user error = %v, want ErrAuthIdentityNotFound", err)
	}
}

func TestLoginAttemptRepositoryStateTransitions(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	repo := repository.NewLoginAttemptRepository(database)
	now := repositoryTestNow()

	attempt := &model.LoginAttempt{
		UserID:         stringPtr("user-1"),
		Email:          "user-1@example.com",
		SecretHash:     "attempt-secret",
		MagicTokenHash: "attempt-magic",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := repo.Replace(context.Background(), attempt); err != nil {
		t.Fatalf("Replace() error = %v", err)
	}
	if attempt.ID == "" || attempt.Status != model.LoginAttemptStatusPending || attempt.CreatedAt.IsZero() {
		t.Fatalf("Replace() defaults = %#v", attempt)
	}

	if _, err := repo.ByIDAndSecretHash(context.Background(), attempt.ID, "wrong-secret"); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ByIDAndSecretHash() wrong secret error = %v, want ErrLoginAttemptNotFound", err)
	}

	approvedAt := now.Add(time.Minute)
	approved, err := repo.ApproveByMagicTokenHash(context.Background(), attempt.MagicTokenHash, model.LoginAttemptPurposeSignIn, timestamp.From(approvedAt))
	if err != nil {
		t.Fatalf("ApproveByMagicTokenHash() error = %v", err)
	}
	if approved.Status != model.LoginAttemptStatusApproved || approved.ApprovedAt == nil || !approved.ApprovedAt.Equal(approvedAt) {
		t.Fatalf("approved attempt = %#v", approved)
	}
	if _, err := repo.ApproveByMagicTokenHash(context.Background(), attempt.MagicTokenHash, model.LoginAttemptPurposeSignIn, timestamp.From(approvedAt)); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ApproveByMagicTokenHash() reused error = %v, want ErrLoginAttemptNotFound", err)
	}

	completedAt := now.Add(2 * time.Minute)
	completed, err := repo.Complete(context.Background(), attempt.ID, attempt.SecretHash, model.LoginAttemptPurposeSignIn, timestamp.From(completedAt))
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if completed.ID != attempt.ID || completed.Status != model.LoginAttemptStatusApproved {
		t.Fatalf("consumed attempt = %#v", completed)
	}
	if _, err := repo.ByIDAndSecretHash(context.Background(), attempt.ID, attempt.SecretHash); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ByIDAndSecretHash() consumed error = %v, want ErrLoginAttemptNotFound", err)
	}
	if _, err := repo.Complete(context.Background(), attempt.ID, attempt.SecretHash, model.LoginAttemptPurposeSignIn, timestamp.From(completedAt)); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("Complete() reused error = %v, want ErrLoginAttemptNotFound", err)
	}

	expired := seedLoginAttempt(t, database, "attempt-expired", "user-1", "expired-secret", "expired-magic")
	expiredAt := now.Add(2 * time.Hour)
	mustExec(t, database, `UPDATE login_attempts SET expires_at = $1 WHERE id = $2`, timestamp.From(now.Add(-time.Minute)), expired.ID)
	if _, err := repo.ApproveByMagicTokenHash(context.Background(), expired.MagicTokenHash, model.LoginAttemptPurposeSignIn, timestamp.From(expiredAt)); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ApproveByMagicTokenHash() expired error = %v, want ErrLoginAttemptNotFound", err)
	}

	superseded := &model.LoginAttempt{
		UserID:         stringPtr("user-1"),
		Email:          "replacement@example.com",
		Purpose:        model.LoginAttemptPurposeSignIn,
		SecretHash:     "old-secret",
		MagicTokenHash: "old-magic",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := repo.Replace(context.Background(), superseded); err != nil {
		t.Fatalf("Replace() superseded setup error = %v", err)
	}
	replacement := &model.LoginAttempt{
		UserID:         stringPtr("user-1"),
		Email:          superseded.Email,
		Purpose:        model.LoginAttemptPurposeSignIn,
		SecretHash:     "new-secret",
		MagicTokenHash: "new-magic",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := repo.Replace(context.Background(), replacement); err != nil {
		t.Fatalf("Replace() replacement error = %v", err)
	}
	if _, err := repo.ByIDAndSecretHash(context.Background(), superseded.ID, superseded.SecretHash); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ByIDAndSecretHash() superseded error = %v, want ErrLoginAttemptNotFound", err)
	}
	if got, err := repo.ByIDAndSecretHash(context.Background(), replacement.ID, replacement.SecretHash); err != nil || got.MagicTokenHash != replacement.MagicTokenHash {
		t.Fatalf("ByIDAndSecretHash() replacement = %#v, %v; want newest attempt", got, err)
	}
}

func TestLoginAttemptRepositoryRecentAuthSessionScope(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	seedSession(t, database, "session-1", "user-1", "session-hash-1")
	seedSession(t, database, "session-2", "user-1", "session-hash-2")
	repo := repository.NewLoginAttemptRepository(database)
	now := repositoryTestNow()
	sessionID := "session-1"

	attempt := &model.LoginAttempt{
		UserID:         stringPtr("user-1"),
		SessionID:      &sessionID,
		Email:          "user-1@example.com",
		Purpose:        model.LoginAttemptPurposeRecentAuth,
		SecretHash:     "recent-secret",
		MagicTokenHash: "recent-magic",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := repo.Replace(context.Background(), attempt); err != nil {
		t.Fatalf("Replace() recent auth attempt error = %v", err)
	}
	if attempt.Purpose != model.LoginAttemptPurposeRecentAuth || attempt.SessionID == nil || *attempt.SessionID != sessionID {
		t.Fatalf("Create() recent auth attempt = %#v, want purpose/session", attempt)
	}

	if got, err := repo.ByIDAndSecretHash(context.Background(), attempt.ID, attempt.SecretHash); err != nil || got.Purpose != model.LoginAttemptPurposeRecentAuth {
		t.Fatalf("ByIDAndSecretHash() recent auth attempt = %#v, %v; want recent-auth attempt", got, err)
	}
	if _, err := repo.ApproveByMagicTokenHash(context.Background(), attempt.MagicTokenHash, model.LoginAttemptPurposeSignIn, timestamp.From(now)); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ApproveByMagicTokenHash() wrong purpose error = %v, want ErrLoginAttemptNotFound", err)
	}

	approved, err := repo.ApproveByMagicTokenHash(context.Background(), attempt.MagicTokenHash, model.LoginAttemptPurposeRecentAuth, timestamp.From(now.Add(time.Minute)))
	if err != nil {
		t.Fatalf("ApproveByMagicTokenHash() error = %v", err)
	}
	if approved.Status != model.LoginAttemptStatusApproved {
		t.Fatalf("approved status = %q, want approved", approved.Status)
	}
	if _, err := repo.Complete(context.Background(), attempt.ID, attempt.SecretHash, model.LoginAttemptPurposeSignIn, timestamp.From(now.Add(2*time.Minute))); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("Complete() sign-in purpose error = %v, want ErrLoginAttemptNotFound", err)
	}

	if _, err := repo.CompleteForSessionAndRefreshRecentAuth(context.Background(), attempt.ID, attempt.SecretHash, model.LoginAttemptPurposeRecentAuth, "user-1", "session-2", timestamp.From(now.Add(2*time.Minute))); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("CompleteForSessionAndRefreshRecentAuth() wrong session error = %v, want ErrLoginAttemptNotFound", err)
	}

	completed, err := repo.CompleteForSessionAndRefreshRecentAuth(context.Background(), attempt.ID, attempt.SecretHash, model.LoginAttemptPurposeRecentAuth, "user-1", sessionID, timestamp.From(now.Add(2*time.Minute)))
	if err != nil {
		t.Fatalf("CompleteForSessionAndRefreshRecentAuth() error = %v", err)
	}
	if completed.ID != attempt.ID || completed.Status != model.LoginAttemptStatusApproved {
		t.Fatalf("consumed attempt = %#v", completed)
	}
	if _, err := repo.ByIDAndSecretHash(context.Background(), attempt.ID, attempt.SecretHash); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ByIDAndSecretHash() consumed error = %v, want ErrLoginAttemptNotFound", err)
	}
	var refreshed timestamp.Time
	if err := database.GetContext(context.Background(), &refreshed, `SELECT recent_auth_verified_at FROM sessions WHERE id = $1`, sessionID); err != nil {
		t.Fatalf("read refreshed recent auth timestamp: %v", err)
	}
	if !refreshed.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("recent_auth_verified_at = %s, want %s", refreshed, now.Add(2*time.Minute))
	}
}

//nolint:gocognit,gocyclo,maintidx // This transaction test keeps related auth rollback/state assertions together.
func TestAuthRepositoryTransactionsAndStateTransitions(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	loginAttemptRepo := repository.NewLoginAttemptRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	user := &model.User{ID: "user-provision", PasswordHash: stringPtr("hash-old"), CreatedAt: timestamp.From(now)}
	profile := &model.Profile{ID: "profile-provision", UserID: user.ID, Name: "Provisioned", CreatedAt: timestamp.From(now), UpdatedAt: timestamp.From(now)}
	subscription := &model.Subscription{
		ID:        "subscription-provision",
		UserID:    user.ID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: timestamp.From(now),
		UpdatedAt: timestamp.From(now),
	}
	attempt := &model.LoginAttempt{
		Email:          "provision@example.com",
		Purpose:        model.LoginAttemptPurposeSignIn,
		SecretHash:     "provision-secret",
		MagicTokenHash: "provision-magic",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := loginAttemptRepo.Replace(context.Background(), attempt); err != nil {
		t.Fatalf("Replace() provision attempt error = %v", err)
	}
	approvedUserID, err := repo.ApproveMagicLinkAndProvisionAccount(context.Background(), attempt.MagicTokenHash, user, profile, subscription, nowTimestamp)
	if err != nil {
		t.Fatalf("ApproveMagicLinkAndProvisionAccount() error = %v", err)
	}
	if approvedUserID != user.ID {
		t.Fatalf("ApproveMagicLinkAndProvisionAccount() user ID = %q, want %q", approvedUserID, user.ID)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, user.ID); got != 1 {
		t.Fatalf("provisioned user count = %d, want 1", got)
	}

	reboundAttempt := &model.LoginAttempt{
		Email:          attempt.Email,
		Purpose:        model.LoginAttemptPurposeSignIn,
		SecretHash:     "rebound-secret",
		MagicTokenHash: "rebound-magic",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := loginAttemptRepo.Replace(context.Background(), reboundAttempt); err != nil {
		t.Fatalf("Replace() rebound attempt error = %v", err)
	}
	duplicate := &model.User{ID: "user-provision-duplicate", CreatedAt: nowTimestamp}
	duplicateProfile := &model.Profile{ID: "profile-provision-duplicate", UserID: duplicate.ID, Name: "Duplicate", CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	duplicateSub := &model.Subscription{ID: "subscription-provision-duplicate", UserID: duplicate.ID, PlanID: model.SubscriptionPlanFree, Status: model.SubscriptionStatusActive, Provider: model.ProviderNone, CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	reboundUserID, err := repo.ApproveMagicLinkAndProvisionAccount(context.Background(), reboundAttempt.MagicTokenHash, duplicate, duplicateProfile, duplicateSub, nowTimestamp)
	if err != nil {
		t.Fatalf("ApproveMagicLinkAndProvisionAccount() rebound error = %v", err)
	}
	if reboundUserID != user.ID {
		t.Fatalf("ApproveMagicLinkAndProvisionAccount() rebound user ID = %q, want %q", reboundUserID, user.ID)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM profiles WHERE id = $1`, duplicateProfile.ID); got != 0 {
		t.Fatalf("duplicate provision profile count = %d, want 0", got)
	}

	seedUser(t, database, "identity-owner")
	seedAuthIdentity(t, database, "existing-identity", "identity-owner", model.OAuthProviderGoogle, "shared-subject")
	oauthUser := &model.User{ID: "oauth-user", Email: "oauth@example.com", CreatedAt: nowTimestamp}
	oauthProfile := &model.Profile{ID: "oauth-profile", UserID: oauthUser.ID, Name: "OAuth", CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	oauthSub := &model.Subscription{ID: "oauth-subscription", UserID: oauthUser.ID, PlanID: model.SubscriptionPlanFree, Status: model.SubscriptionStatusActive, Provider: model.ProviderNone, CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	oauthIdentity := &model.AuthIdentity{ID: "oauth-identity", UserID: oauthUser.ID, Provider: model.OAuthProviderGoogle, ProviderSubject: "shared-subject", ProviderEmail: "oauth@example.com", CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	if err := repo.ProvisionOAuthAccount(context.Background(), oauthUser, oauthProfile, oauthSub, oauthIdentity); !errors.Is(err, repository.ErrDuplicateAuthIdentityProviderSubject) {
		t.Fatalf("ProvisionOAuthAccount() duplicate identity error = %v, want ErrDuplicateAuthIdentityProviderSubject", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, oauthUser.ID); got != 0 {
		t.Fatalf("oauth rollback user count = %d, want 0", got)
	}

	seedUser(t, database, "user-reset")
	token := seedToken(t, database, "token-reset", "user-reset", model.TokenTypeForgotPassword, "reset-token-hash", now.Add(time.Hour))
	oldGrant := seedAuthGrant(t, database, "old-reset-grant", "user-reset", "old-reset-grant-hash")
	seedUser(t, database, "expired-grant-owner")
	expiredGrant := seedAuthGrant(t, database, "expired-grant", "expired-grant-owner", "expired-grant-hash")
	mustExec(t, database, `UPDATE auth_grants SET expires_at = $1 WHERE id = $2`, timestamp.From(now.Add(-time.Minute)), expiredGrant.ID)
	newGrant := &model.AuthGrant{
		ID:        "new-reset-grant",
		Type:      model.AuthGrantTypePasswordReset,
		TokenHash: "new-reset-grant-hash",
		ExpiresAt: timestamp.From(now.Add(time.Hour)),
		CreatedAt: nowTimestamp,
	}
	if err := repo.ConsumeTokenAndCreateAuthGrant(context.Background(), token.TokenHash, token.Type, newGrant, nowTimestamp); err != nil {
		t.Fatalf("ConsumeTokenAndCreateAuthGrant() error = %v", err)
	}
	if newGrant.UserID != "user-reset" {
		t.Fatalf("new grant userID = %q, want user-reset", newGrant.UserID)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, oldGrant.ID); got != 0 {
		t.Fatalf("replaced grant count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, token.ID); got != 0 {
		t.Fatalf("consumed token count = %d, want 0", got)
	}
	if err := repo.ConsumeTokenAndCreateAuthGrant(context.Background(), token.TokenHash, token.Type, newGrant, nowTimestamp); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("ConsumeTokenAndCreateAuthGrant() reused error = %v, want ErrTokenNotFound", err)
	}

	rollbackToken := seedToken(t, database, "token-rollback", "user-reset", model.TokenTypeForgotPassword, "rollback-token-hash", now.Add(time.Hour))
	seedUser(t, database, "grant-conflict-owner")
	seedAuthGrant(t, database, "duplicate-token-grant", "grant-conflict-owner", "duplicate-grant-hash")
	conflictingGrant := &model.AuthGrant{ID: "conflicting-grant", Type: model.AuthGrantTypePasswordReset, TokenHash: "duplicate-grant-hash", ExpiresAt: timestamp.From(now.Add(time.Hour)), CreatedAt: nowTimestamp}
	if err := repo.ConsumeTokenAndCreateAuthGrant(context.Background(), rollbackToken.TokenHash, rollbackToken.Type, conflictingGrant, nowTimestamp); err == nil {
		t.Fatal("ConsumeTokenAndCreateAuthGrant() duplicate grant error = nil, want transaction failure")
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, rollbackToken.ID); got != 1 {
		t.Fatalf("rollback token count = %d, want rollback to keep 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, newGrant.ID); got != 1 {
		t.Fatalf("current grant count after failed replacement = %d, want rollback to keep 1", got)
	}

	seedSession(t, database, "session-current", "user-reset", "session-current-hash")
	seedSession(t, database, "session-other", "user-reset", "session-other-hash")
	if err := repo.UpdatePasswordAndDeleteOtherSessions(context.Background(), "user-reset", "session-current", "wrong-hash", "new-password-hash"); !errors.Is(err, repository.ErrPasswordStateChanged) {
		t.Fatalf("UpdatePasswordAndDeleteOtherSessions() wrong hash error = %v, want ErrPasswordStateChanged", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE id = $1`, "session-other"); got != 1 {
		t.Fatalf("other session count after failed password change = %d, want rollback to keep 1", got)
	}
	if err := repo.UpdatePasswordAndDeleteOtherSessions(context.Background(), "user-reset", "session-current", "hash-user-reset", "new-password-hash"); err != nil {
		t.Fatalf("UpdatePasswordAndDeleteOtherSessions() error = %v", err)
	}
	if got := userPasswordHash(t, database, "user-reset"); got != "new-password-hash" {
		t.Fatalf("password hash = %q, want new-password-hash", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE id = $1`, "session-current"); got != 1 {
		t.Fatalf("current session count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE id = $1`, "session-other"); got != 0 {
		t.Fatalf("other session count after password change = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, rollbackToken.ID); got != 0 {
		t.Fatalf("outstanding recovery token count after password change = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, newGrant.ID); got != 0 {
		t.Fatalf("outstanding recovery grant count after password change = %d, want 0", got)
	}

	passwordResetGrant := seedAuthGrant(t, database, "password-reset-grant", "user-reset", "password-reset-grant-hash")
	resetToken := seedToken(t, database, "token-before-reset", "user-reset", model.TokenTypeForgotPassword, "token-before-reset-hash", now.Add(time.Hour))
	seedSession(t, database, "session-before-reset", "user-reset", "session-before-reset-hash")
	resetSession := &model.Session{
		ID:         "session-after-reset",
		TokenHash:  "session-after-reset-hash",
		UserAgent:  "repository-test-agent",
		IPAddress:  "203.0.113.10",
		ExpiresAt:  timestamp.From(now.Add(24 * time.Hour)),
		CreatedAt:  nowTimestamp,
		LastSeenAt: nowTimestamp,
	}
	userID, err := repo.CompletePasswordReset(context.Background(), passwordResetGrant.TokenHash, "reset-password-hash", resetSession, nowTimestamp)
	if err != nil {
		t.Fatalf("CompletePasswordReset() error = %v", err)
	}
	if userID != "user-reset" || resetSession.UserID != "user-reset" {
		t.Fatalf("CompletePasswordReset() userID = %q session.UserID = %q, want user-reset", userID, resetSession.UserID)
	}
	if got := userPasswordHash(t, database, "user-reset"); got != "reset-password-hash" {
		t.Fatalf("reset password hash = %q, want reset-password-hash", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, passwordResetGrant.ID); got != 0 {
		t.Fatalf("consumed password reset grant count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, resetToken.ID); got != 0 {
		t.Fatalf("outstanding recovery token count after password reset = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE id = $1`, "session-before-reset"); got != 0 {
		t.Fatalf("pre-reset session count = %d, want 0", got)
	}
	if _, err := repo.CompletePasswordReset(context.Background(), passwordResetGrant.TokenHash, "another-hash", resetSession, nowTimestamp); !errors.Is(err, repository.ErrAuthGrantNotFound) {
		t.Fatalf("CompletePasswordReset() reused error = %v, want ErrAuthGrantNotFound", err)
	}
}

func TestAuthRepositoryPasswordMethodChangesInvalidateRecoveryAtomically(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()

	seedUserWithEmail(t, database, "password-method-user", "password-method@example.com")
	mustExec(t, database, `UPDATE users SET password_hash = NULL WHERE id = $1`, "password-method-user")
	setToken := seedToken(t, database, "set-token", "password-method-user", model.TokenTypeForgotPassword, "set-token-hash", now.Add(time.Hour))
	setGrant := seedAuthGrant(t, database, "set-grant", "password-method-user", "set-grant-hash")

	user, err := repo.SetPasswordIfUnsetAndInvalidateRecovery(context.Background(), "password-method-user", "configured-hash")
	if err != nil {
		t.Fatalf("SetPasswordIfUnsetAndInvalidateRecovery() error = %v", err)
	}
	if user.PasswordHash == nil || *user.PasswordHash != "configured-hash" {
		t.Fatalf("set password user = %#v", user)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, setToken.ID); got != 0 {
		t.Fatalf("password set recovery token count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, setGrant.ID); got != 0 {
		t.Fatalf("password set recovery grant count = %d, want 0", got)
	}

	removeToken := seedToken(t, database, "remove-token", "password-method-user", model.TokenTypeForgotPassword, "remove-token-hash", now.Add(time.Hour))
	removeGrant := seedAuthGrant(t, database, "remove-grant", "password-method-user", "remove-grant-hash")
	user, err = repo.RemovePasswordIfSetAndInvalidateRecovery(context.Background(), "password-method-user")
	if err != nil {
		t.Fatalf("RemovePasswordIfSetAndInvalidateRecovery() error = %v", err)
	}
	if user.PasswordHash != nil {
		t.Fatalf("removed password user = %#v", user)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, removeToken.ID); got != 0 {
		t.Fatalf("password removal recovery token count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE id = $1`, removeGrant.ID); got != 0 {
		t.Fatalf("password removal recovery grant count = %d, want 0", got)
	}
}

func assertEmailChangeRolledBack(t *testing.T, database repositoryGetter, tokenID, userID, oldEmail, pendingEmail string) {
	t.Helper()

	var tokenCount int
	if err := database.GetContext(context.Background(), &tokenCount, `SELECT COUNT(*) FROM tokens WHERE id = $1`, tokenID); err != nil {
		t.Fatalf("count rolled back email change token: %v", err)
	}
	if tokenCount != 1 {
		t.Fatalf("rolled back email change token count = %d, want 1", tokenCount)
	}

	var user model.User
	if err := database.GetContext(context.Background(), &user, `SELECT id, email, password_hash, pending_email, onboarded_at, created_at FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("load rolled back user: %v", err)
	}
	if user.Email != oldEmail {
		t.Fatalf("rolled back email = %q, want %q", user.Email, oldEmail)
	}
	switch {
	case pendingEmail == "" && user.PendingEmail != nil:
		t.Fatalf("rolled back pending_email = %q, want nil", *user.PendingEmail)
	case pendingEmail != "" && (user.PendingEmail == nil || *user.PendingEmail != pendingEmail):
		t.Fatalf("rolled back pending_email = %v, want %q", user.PendingEmail, pendingEmail)
	}
}

func assertPendingEmailAndOnlyToken(t *testing.T, database repositoryGetter, userID, sessionID, pendingEmail, tokenHash string) {
	t.Helper()

	var storedPendingEmail string
	if err := database.GetContext(context.Background(), &storedPendingEmail, `SELECT pending_email FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("load pending email: %v", err)
	}
	if storedPendingEmail != pendingEmail {
		t.Fatalf("pending_email = %q, want %q", storedPendingEmail, pendingEmail)
	}

	var tokenCount int
	if err := database.GetContext(context.Background(), &tokenCount, `SELECT COUNT(*) FROM tokens WHERE user_id = $1 AND type = $2`, userID, model.TokenTypeEmailChange); err != nil {
		t.Fatalf("count email-change tokens: %v", err)
	}
	if tokenCount != 1 {
		t.Fatalf("email-change token count = %d, want 1", tokenCount)
	}

	var activeTokenCount int
	if err := database.GetContext(context.Background(), &activeTokenCount, `SELECT COUNT(*) FROM tokens WHERE user_id = $1 AND session_id = $2 AND type = $3 AND token_hash = $4`, userID, sessionID, model.TokenTypeEmailChange, tokenHash); err != nil {
		t.Fatalf("count active replacement tokens: %v", err)
	}
	if activeTokenCount != 1 {
		t.Fatalf("active replacement token count = %d, want 1", activeTokenCount)
	}
}

func userPasswordHash(t *testing.T, database repositoryGetter, id string) string {
	t.Helper()

	var passwordHash string
	if err := database.GetContext(context.Background(), &passwordHash, `SELECT password_hash FROM users WHERE id = $1`, id); err != nil {
		t.Fatalf("load user password_hash: %v", err)
	}

	return passwordHash
}
