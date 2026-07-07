//nolint:goconst,paralleltest,wsl_v5 // Auth repository tests group transaction/state invariants intentionally.
package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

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

	revokedAt := now.Add(5 * time.Minute)
	if err := repo.Revoke(context.Background(), "missing-session", timestamp.From(revokedAt)); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("Revoke() missing error = %v, want ErrSessionNotFound", err)
	}
	if err := repo.RevokeByTokenHash(context.Background(), "missing-token", timestamp.From(revokedAt)); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("RevokeByTokenHash() missing error = %v, want ErrSessionNotFound", err)
	}
	if err := repo.Revoke(context.Background(), session.ID, timestamp.From(revokedAt)); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}

	revoked, err := repo.ByID(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ByID() after revoke error = %v", err)
	}
	if revoked.RevokedAt == nil || !revoked.RevokedAt.Equal(timestamp.From(revokedAt).Time) {
		t.Fatalf("revoked session = %#v", revoked)
	}
}

func TestSessionRepositoryListAndOwnerScopedRevoke(t *testing.T) {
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

	revokedAt := timestamp.From(now.Add(-time.Hour))
	revoked := *current
	revoked.ID = "session-revoked"
	revoked.TokenHash = "session-token-hash-revoked"
	revoked.CreatedAt = timestamp.From(now.Add(-2 * time.Hour))
	revoked.LastSeenAt = timestamp.From(now.Add(-30 * time.Minute))
	revoked.RevokedAt = &revokedAt
	if err := repo.Create(context.Background(), &revoked); err != nil {
		t.Fatalf("Create() revoked error = %v", err)
	}

	otherUser := *current
	otherUser.ID = "session-other-user"
	otherUser.UserID = "user-2"
	otherUser.TokenHash = "session-token-hash-other-user"
	if err := repo.Create(context.Background(), &otherUser); err != nil {
		t.Fatalf("Create() other user error = %v", err)
	}

	listed, err := repo.ListByUser(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("ListByUser() error = %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("ListByUser() count = %d, want 3", len(listed))
	}
	if listed[0].ID != current.ID || listed[1].ID != revoked.ID || listed[2].ID != older.ID {
		t.Fatalf("ListByUser() order = [%s, %s, %s], want current, revoked, older", listed[0].ID, listed[1].ID, listed[2].ID)
	}
	for _, session := range listed {
		if session.UserID != "user-1" {
			t.Fatalf("ListByUser() returned session for user %q", session.UserID)
		}
	}

	if err := repo.RevokeByIDAndUser(context.Background(), otherUser.ID, "user-1", timestamp.From(now)); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("RevokeByIDAndUser() wrong user error = %v, want ErrSessionNotFound", err)
	}
	if err := repo.RevokeByIDAndUser(context.Background(), revoked.ID, "user-1", timestamp.From(now)); err != nil {
		t.Fatalf("RevokeByIDAndUser() already revoked error = %v", err)
	}
	if err := repo.RevokeByIDAndUser(context.Background(), current.ID, "user-1", timestamp.From(now)); err != nil {
		t.Fatalf("RevokeByIDAndUser() current error = %v", err)
	}
}

func TestTokenRepositoryOneTimeConsumptionAndCleanup(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	repo := repository.NewTokenRepository(database)
	future := time.Now().Add(time.Hour)

	token := &model.Token{
		UserID:    "user-1",
		Type:      model.TokenTypeForgotPassword,
		TokenHash: "token-hash-1",
		ExpiresAt: timestamp.From(future),
	}
	if err := repo.Create(context.Background(), token); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if token.ID == "" || token.CreatedAt.IsZero() {
		t.Fatalf("Create() did not fill defaults: %#v", token)
	}

	duplicate := &model.Token{
		ID:        "token-duplicate",
		UserID:    "user-1",
		Type:      model.TokenTypeForgotPassword,
		TokenHash: token.TokenHash,
		ExpiresAt: timestamp.From(future),
		CreatedAt: timestamp.Now(),
	}
	if err := repo.Create(context.Background(), duplicate); err == nil {
		t.Fatal("Create() duplicate token hash error = nil, want unique constraint error")
	}

	if _, err := repo.ConsumeToken(context.Background(), token.TokenHash, model.TokenTypeMagicLink); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("ConsumeToken() wrong type error = %v, want ErrTokenNotFound", err)
	}

	consumed, err := repo.ConsumeToken(context.Background(), token.TokenHash, model.TokenTypeForgotPassword)
	if err != nil {
		t.Fatalf("ConsumeToken() error = %v", err)
	}
	if consumed.UsedAt == nil {
		t.Fatalf("ConsumeToken() UsedAt = nil, want used timestamp")
	}
	if _, err := repo.ConsumeToken(context.Background(), token.TokenHash, model.TokenTypeForgotPassword); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("ConsumeToken() reused error = %v, want ErrTokenNotFound", err)
	}

	expired := seedToken(t, database, "token-expired", "user-1", model.TokenTypeMagicLink, "token-hash-expired", time.Now().Add(-time.Hour))
	if _, err := repo.ConsumeToken(context.Background(), expired.TokenHash, expired.Type); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("ConsumeToken() expired error = %v, want ErrTokenNotFound", err)
	}

	unused := seedToken(t, database, "token-unused-delete", "user-1", model.TokenTypeEmailChange, "token-hash-unused-delete", future)
	usedAt := time.Now().Add(-48 * time.Hour)
	used := seedToken(t, database, "token-used-keep", "user-1", model.TokenTypeEmailChange, "token-hash-used-keep", future)
	mustExec(t, database, `UPDATE tokens SET used_at = $1 WHERE id = $2`, usedAt, used.ID)
	if err := repo.DeleteByUserAndType(context.Background(), "user-1", model.TokenTypeEmailChange); err != nil {
		t.Fatalf("DeleteByUserAndType() error = %v", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, unused.ID); got != 0 {
		t.Fatalf("unused token count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, used.ID); got != 1 {
		t.Fatalf("used token count = %d, want 1", got)
	}

	cleanupExpired := seedToken(t, database, "token-cleanup-expired", "user-1", model.TokenTypeMagicLink, "token-hash-cleanup-expired", time.Now().Add(-48*time.Hour))
	cleanupUsed := seedToken(t, database, "token-cleanup-used", "user-1", model.TokenTypeMagicLink, "token-hash-cleanup-used", future)
	mustExec(t, database, `UPDATE tokens SET used_at = $1 WHERE id = $2`, time.Now().Add(-48*time.Hour), cleanupUsed.ID)

	rows, err := repo.CleanupExpired(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatalf("CleanupExpired() error = %v", err)
	}
	if rows < 2 {
		t.Fatalf("CleanupExpired() rows = %d, want at least 2", rows)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id IN ($1, $2)`, cleanupExpired.ID, cleanupUsed.ID); got != 0 {
		t.Fatalf("cleanup token count = %d, want 0", got)
	}

	seedSession(t, database, "recent-session", "user-1", "recent-session-hash")
	sessionID := "recent-session"
	sessionToken := &model.Token{ //nolint:gosec // Deterministic repository test fixture hash.
		UserID:    "user-1",
		SessionID: &sessionID,
		Type:      model.TokenTypeRecentAuthMagicLink,
		TokenHash: "recent-auth-token-hash",
		ExpiresAt: timestamp.From(future),
	}
	if err := repo.Create(context.Background(), sessionToken); err != nil {
		t.Fatalf("Create() session-bound token error = %v", err)
	}
	if _, err := repo.ConsumeTokenForSession(context.Background(), sessionToken.TokenHash, sessionToken.Type, "user-2", sessionID); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("ConsumeTokenForSession() wrong user error = %v, want ErrTokenNotFound", err)
	}
	if _, err := repo.ConsumeTokenForSession(context.Background(), sessionToken.TokenHash, sessionToken.Type, "user-1", "other-session"); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("ConsumeTokenForSession() wrong session error = %v, want ErrTokenNotFound", err)
	}
	consumedSessionToken, err := repo.ConsumeTokenForSession(context.Background(), sessionToken.TokenHash, sessionToken.Type, "user-1", sessionID)
	if err != nil {
		t.Fatalf("ConsumeTokenForSession() error = %v", err)
	}
	if consumedSessionToken.SessionID == nil || *consumedSessionToken.SessionID != sessionID || consumedSessionToken.UsedAt == nil {
		t.Fatalf("consumed session token = %#v, want session binding and used timestamp", consumedSessionToken)
	}
	if _, err := repo.ConsumeTokenForSession(context.Background(), sessionToken.TokenHash, sessionToken.Type, "user-1", sessionID); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("ConsumeTokenForSession() reused error = %v, want ErrTokenNotFound", err)
	}
}

func TestLoginAttemptRepositoryStateTransitions(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	repo := repository.NewLoginAttemptRepository(database)
	now := repositoryTestNow()

	attempt := &model.LoginAttempt{
		UserID:         "user-1",
		Email:          "user-1@example.com",
		SecretHash:     "attempt-secret",
		MagicTokenHash: "attempt-magic",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := repo.Create(context.Background(), attempt); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if attempt.ID == "" || attempt.Status != model.LoginAttemptStatusPending || attempt.CreatedAt.IsZero() {
		t.Fatalf("Create() defaults = %#v", attempt)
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
	if completed.Status != model.LoginAttemptStatusCompleted || completed.CompletedAt == nil || !completed.CompletedAt.Equal(completedAt) {
		t.Fatalf("completed attempt = %#v", completed)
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

	pending := seedLoginAttempt(t, database, "attempt-pending", "user-1", "pending-secret", "pending-magic")
	approvedOther := seedLoginAttempt(t, database, "attempt-approved", "user-1", "approved-secret", "approved-magic")
	mustExec(t, database, `UPDATE login_attempts SET status = $1 WHERE id = $2`, model.LoginAttemptStatusApproved, approvedOther.ID)
	if err := repo.ExpirePendingForUser(context.Background(), "user-1", model.LoginAttemptPurposeSignIn); err != nil {
		t.Fatalf("ExpirePendingForUser() error = %v", err)
	}
	if got := loginAttemptStatus(t, database, pending.ID); got != model.LoginAttemptStatusExpired {
		t.Fatalf("pending status = %q, want expired", got)
	}
	if got := loginAttemptStatus(t, database, approvedOther.ID); got != model.LoginAttemptStatusApproved {
		t.Fatalf("approved status = %q, want approved", got)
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
		UserID:         "user-1",
		SessionID:      &sessionID,
		Email:          "user-1@example.com",
		Purpose:        model.LoginAttemptPurposeRecentAuth,
		SecretHash:     "recent-secret",
		MagicTokenHash: "recent-magic",
		ExpiresAt:      timestamp.From(now.Add(time.Hour)),
	}
	if err := repo.Create(context.Background(), attempt); err != nil {
		t.Fatalf("Create() recent auth attempt error = %v", err)
	}
	if attempt.Purpose != model.LoginAttemptPurposeRecentAuth || attempt.SessionID == nil || *attempt.SessionID != sessionID {
		t.Fatalf("Create() recent auth attempt = %#v, want purpose/session", attempt)
	}

	if got, err := repo.ByIDAndSecretHash(context.Background(), attempt.ID, attempt.SecretHash); err != nil || got.Purpose != model.LoginAttemptPurposeRecentAuth {
		t.Fatalf("ByIDAndSecretHash() recent auth attempt = %#v, %v; want recent-auth attempt", got, err)
	}
	if _, err := repo.ByIDAndSecretHashForSession(context.Background(), attempt.ID, attempt.SecretHash, model.LoginAttemptPurposeRecentAuth, "user-1", "session-2"); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ByIDAndSecretHashForSession() wrong session error = %v, want ErrLoginAttemptNotFound", err)
	}
	if _, err := repo.ApproveByMagicTokenHash(context.Background(), attempt.MagicTokenHash, model.LoginAttemptPurposeSignIn, timestamp.From(now)); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("ApproveByMagicTokenHash() wrong purpose error = %v, want ErrLoginAttemptNotFound", err)
	}

	approved, err := repo.ApproveByMagicTokenHashForSession(context.Background(), attempt.MagicTokenHash, model.LoginAttemptPurposeRecentAuth, "user-1", sessionID, timestamp.From(now.Add(time.Minute)))
	if err != nil {
		t.Fatalf("ApproveByMagicTokenHashForSession() error = %v", err)
	}
	if approved.Status != model.LoginAttemptStatusApproved {
		t.Fatalf("approved status = %q, want approved", approved.Status)
	}
	if _, err := repo.Complete(context.Background(), attempt.ID, attempt.SecretHash, model.LoginAttemptPurposeSignIn, timestamp.From(now.Add(2*time.Minute))); !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		t.Fatalf("Complete() sign-in purpose error = %v, want ErrLoginAttemptNotFound", err)
	}

	completed, err := repo.CompleteForSession(context.Background(), attempt.ID, attempt.SecretHash, model.LoginAttemptPurposeRecentAuth, "user-1", sessionID, timestamp.From(now.Add(2*time.Minute)))
	if err != nil {
		t.Fatalf("CompleteForSession() error = %v", err)
	}
	if completed.Status != model.LoginAttemptStatusCompleted || completed.CompletedAt == nil {
		t.Fatalf("completed attempt = %#v, want completed", completed)
	}
}

func TestAuthRepositoryTransactionsAndStateTransitions(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewAuthRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	user := &model.User{ID: "user-provision", Email: "provision@example.com", PasswordHash: stringPtr("hash-old"), CreatedAt: timestamp.From(now)}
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
	if err := repo.ProvisionAccount(context.Background(), user, profile, subscription); err != nil {
		t.Fatalf("ProvisionAccount() error = %v", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, user.ID); got != 1 {
		t.Fatalf("provisioned user count = %d, want 1", got)
	}

	duplicate := &model.User{ID: "user-provision-duplicate", Email: user.Email, PasswordHash: stringPtr("hash"), CreatedAt: nowTimestamp}
	duplicateProfile := &model.Profile{ID: "profile-provision-duplicate", UserID: duplicate.ID, Name: "Duplicate", CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	duplicateSub := &model.Subscription{ID: "subscription-provision-duplicate", UserID: duplicate.ID, PlanID: model.SubscriptionPlanFree, Status: model.SubscriptionStatusActive, Provider: model.ProviderNone, CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	if err := repo.ProvisionAccount(context.Background(), duplicate, duplicateProfile, duplicateSub); !errors.Is(err, repository.ErrDuplicateEmail) {
		t.Fatalf("ProvisionAccount() duplicate error = %v, want ErrDuplicateEmail", err)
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
	oldGrant := seedAuthGrant(t, database, "old-reset-grant", "user-reset", "old-reset-grant-hash", nil)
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
		t.Fatalf("old active grant count = %d, want 0", got)
	}
	if usedAt := tokenUsedAt(t, database, token.ID); usedAt == nil {
		t.Fatal("consumed token used_at = nil, want timestamp")
	}
	if err := repo.ConsumeTokenAndCreateAuthGrant(context.Background(), token.TokenHash, token.Type, newGrant, nowTimestamp); !errors.Is(err, repository.ErrTokenNotFound) {
		t.Fatalf("ConsumeTokenAndCreateAuthGrant() reused error = %v, want ErrTokenNotFound", err)
	}

	rollbackToken := seedToken(t, database, "token-rollback", "user-reset", model.TokenTypeForgotPassword, "rollback-token-hash", now.Add(time.Hour))
	usedAt := now.Add(-time.Minute)
	seedAuthGrant(t, database, "used-duplicate-grant", "user-reset", "duplicate-grant-hash", &usedAt)
	conflictingGrant := &model.AuthGrant{ID: "conflicting-grant", Type: model.AuthGrantTypePasswordReset, TokenHash: "duplicate-grant-hash", ExpiresAt: timestamp.From(now.Add(time.Hour)), CreatedAt: nowTimestamp}
	if err := repo.ConsumeTokenAndCreateAuthGrant(context.Background(), rollbackToken.TokenHash, rollbackToken.Type, conflictingGrant, nowTimestamp); err == nil {
		t.Fatal("ConsumeTokenAndCreateAuthGrant() duplicate grant error = nil, want transaction failure")
	}
	if usedAt := tokenUsedAt(t, database, rollbackToken.ID); usedAt != nil {
		t.Fatalf("rollback token used_at = %v, want nil", usedAt)
	}

	seedSession(t, database, "session-current", "user-reset", "session-current-hash")
	seedSession(t, database, "session-other", "user-reset", "session-other-hash")
	if err := repo.UpdatePasswordAndRevokeOtherSessions(context.Background(), "user-reset", "session-current", "wrong-hash", "new-password-hash", nowTimestamp); !errors.Is(err, repository.ErrPasswordStateChanged) {
		t.Fatalf("UpdatePasswordAndRevokeOtherSessions() wrong hash error = %v, want ErrPasswordStateChanged", err)
	}
	if revokedAt := sessionRevokedAt(t, database, "session-other"); revokedAt != nil {
		t.Fatalf("other session revoked after failed password change = %v, want nil", revokedAt)
	}
	if err := repo.UpdatePasswordAndRevokeOtherSessions(context.Background(), "user-reset", "session-current", "hash-user-reset", "new-password-hash", nowTimestamp); err != nil {
		t.Fatalf("UpdatePasswordAndRevokeOtherSessions() error = %v", err)
	}
	if got := userPasswordHash(t, database, "user-reset"); got != "new-password-hash" {
		t.Fatalf("password hash = %q, want new-password-hash", got)
	}
	if revokedAt := sessionRevokedAt(t, database, "session-current"); revokedAt != nil {
		t.Fatalf("current session revoked = %v, want nil", revokedAt)
	}
	if revokedAt := sessionRevokedAt(t, database, "session-other"); revokedAt == nil {
		t.Fatal("other session revoked_at = nil, want timestamp")
	}

	mustExec(t, database, `UPDATE auth_grants SET used_at = $1 WHERE user_id = $2 AND used_at IS NULL`, nowTimestamp, "user-reset")
	passwordResetGrant := seedAuthGrant(t, database, "password-reset-grant", "user-reset", "password-reset-grant-hash", nil)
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
	if usedAt := authGrantUsedAt(t, database, passwordResetGrant.ID); usedAt == nil {
		t.Fatal("password reset grant used_at = nil, want timestamp")
	}
	if revokedAt := sessionRevokedAt(t, database, "session-before-reset"); revokedAt == nil {
		t.Fatal("pre-reset session revoked_at = nil, want timestamp")
	}
	if _, err := repo.CompletePasswordReset(context.Background(), passwordResetGrant.TokenHash, "another-hash", resetSession, nowTimestamp); !errors.Is(err, repository.ErrAuthGrantNotFound) {
		t.Fatalf("CompletePasswordReset() reused error = %v, want ErrAuthGrantNotFound", err)
	}
}

func loginAttemptStatus(t *testing.T, database repositoryGetter, id string) string {
	t.Helper()

	var status string
	if err := database.GetContext(context.Background(), &status, `SELECT status FROM login_attempts WHERE id = $1`, id); err != nil {
		t.Fatalf("load login attempt status: %v", err)
	}

	return status
}

func tokenUsedAt(t *testing.T, database repositoryGetter, id string) *time.Time {
	t.Helper()

	var usedAt sql.NullString
	if err := database.GetContext(context.Background(), &usedAt, `SELECT used_at FROM tokens WHERE id = $1`, id); err != nil {
		t.Fatalf("load token used_at: %v", err)
	}
	if !usedAt.Valid {
		return nil
	}

	return parseRepositoryTimestamp(t, usedAt.String)
}

func authGrantUsedAt(t *testing.T, database repositoryGetter, id string) *time.Time {
	t.Helper()

	var usedAt sql.NullString
	if err := database.GetContext(context.Background(), &usedAt, `SELECT used_at FROM auth_grants WHERE id = $1`, id); err != nil {
		t.Fatalf("load auth grant used_at: %v", err)
	}
	if !usedAt.Valid {
		return nil
	}

	return parseRepositoryTimestamp(t, usedAt.String)
}

func sessionRevokedAt(t *testing.T, database repositoryGetter, id string) *time.Time {
	t.Helper()

	var revokedAt sql.NullString
	if err := database.GetContext(context.Background(), &revokedAt, `SELECT revoked_at FROM sessions WHERE id = $1`, id); err != nil {
		t.Fatalf("load session revoked_at: %v", err)
	}
	if !revokedAt.Valid {
		return nil
	}

	return parseRepositoryTimestamp(t, revokedAt.String)
}

func parseRepositoryTimestamp(t *testing.T, value string) *time.Time {
	t.Helper()

	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse repository timestamp %q: %v", value, err)
	}

	return &parsed
}

func userPasswordHash(t *testing.T, database repositoryGetter, id string) string {
	t.Helper()

	var passwordHash string
	if err := database.GetContext(context.Background(), &passwordHash, `SELECT password_hash FROM users WHERE id = $1`, id); err != nil {
		t.Fatalf("load user password_hash: %v", err)
	}

	return passwordHash
}
