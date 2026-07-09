//nolint:wsl_v5 // Service tests group setup, action, and assertions tightly for readability.
package service_test

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	testOAuthIdentityID = "identity-1"
	testOldGoogleEmail  = "old@gmail.com"
)

func TestAuthServiceLogin(t *testing.T) {
	t.Parallel()

	t.Run("normalizes email and returns verified password user", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "user@example.com", "correct-password", true)
		fixture.userRepo.users[user.ID] = user

		got, err := fixture.service.Login(context.Background(), "  USER@EXAMPLE.COM  ", "correct-password")
		if err != nil {
			t.Fatalf("Login() error = %v", err)
		}

		if got.ID != user.ID {
			t.Fatalf("Login() user ID = %q, want %q", got.ID, user.ID)
		}

		if fixture.userRepo.lastByLoginEmail != "user@example.com" {
			t.Fatalf("ByLoginEmail() email = %q, want normalized email", fixture.userRepo.lastByLoginEmail)
		}
	})

	t.Run("verified alias can password login to owning user", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "primary@example.com", "correct-password", true)
		fixture.userRepo.users[user.ID] = user
		fixture.userRepo.loginEmailOwners["alias@example.com"] = user.ID

		got, err := fixture.service.Login(context.Background(), "alias@example.com", "correct-password")
		if err != nil {
			t.Fatalf("Login() alias error = %v", err)
		}

		if got.ID != user.ID {
			t.Fatalf("Login() alias user ID = %q, want %q", got.ID, user.ID)
		}
	})

	t.Run("rejects unknown and wrong password as invalid credentials", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		if _, err := fixture.service.Login(context.Background(), "missing@example.com", "password"); !errors.Is(err, service.ErrInvalidCredentials) {
			t.Fatalf("Login() missing user error = %v, want ErrInvalidCredentials", err)
		}

		user := testUser(t, serviceTestUserID, "user@example.com", "correct-password", true)
		fixture.userRepo.users[user.ID] = user
		if _, err := fixture.service.Login(context.Background(), "user@example.com", "wrong-password"); !errors.Is(err, service.ErrInvalidCredentials) {
			t.Fatalf("Login() wrong password error = %v, want ErrInvalidCredentials", err)
		}
	})

	t.Run("rejects passwordless users", func(t *testing.T) {
		t.Parallel()

		passwordlessFixture := newAuthServiceFixture(t)
		passwordless := testUser(t, serviceTestUserID, "passwordless@example.com", "", true)
		passwordlessFixture.userRepo.users[passwordless.ID] = passwordless
		if _, err := passwordlessFixture.service.Login(context.Background(), passwordless.PrimaryEmail, "password"); !errors.Is(err, service.ErrPasswordlessAccount) {
			t.Fatalf("Login() passwordless error = %v, want ErrPasswordlessAccount", err)
		}
	})
}

func TestAuthServiceSessionLifecycle(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	start, err := fixture.service.CreateSession(context.Background(), serviceTestUserID, service.SessionRequestInfo{
		UserAgent: "test-agent",
		IPAddress: "203.0.113.10",
	})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	decoded, err := base64.RawURLEncoding.DecodeString(start.Token)
	if err != nil {
		t.Fatalf("CreateSession() token is not raw URL base64: %v", err)
	}

	if len(decoded) != 32 {
		t.Fatalf("CreateSession() decoded token length = %d, want 32", len(decoded))
	}

	if fixture.sessionRepo.created.TokenHash == "" || fixture.sessionRepo.created.TokenHash == start.Token {
		t.Fatalf("CreateSession() stored token hash = %q, want non-raw hash", fixture.sessionRepo.created.TokenHash)
	}

	if fixture.sessionRepo.created.UserID != serviceTestUserID ||
		fixture.sessionRepo.created.UserAgent != "test-agent" ||
		fixture.sessionRepo.created.IPAddress != "203.0.113.10" {
		t.Fatalf("CreateSession() stored session = %#v, want request user and metadata", fixture.sessionRepo.created)
	}
	if fixture.sessionRepo.created.RecentAuthVerifiedAt.IsZero() || !fixture.sessionRepo.created.RecentAuthVerifiedAt.Equal(fixture.sessionRepo.created.CreatedAt.Time) {
		t.Fatalf("CreateSession() RecentAuthVerifiedAt = %v, want created_at %v", fixture.sessionRepo.created.RecentAuthVerifiedAt, fixture.sessionRepo.created.CreatedAt)
	}

	verified, err := fixture.service.VerifySession(context.Background(), start.Token)
	if err != nil {
		t.Fatalf("VerifySession() error = %v", err)
	}

	if verified.ID != start.Session.ID || fixture.sessionRepo.lastTokenHash != fixture.sessionRepo.created.TokenHash {
		t.Fatalf("VerifySession() verified session %#v with token hash %q", verified, fixture.sessionRepo.lastTokenHash)
	}

	oldLastSeen := time.Now().Add(-2 * time.Hour)
	fixture.sessionRepo.sessionsByID[start.Session.ID].LastSeenAt = timestamp.From(oldLastSeen)
	fixture.sessionRepo.sessionsByHash[start.Session.TokenHash].LastSeenAt = timestamp.From(oldLastSeen)
	fixture.sessionRepo.updateStaleOK = true
	verified, err = fixture.service.VerifySession(context.Background(), start.Token)
	if err != nil {
		t.Fatalf("VerifySession() stale update error = %v", err)
	}

	if fixture.sessionRepo.lastSeenSessionID != start.Session.ID {
		t.Fatalf("UpdateLastSeenIfStale() session ID = %q, want %q", fixture.sessionRepo.lastSeenSessionID, start.Session.ID)
	}

	if !verified.LastSeenAt.After(oldLastSeen) {
		t.Fatalf("VerifySession() LastSeenAt = %v, want updated after %v", verified.LastSeenAt, oldLastSeen)
	}

	fixture.sessionRepo.updateStaleErr = errTemporaryWriteFailure
	if _, err := fixture.service.VerifySession(context.Background(), start.Token); err != nil {
		t.Fatalf("VerifySession() returned stale update error = %v, want nonfatal", err)
	}
}

func TestAuthServiceUserSessionManagement(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	now := timestamp.Now()
	fixture.sessionRepo.sessionsByID["session-owned"] = &model.Session{
		ID:                   "session-owned",
		UserID:               serviceTestUserID,
		TokenHash:            "hash-owned",
		CreatedAt:            now,
		LastSeenAt:           now,
		ExpiresAt:            timestamp.From(time.Now().Add(time.Hour)),
		RecentAuthVerifiedAt: now,
	}
	fixture.sessionRepo.sessionsByID["session-other"] = &model.Session{
		ID:                   "session-other",
		UserID:               "user-2",
		TokenHash:            "hash-other",
		CreatedAt:            now,
		LastSeenAt:           now,
		ExpiresAt:            timestamp.From(time.Now().Add(time.Hour)),
		RecentAuthVerifiedAt: now,
	}
	fixture.sessionRepo.sessionsByID["session-expired"] = &model.Session{
		ID:                   "session-expired",
		UserID:               serviceTestUserID,
		TokenHash:            "hash-expired",
		CreatedAt:            now,
		LastSeenAt:           now,
		ExpiresAt:            timestamp.From(time.Now().Add(-time.Hour)),
		RecentAuthVerifiedAt: now,
	}
	revokedAt := timestamp.Now()
	fixture.sessionRepo.sessionsByID["session-revoked"] = &model.Session{
		ID:                   "session-revoked",
		UserID:               serviceTestUserID,
		TokenHash:            "hash-revoked",
		CreatedAt:            now,
		LastSeenAt:           now,
		ExpiresAt:            timestamp.From(time.Now().Add(time.Hour)),
		RevokedAt:            &revokedAt,
		RecentAuthVerifiedAt: now,
	}

	sessions, err := fixture.service.ListUserSessions(context.Background(), serviceTestUserID)
	if err != nil {
		t.Fatalf("ListUserSessions() error = %v", err)
	}
	if fixture.sessionRepo.listUserID != serviceTestUserID {
		t.Fatalf("ListActiveByUser userID = %q, want %q", fixture.sessionRepo.listUserID, serviceTestUserID)
	}
	if len(sessions) != 1 || sessions[0].ID != "session-owned" {
		t.Fatalf("ListUserSessions() = %#v, want active owned session only", sessions)
	}

	if err := fixture.service.DeleteUserSession(context.Background(), serviceTestUserID, "session-other"); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("DeleteUserSession() wrong user error = %v, want ErrSessionNotFound", err)
	}
	if err := fixture.service.DeleteUserSession(context.Background(), serviceTestUserID, "session-owned"); err != nil {
		t.Fatalf("DeleteUserSession() error = %v", err)
	}
	if fixture.sessionRepo.lastDeletedID != "session-owned" || fixture.sessionRepo.lastDeletedUserID != serviceTestUserID {
		t.Fatalf("DeleteByIDAndUser call = id:%q user:%q, want owned session", fixture.sessionRepo.lastDeletedID, fixture.sessionRepo.lastDeletedUserID)
	}
}

func TestAuthServiceVerifySessionRejectsInvalidExpiredAndRevoked(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	if _, err := fixture.service.VerifySession(context.Background(), "not-base64"); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("VerifySession() malformed error = %v, want repository.ErrSessionNotFound", err)
	}

	start, err := fixture.service.CreateSession(context.Background(), serviceTestUserID, service.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() setup error = %v", err)
	}

	expired := cloneSession(fixture.sessionRepo.sessionsByHash[start.Session.TokenHash])
	expired.ExpiresAt = timestamp.From(time.Now().Add(-time.Minute))
	fixture.sessionRepo.sessionsByHash[start.Session.TokenHash] = expired
	if _, err := fixture.service.VerifySession(context.Background(), start.Token); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("VerifySession() expired error = %v, want repository.ErrSessionNotFound", err)
	}

	revokedAt := time.Now()
	revoked := cloneSession(expired)
	revoked.ExpiresAt = timestamp.From(time.Now().Add(time.Hour))
	revoked.RevokedAt = timestamp.Ptr(revokedAt)
	fixture.sessionRepo.sessionsByHash[start.Session.TokenHash] = revoked
	if _, err := fixture.service.VerifySession(context.Background(), start.Token); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("VerifySession() revoked error = %v, want repository.ErrSessionNotFound", err)
	}
}

func TestAuthServiceConfirmRecentAuthPasswordRefreshesOnlyCurrentSession(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "user@example.com", "correct-password", true)
	fixture.userRepo.users[user.ID] = user
	fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{ID: serviceTestSessionID, UserID: user.ID, TokenHash: "hash-1", RecentAuthVerifiedAt: timestamp.From(time.Now().Add(-time.Hour))}

	if err := fixture.service.ConfirmRecentAuthPassword(context.Background(), user.ID, serviceTestSessionID, "wrong-password"); !errors.Is(err, service.ErrInvalidCredentials) {
		t.Fatalf("ConfirmRecentAuthPassword() wrong password error = %v, want ErrInvalidCredentials", err)
	}
	if fixture.sessionRepo.recentAuthSessionID != "" {
		t.Fatalf("recent auth updated after wrong password for session %q", fixture.sessionRepo.recentAuthSessionID)
	}

	if err := fixture.service.ConfirmRecentAuthPassword(context.Background(), user.ID, serviceTestSessionID, "correct-password"); err != nil {
		t.Fatalf("ConfirmRecentAuthPassword() error = %v", err)
	}
	if fixture.sessionRepo.recentAuthSessionID != serviceTestSessionID || fixture.sessionRepo.recentAuthUserID != user.ID {
		t.Fatalf("recent auth update scoped to session/user = %q/%q", fixture.sessionRepo.recentAuthSessionID, fixture.sessionRepo.recentAuthUserID)
	}
}

func TestAuthServiceRecentAuthMagicLinkBindsCurrentUserAndSession(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "user@example.com", "", true)
	fixture.userRepo.users[user.ID] = user
	fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{ID: serviceTestSessionID, UserID: user.ID, TokenHash: "hash-1", RecentAuthVerifiedAt: timestamp.From(time.Now().Add(-time.Hour))}

	start, err := fixture.service.SendRecentAuthMagicLink(context.Background(), user.ID, serviceTestSessionID)
	if err != nil {
		t.Fatalf("SendRecentAuthMagicLink() error = %v", err)
	}
	if start.LoginAttemptID == "" || start.LoginAttemptSecret == "" {
		t.Fatalf("SendRecentAuthMagicLink() start = %#v, want login attempt credentials", start)
	}
	if len(fixture.email.recentAuthMagicLinkEmails) != 1 || fixture.email.recentAuthMagicLinkEmails[0].email != user.PrimaryEmail {
		t.Fatalf("recent auth emails = %#v, want current user email", fixture.email.recentAuthMagicLinkEmails)
	}
	if len(fixture.tokenRepo.tokens) != 0 {
		t.Fatalf("recent auth tokens = %#v, want login-attempt-backed magic link only", fixture.tokenRepo.tokens)
	}
	attempt := fixture.loginAttemptRepo.attempts[start.LoginAttemptID]
	if attempt == nil || attempt.Purpose != model.LoginAttemptPurposeRecentAuth || attempt.SessionID == nil || *attempt.SessionID != serviceTestSessionID {
		t.Fatalf("recent auth attempt = %#v, want session-bound recent-auth attempt", attempt)
	}

	if completion, err := fixture.service.CompleteLoginAttempt(context.Background(), start.LoginAttemptID, start.LoginAttemptSecret, user.ID, "wrong-session"); !errors.Is(err, service.ErrLoginAttemptMissing) || completion != nil {
		t.Fatalf("CompleteLoginAttempt() wrong session = %#v, %v; want ErrLoginAttemptMissing", completion, err)
	}

	rawToken := fixture.email.recentAuthMagicLinkEmails[0].token
	if err := fixture.service.CompleteRecentAuthMagicLink(context.Background(), rawToken); err != nil {
		t.Fatalf("CompleteRecentAuthMagicLink() error = %v", err)
	}
	status, err := fixture.service.LoginAttemptStatus(context.Background(), start.LoginAttemptID, start.LoginAttemptSecret)
	if err != nil {
		t.Fatalf("LoginAttemptStatus() recent auth error = %v", err)
	}
	if status != model.LoginAttemptStatusApproved {
		t.Fatalf("LoginAttemptStatus() recent auth = %q, want approved", status)
	}
	if fixture.sessionRepo.recentAuthSessionID != "" {
		t.Fatalf("recent auth updated before login attempt completion for %q", fixture.sessionRepo.recentAuthSessionID)
	}
	completion, err := fixture.service.CompleteLoginAttempt(context.Background(), start.LoginAttemptID, start.LoginAttemptSecret, user.ID, serviceTestSessionID)
	if err != nil {
		t.Fatalf("CompleteLoginAttempt() recent auth error = %v", err)
	}
	if completion.Purpose != model.LoginAttemptPurposeRecentAuth || completion.UserID != user.ID {
		t.Fatalf("CompleteLoginAttempt() recent auth completion = %#v, want recent-auth user", completion)
	}
	if fixture.sessionRepo.recentAuthSessionID != serviceTestSessionID || fixture.sessionRepo.recentAuthUserID != user.ID {
		t.Fatalf("recent auth update scoped to session/user = %q/%q", fixture.sessionRepo.recentAuthSessionID, fixture.sessionRepo.recentAuthUserID)
	}
}

func TestAuthServiceRecentAuthOAuthRequiresExistingCurrentUserIdentity(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{ID: serviceTestSessionID, UserID: serviceTestUserID, TokenHash: "hash-1", RecentAuthVerifiedAt: timestamp.From(time.Now().Add(-time.Hour))}
	input := service.OAuthIdentityInput{
		Provider:              model.OAuthProviderGoogle,
		ProviderSubject:       "subject-1",
		ProviderEmail:         "user@gmail.com",
		ProviderEmailVerified: true,
	}

	if err := fixture.service.StartRecentAuthOAuth(context.Background(), serviceTestUserID, model.OAuthProviderGoogle); !errors.Is(err, service.ErrOAuthIdentityNotLinked) {
		t.Fatalf("StartRecentAuthOAuth() missing provider error = %v, want ErrOAuthIdentityNotLinked", err)
	}
	if err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); !errors.Is(err, service.ErrOAuthIdentityNotLinked) {
		t.Fatalf("CompleteRecentAuthOAuth() missing subject error = %v, want ErrOAuthIdentityNotLinked", err)
	}

	fixture.identityRepo.identities["identity-other"] = &model.AuthIdentity{ID: "identity-other", UserID: "other-user", Provider: model.OAuthProviderGoogle, ProviderSubject: "subject-1", ProviderEmail: "other@gmail.com"}
	if err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); !errors.Is(err, service.ErrOAuthIdentityNotLinked) {
		t.Fatalf("CompleteRecentAuthOAuth() wrong account error = %v, want ErrOAuthIdentityNotLinked", err)
	}
	if fixture.sessionRepo.recentAuthSessionID != "" {
		t.Fatalf("recent auth updated after wrong oauth account for %q", fixture.sessionRepo.recentAuthSessionID)
	}

	fixture.identityRepo.identities = map[string]*model.AuthIdentity{
		testOAuthIdentityID: {ID: testOAuthIdentityID, UserID: serviceTestUserID, Provider: model.OAuthProviderGoogle, ProviderSubject: "subject-1", ProviderEmail: testOldGoogleEmail},
	}
	if err := fixture.service.StartRecentAuthOAuth(context.Background(), serviceTestUserID, model.OAuthProviderGoogle); err != nil {
		t.Fatalf("StartRecentAuthOAuth() connected provider error = %v", err)
	}
	if err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); err != nil {
		t.Fatalf("CompleteRecentAuthOAuth() error = %v", err)
	}
	if fixture.identityRepo.markedID != testOAuthIdentityID || fixture.sessionRepo.recentAuthSessionID != serviceTestSessionID {
		t.Fatalf("oauth recent auth marked/updated = %q/%q, want identity and current session", fixture.identityRepo.markedID, fixture.sessionRepo.recentAuthSessionID)
	}
	if len(fixture.identityRepo.identities) != 1 {
		t.Fatalf("identity count = %d, want no provisioning/linking", len(fixture.identityRepo.identities))
	}

	fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail = testOldGoogleEmail
	fixture.identityRepo.markedID = ""
	fixture.sessionRepo.recentAuthSessionID = ""
	input.ProviderEmail = "changed@gmail.com"
	input.ProviderEmailVerified = false
	if err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); err != nil {
		t.Fatalf("CompleteRecentAuthOAuth() unverified existing identity error = %v", err)
	}
	if fixture.identityRepo.markedID != testOAuthIdentityID || fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail != testOldGoogleEmail {
		t.Fatalf(
			"CompleteRecentAuthOAuth() marked/email = %q/%q, want marked identity and unchanged provider email",
			fixture.identityRepo.markedID,
			fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail,
		)
	}

	fixture.identityRepo.markedID = ""
	input.ProviderEmailVerified = true
	if err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); err != nil {
		t.Fatalf("CompleteRecentAuthOAuth() verified changed email error = %v", err)
	}
	if fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail != "changed@gmail.com" {
		t.Fatalf("CompleteRecentAuthOAuth() provider email = %q, want refreshed verified email", fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail)
	}
}

func TestAuthServiceEmailChangeFlow(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "old@example.com", "password", true)
	fixture.userRepo.users[user.ID] = user
	fixture.profileRepo.profiles[user.ID] = &model.Profile{UserID: user.ID, Name: serviceTestDisplayName}

	if err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, user.PrimaryEmail); !errors.Is(err, service.ErrEmailAlreadySet) {
		t.Fatalf("RequestEmailChange() same email error = %v, want ErrEmailAlreadySet", err)
	}

	duplicate := testUser(t, "user-2", serviceTestNewEmail, "password", true)
	fixture.userRepo.users[duplicate.ID] = duplicate
	if err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, duplicate.PrimaryEmail); !errors.Is(err, service.ErrEmailAlreadyExists) {
		t.Fatalf("RequestEmailChange() duplicate error = %v, want ErrEmailAlreadyExists", err)
	}
	delete(fixture.userRepo.users, duplicate.ID)

	verifiedAt := timestamp.Now()
	fixture.userEmailRepo.emails[serviceTestNewEmail] = &model.UserEmail{
		ID:        "other-alias",
		UserID:    duplicate.ID,
		Email:     serviceTestNewEmail,
		CreatedAt: verifiedAt,
		UpdatedAt: verifiedAt,
	}
	if err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, serviceTestNewEmail); !errors.Is(err, service.ErrEmailAlreadyExists) {
		t.Fatalf("RequestEmailChange() duplicate alias error = %v, want ErrEmailAlreadyExists", err)
	}
	delete(fixture.userEmailRepo.emails, serviceTestNewEmail)
	fixture.userEmailRepo.emails[user.PrimaryEmail] = &model.UserEmail{
		ID:        "old-primary",
		UserID:    user.ID,
		Email:     user.PrimaryEmail,
		CreatedAt: verifiedAt,
		UpdatedAt: verifiedAt,
	}

	if err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, serviceTestNewEmail); err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}

	updated := fixture.userRepo.users[user.ID]
	if updated.PendingEmail == nil || *updated.PendingEmail != serviceTestNewEmail {
		t.Fatalf("RequestEmailChange() pending email = %v, want %s", updated.PendingEmail, serviceTestNewEmail)
	}

	if len(fixture.tokenRepo.deleted) != 0 {
		t.Fatalf("RequestEmailChange() separate token deletes = %#v, want transaction-owned replacement", fixture.tokenRepo.deleted)
	}

	if len(fixture.tokenRepo.tokens) != 1 || fixture.tokenRepo.tokens[0].Type != model.TokenTypeEmailChange {
		t.Fatalf("RequestEmailChange() tokens = %#v, want one email-change token", fixture.tokenRepo.tokens)
	}
	if fixture.tokenRepo.tokens[0].SessionID == nil || *fixture.tokenRepo.tokens[0].SessionID != serviceTestSessionID {
		t.Fatalf("RequestEmailChange() token session = %v, want %s", fixture.tokenRepo.tokens[0].SessionID, serviceTestSessionID)
	}
	if fixture.authRepo.requestedEmailChangeUserID != user.ID ||
		fixture.authRepo.requestedEmailChangeSessionID != serviceTestSessionID ||
		fixture.authRepo.requestedEmailChangeEmail != serviceTestNewEmail ||
		fixture.authRepo.requestedEmailChangeHash == "" {
		t.Fatalf("RequestEmailChange() transaction input = user:%q session:%q email:%q hash:%q",
			fixture.authRepo.requestedEmailChangeUserID,
			fixture.authRepo.requestedEmailChangeSessionID,
			fixture.authRepo.requestedEmailChangeEmail,
			fixture.authRepo.requestedEmailChangeHash,
		)
	}

	if len(fixture.email.emailVerifications) != 1 || fixture.email.emailVerifications[0].userName != serviceTestDisplayName {
		t.Fatalf("RequestEmailChange() verification emails = %#v, want named verification", fixture.email.emailVerifications)
	}

	if _, err := fixture.service.VerifyEmailChange(context.Background(), user.ID, "wrong-session", fixture.email.emailVerifications[0].token); !errors.Is(err, service.ErrEmailChangeSessionRequired) {
		t.Fatalf("VerifyEmailChange() wrong session error = %v, want ErrEmailChangeSessionRequired", err)
	}

	verified, err := fixture.service.VerifyEmailChange(context.Background(), user.ID, serviceTestSessionID, fixture.email.emailVerifications[0].token)
	if err != nil {
		t.Fatalf("VerifyEmailChange() error = %v", err)
	}

	if verified.PrimaryEmail != serviceTestNewEmail || verified.PendingEmail != nil {
		t.Fatalf("VerifyEmailChange() user = %#v, want primary email moved and pending cleared", verified)
	}
	if fixture.userEmailRepo.emails["old@example.com"] == nil || fixture.userEmailRepo.emails[serviceTestNewEmail] == nil {
		t.Fatalf("VerifyEmailChange() emails = %#v, want old primary alias and new primary alias", fixture.userEmailRepo.emails)
	}
}

func TestAuthServiceVerifyEmailChangeRequiresPendingEmail(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "old@example.com", "password", true)
	fixture.userRepo.users[user.ID] = user
	if err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, serviceTestNewEmail); err != nil {
		t.Fatalf("RequestEmailChange() setup error = %v", err)
	}

	stored := fixture.userRepo.users[user.ID]
	stored.PendingEmail = nil
	_, err := fixture.service.VerifyEmailChange(context.Background(), user.ID, serviceTestSessionID, fixture.email.emailVerifications[0].token)
	if !errors.Is(err, service.ErrPendingEmailMissing) {
		t.Fatalf("VerifyEmailChange() missing pending error = %v, want ErrPendingEmailMissing", err)
	}
}

func TestAuthServiceMagicLinkFlow(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "user@example.com", "", false)
	fixture.userRepo.users[user.ID] = user

	start, err := fixture.service.SendMagicLink(context.Background(), user.PrimaryEmail)
	if err != nil {
		t.Fatalf("SendMagicLink() existing user error = %v", err)
	}

	if start.LoginAttemptID == "" || start.LoginAttemptSecret == "" {
		t.Fatalf("SendMagicLink() start = %#v, want login attempt credentials", start)
	}

	if len(fixture.tokenRepo.tokens) != 0 || fixture.authRepo.provisionedUser != nil {
		t.Fatalf("SendMagicLink() tokens/provisioned = %#v/%#v, want pending attempt only", fixture.tokenRepo.tokens, fixture.authRepo.provisionedUser)
	}

	if len(fixture.email.magicLinkEmails) != 1 || fixture.email.magicLinkEmails[0].email != user.PrimaryEmail {
		t.Fatalf("SendMagicLink() emails = %#v, want one magic link email", fixture.email.magicLinkEmails)
	}

	status, err := fixture.service.LoginAttemptStatus(context.Background(), start.LoginAttemptID, start.LoginAttemptSecret)
	if err != nil {
		t.Fatalf("LoginAttemptStatus() error = %v", err)
	}

	if status != model.LoginAttemptStatusPending {
		t.Fatalf("LoginAttemptStatus() = %q, want pending", status)
	}

	verified, err := fixture.service.VerifyMagicLink(context.Background(), fixture.email.magicLinkEmails[0].token)
	if err != nil {
		t.Fatalf("VerifyMagicLink() error = %v", err)
	}

	if verified.ID != user.ID {
		t.Fatalf("VerifyMagicLink() user = %#v, want existing user", verified)
	}

	completion, err := fixture.service.CompleteLoginAttempt(context.Background(), start.LoginAttemptID, start.LoginAttemptSecret, "", "")
	if err != nil {
		t.Fatalf("CompleteLoginAttempt() error = %v", err)
	}

	if completion.Purpose != model.LoginAttemptPurposeSignIn || completion.UserID != user.ID {
		t.Fatalf("CompleteLoginAttempt() completion = %#v, want sign-in user %q", completion, user.ID)
	}
}

func TestAuthServiceMagicLinkUsesVerifiedAliasOwner(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "primary@example.com", "", true)
	fixture.userRepo.users[user.ID] = user
	verifiedAt := timestamp.Now()
	fixture.userEmailRepo.emails["alias@example.com"] = &model.UserEmail{
		ID:        "alias-email",
		UserID:    user.ID,
		Email:     "alias@example.com",
		CreatedAt: verifiedAt,
		UpdatedAt: verifiedAt,
	}

	start, err := fixture.service.SendMagicLink(context.Background(), "alias@example.com")
	if err != nil {
		t.Fatalf("SendMagicLink() alias error = %v", err)
	}
	if fixture.authRepo.provisionedUser != nil {
		t.Fatalf("SendMagicLink() provisioned user = %#v, want existing alias owner", fixture.authRepo.provisionedUser)
	}
	if len(fixture.email.magicLinkEmails) != 1 || fixture.email.magicLinkEmails[0].email != "alias@example.com" {
		t.Fatalf("SendMagicLink() emails = %#v, want alias email", fixture.email.magicLinkEmails)
	}

	verified, err := fixture.service.VerifyMagicLink(context.Background(), fixture.email.magicLinkEmails[0].token)
	if err != nil {
		t.Fatalf("VerifyMagicLink() alias error = %v", err)
	}
	if verified.ID != user.ID {
		t.Fatalf("VerifyMagicLink() user ID = %q, want alias owner %q", verified.ID, user.ID)
	}

	completion, err := fixture.service.CompleteLoginAttempt(context.Background(), start.LoginAttemptID, start.LoginAttemptSecret, "", "")
	if err != nil {
		t.Fatalf("CompleteLoginAttempt() alias error = %v", err)
	}
	if completion.UserID != user.ID {
		t.Fatalf("CompleteLoginAttempt() user ID = %q, want alias owner %q", completion.UserID, user.ID)
	}
}

func TestAuthServiceMagicLinkProvisionNewUser(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	start, err := fixture.service.SendMagicLink(context.Background(), serviceTestNewEmail)
	if err != nil {
		t.Fatalf("SendMagicLink() new user error = %v", err)
	}
	if fixture.authRepo.provisionedUser != nil || len(fixture.tokenRepo.tokens) != 0 {
		t.Fatalf("SendMagicLink() provisioned/tokens = %#v/%#v, want pending attempt only", fixture.authRepo.provisionedUser, fixture.tokenRepo.tokens)
	}

	verified, err := fixture.service.VerifyMagicLink(context.Background(), fixture.email.magicLinkEmails[0].token)
	if err != nil {
		t.Fatalf("VerifyMagicLink() new user error = %v", err)
	}

	if fixture.authRepo.provisionedUser == nil || fixture.authRepo.provisionedUser.PrimaryEmail != serviceTestNewEmail {
		t.Fatalf("VerifyMagicLink() provisioned user = %#v, want new passwordless user", fixture.authRepo.provisionedUser)
	}

	if fixture.authRepo.provisionedPrimaryEmail == nil ||
		fixture.authRepo.provisionedPrimaryEmail.Email != serviceTestNewEmail {
		t.Fatalf("VerifyMagicLink() primary email = %#v, want primary email row", fixture.authRepo.provisionedPrimaryEmail)
	}

	if fixture.authRepo.provisionedProfile == nil || fixture.authRepo.provisionedProfile.Name != "" {
		t.Fatalf("VerifyMagicLink() profile = %#v, want empty onboarding profile", fixture.authRepo.provisionedProfile)
	}

	if fixture.authRepo.provisionedSubscription == nil ||
		fixture.authRepo.provisionedSubscription.PlanID != model.SubscriptionPlanFree ||
		fixture.authRepo.provisionedSubscription.Status != model.SubscriptionStatusActive {
		t.Fatalf("VerifyMagicLink() subscription = %#v, want active free subscription", fixture.authRepo.provisionedSubscription)
	}

	completion, err := fixture.service.CompleteLoginAttempt(context.Background(), start.LoginAttemptID, start.LoginAttemptSecret, "", "")
	if err != nil {
		t.Fatalf("CompleteLoginAttempt() new user error = %v", err)
	}
	if completion.UserID != verified.ID {
		t.Fatalf("CompleteLoginAttempt() user ID = %q, want %q", completion.UserID, verified.ID)
	}
}

func TestAuthServiceLoginAttemptErrors(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	if _, err := fixture.service.LoginAttemptStatus(context.Background(), "", "secret"); !errors.Is(err, service.ErrLoginAttemptMissing) {
		t.Fatalf("LoginAttemptStatus() missing id error = %v, want ErrLoginAttemptMissing", err)
	}

	if _, err := fixture.service.CompleteLoginAttempt(context.Background(), "missing", "secret", "", ""); !errors.Is(err, service.ErrLoginAttemptMissing) {
		t.Fatalf("CompleteLoginAttempt() missing attempt error = %v, want ErrLoginAttemptMissing", err)
	}
}

func TestAuthServicePasswordResetFlow(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	if err := fixture.service.SendForgotPasswordLink(context.Background(), "missing@example.com"); !errors.Is(err, service.ErrForgotPasswordUserNotFound) {
		t.Fatalf("SendForgotPasswordLink() missing user error = %v, want ErrForgotPasswordUserNotFound", err)
	}

	passwordless := testUser(t, serviceTestUserID, "passwordless@example.com", "", true)
	fixture.userRepo.users[passwordless.ID] = passwordless
	if err := fixture.service.SendForgotPasswordLink(context.Background(), passwordless.PrimaryEmail); !errors.Is(err, service.ErrForgotPasswordPasswordlessAccount) {
		t.Fatalf("SendForgotPasswordLink() passwordless error = %v, want ErrForgotPasswordPasswordlessAccount", err)
	}

	user := testUser(t, "user-2", "user@example.com", "old-password", true)
	fixture.userRepo.users[user.ID] = user
	if err := fixture.service.SendForgotPasswordLink(context.Background(), user.PrimaryEmail); err != nil {
		t.Fatalf("SendForgotPasswordLink() error = %v", err)
	}
	if fixture.userRepo.lastByLoginEmail != user.PrimaryEmail {
		t.Fatalf("SendForgotPasswordLink() ByLoginEmail email = %q, want %q", fixture.userRepo.lastByLoginEmail, user.PrimaryEmail)
	}

	if len(fixture.tokenRepo.tokens) != 1 || fixture.tokenRepo.tokens[0].Type != model.TokenTypeForgotPassword {
		t.Fatalf("SendForgotPasswordLink() tokens = %#v, want forgot-password token", fixture.tokenRepo.tokens)
	}
	if len(fixture.tokenRepo.replaced) != 1 || len(fixture.tokenRepo.deleted) != 0 {
		t.Fatalf("SendForgotPasswordLink() token replacement=%#v deletes=%#v, want atomic replacement only", fixture.tokenRepo.replaced, fixture.tokenRepo.deleted)
	}

	if len(fixture.email.forgotPasswordEmails) != 1 {
		t.Fatalf("SendForgotPasswordLink() emails = %#v, want one reset email", fixture.email.forgotPasswordEmails)
	}

	start, err := fixture.service.VerifyForgotPassword(context.Background(), fixture.email.forgotPasswordEmails[0].token)
	if err != nil {
		t.Fatalf("VerifyForgotPassword() error = %v", err)
	}

	if start.GrantSecret == "" || fixture.authRepo.grant == nil || fixture.authRepo.grant.Type != model.AuthGrantTypePasswordReset {
		t.Fatalf("VerifyForgotPassword() start = %#v grant = %#v, want password reset grant", start, fixture.authRepo.grant)
	}

	completion, err := fixture.service.ResetPassword(context.Background(), start.GrantSecret, "new-password", service.SessionRequestInfo{
		UserAgent: "reset-agent",
		IPAddress: "203.0.113.20",
	})
	if err != nil {
		t.Fatalf("ResetPassword() error = %v", err)
	}

	if completion.UserID != serviceTestUserID || completion.SessionStart.Token == "" {
		t.Fatalf("ResetPassword() completion = %#v, want user ID and session token", completion)
	}

	if fixture.authRepo.resetSession == nil ||
		fixture.authRepo.resetSession.UserAgent != "reset-agent" ||
		fixture.authRepo.resetSession.IPAddress != "203.0.113.20" ||
		fixture.authRepo.resetPasswordHash == "" ||
		strings.Contains(fixture.authRepo.resetPasswordHash, "new-password") {
		t.Fatalf("CompletePasswordReset() session/hash = %#v/%q, want reset metadata and hashed password", fixture.authRepo.resetSession, fixture.authRepo.resetPasswordHash)
	}
}

func TestAuthServiceVerifyForgotPasswordMapsMissingToken(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	fixture.authRepo.consumeGrantErr = repository.ErrTokenNotFound
	if _, err := fixture.service.VerifyForgotPassword(context.Background(), "missing-token"); !errors.Is(err, service.ErrInvalidVerifyToken) {
		t.Fatalf("VerifyForgotPassword() error = %v, want ErrInvalidVerifyToken", err)
	}

	fixture.authRepo.consumeGrantErr = nil
	fixture.authRepo.completePasswordResetErr = repository.ErrAuthGrantNotFound
	if _, err := fixture.service.ResetPassword(context.Background(), "missing-grant", "new-password", service.SessionRequestInfo{}); !errors.Is(err, service.ErrInvalidVerifyToken) {
		t.Fatalf("ResetPassword() error = %v, want ErrInvalidVerifyToken", err)
	}
}

//nolint:gocognit // Grouped subtests cover one auth-management surface with shared setup patterns.
func TestAuthServicePasswordAndOAuthManagement(t *testing.T) {
	t.Parallel()

	t.Run("set password rejects existing password and updates passwordless user", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		withPassword := testUser(t, serviceTestUserID, "user@example.com", "password", true)
		fixture.userRepo.users[withPassword.ID] = withPassword
		if err := fixture.service.SetPassword(context.Background(), withPassword.ID, "new-password"); !errors.Is(err, service.ErrPasswordAlreadySet) {
			t.Fatalf("SetPassword() existing password error = %v, want ErrPasswordAlreadySet", err)
		}

		passwordless := testUser(t, "user-2", "passwordless@example.com", "", true)
		fixture.userRepo.users[passwordless.ID] = passwordless
		if err := fixture.service.SetPassword(context.Background(), passwordless.ID, "new-password"); err != nil {
			t.Fatalf("SetPassword() passwordless error = %v", err)
		}

		updated := fixture.userRepo.users[passwordless.ID]
		if !updated.HasPasswordConfigured() {
			t.Fatal("SetPassword() did not configure password hash")
		}
	})

	t.Run("remove password preserves magic-link fallback", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "user@example.com", "password", false)
		fixture.userRepo.users[user.ID] = user

		updated, err := fixture.service.RemovePassword(context.Background(), user.ID)
		if err != nil {
			t.Fatalf("RemovePassword() error = %v", err)
		}

		if updated.HasPasswordConfigured() {
			t.Fatal("RemovePassword() kept password hash, want passwordless user")
		}
	})

	t.Run("connect oauth validates input recent auth and duplicates", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		fixture.userRepo.users[serviceTestUserID] = testUser(t, serviceTestUserID, "user@example.com", "password", true)
		fixture.profileRepo.profiles[serviceTestUserID] = &model.Profile{UserID: serviceTestUserID, Name: serviceTestDisplayName}

		input := service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGoogle,
			ProviderSubject:       "google-subject",
			ProviderEmail:         "user@gmail.com",
			ProviderEmailVerified: true,
		}

		if err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, "", input); !errors.Is(err, service.ErrRecentAuthRequired) {
			t.Fatalf("ConnectOAuthIdentity() no recent auth error = %v, want ErrRecentAuthRequired", err)
		}

		fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{ID: serviceTestSessionID, UserID: serviceTestUserID, CreatedAt: timestamp.Now(), ExpiresAt: timestamp.From(time.Now().Add(time.Hour)), RecentAuthVerifiedAt: timestamp.Now()}
		if err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, serviceTestSessionID, service.OAuthIdentityInput{Provider: model.OAuthProviderGoogle, ProviderSubject: "subject", ProviderEmail: "user@gmail.com"}); !errors.Is(err, service.ErrEmailNotVerified) {
			t.Fatalf("ConnectOAuthIdentity() unverified email error = %v, want ErrEmailNotVerified", err)
		}

		if err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, serviceTestSessionID, service.OAuthIdentityInput{Provider: model.OAuthProviderGoogle, ProviderSubject: "subject"}); !errors.Is(err, service.ErrEmailNotVerified) {
			t.Fatalf("ConnectOAuthIdentity() missing verified email error = %v, want ErrEmailNotVerified", err)
		}

		if err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, serviceTestSessionID, input); err != nil {
			t.Fatalf("ConnectOAuthIdentity() error = %v", err)
		}

		if len(fixture.identityRepo.identities) != 1 || len(fixture.email.oauthConnected) != 1 {
			t.Fatalf("ConnectOAuthIdentity() identities/emails = %d/%#v, want one identity and notification", len(fixture.identityRepo.identities), fixture.email.oauthConnected)
		}
		if fixture.authRepo.connectedEmail == nil || fixture.authRepo.connectedEmail.Email != input.ProviderEmail || fixture.authRepo.connectedEmail.UserID != serviceTestUserID {
			t.Fatalf("ConnectOAuthIdentity() connected email = %#v, want provider email alias for current user", fixture.authRepo.connectedEmail)
		}

		if err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, serviceTestSessionID, input); !errors.Is(err, service.ErrOAuthProviderAlreadyConnected) {
			t.Fatalf("ConnectOAuthIdentity() duplicate provider error = %v, want ErrOAuthProviderAlreadyConnected", err)
		}
	})

	t.Run("connect oauth rejects provider email owned by another user", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		now := timestamp.Now()
		fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{ID: serviceTestSessionID, UserID: serviceTestUserID, CreatedAt: now, ExpiresAt: now.Add(time.Hour), RecentAuthVerifiedAt: now}
		fixture.userEmailRepo.emails["linked@gmail.com"] = &model.UserEmail{
			ID:        "other-linked-email",
			UserID:    "other-user",
			Email:     "linked@gmail.com",
			CreatedAt: now,
			UpdatedAt: now,
		}

		err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, serviceTestSessionID, service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGoogle,
			ProviderSubject:       "subject-1",
			ProviderEmail:         "linked@gmail.com",
			ProviderEmailVerified: true,
		})
		if !errors.Is(err, service.ErrEmailAlreadyLinked) {
			t.Fatalf("ConnectOAuthIdentity() error = %v, want ErrEmailAlreadyLinked", err)
		}
		if len(fixture.identityRepo.identities) != 0 || fixture.authRepo.connectedIdentity != nil {
			t.Fatalf("ConnectOAuthIdentity() identity = %#v/%#v, want no linked identity", fixture.identityRepo.identities, fixture.authRepo.connectedIdentity)
		}
	})

	t.Run("disconnect oauth is idempotent and preserves magic-link fallback", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		if err := fixture.service.DisconnectOAuthIdentity(context.Background(), serviceTestUserID, model.OAuthProviderGitHub); err != nil {
			t.Fatalf("DisconnectOAuthIdentity() missing identity error = %v, want idempotent nil", err)
		}

		user := testUser(t, serviceTestUserID, "user@example.com", "", false)
		fixture.userRepo.users[user.ID] = user
		fixture.identityRepo.identities[testOAuthIdentityID] = &model.AuthIdentity{
			ID:              testOAuthIdentityID,
			UserID:          user.ID,
			Provider:        model.OAuthProviderGoogle,
			ProviderSubject: "subject",
			ProviderEmail:   "user@gmail.com",
		}
		if err := fixture.service.DisconnectOAuthIdentity(context.Background(), user.ID, model.OAuthProviderGoogle); err != nil {
			t.Fatalf("DisconnectOAuthIdentity() linked identity error = %v", err)
		}

		if fixture.identityRepo.deletedProvider != model.OAuthProviderGoogle {
			t.Fatalf("DeleteByUserProvider() provider = %q, want google", fixture.identityRepo.deletedProvider)
		}
	})
}

func TestAuthServiceAuthenticateOAuthAndSignInMethods(t *testing.T) {
	t.Parallel()

	testAuthenticateOAuthExistingIdentityRefreshesEmail(t)
	testAuthenticateOAuthExistingIdentityKeepsUnverifiedEmail(t)
	testAuthenticateOAuthExistingEmailWithoutIdentity(t)
	testAuthenticateOAuthNewAccountProvisioning(t)
	testAuthenticateOAuthRejectsUnverifiedProviderEmail(t)
	testAuthenticateOAuthRejectsSubjectOnlyIdentity(t)
	testSignInMethodsReportAvailableMethods(t)
}

func testAuthenticateOAuthExistingIdentityRefreshesEmail(t *testing.T) {
	t.Helper()

	t.Run("existing identity marks used and returns linked user", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "user@example.com", "", true)
		fixture.userRepo.users[user.ID] = user
		fixture.identityRepo.identities[testOAuthIdentityID] = &model.AuthIdentity{
			ID:              testOAuthIdentityID,
			UserID:          user.ID,
			Provider:        model.OAuthProviderGoogle,
			ProviderSubject: "subject",
			ProviderEmail:   testOldGoogleEmail,
		}

		got, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGoogle,
			ProviderSubject:       "subject",
			ProviderEmail:         "new@gmail.com",
			ProviderEmailVerified: true,
		})
		if err != nil {
			t.Fatalf("AuthenticateOAuth() error = %v", err)
		}

		if got.ID != user.ID || fixture.identityRepo.markedID != testOAuthIdentityID || fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail != "new@gmail.com" {
			t.Fatalf(
				"AuthenticateOAuth() user/marked/email = %q/%q/%q, want linked user and refreshed identity email",
				got.ID,
				fixture.identityRepo.markedID,
				fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail,
			)
		}
	})
}

func testAuthenticateOAuthExistingIdentityKeepsUnverifiedEmail(t *testing.T) {
	t.Helper()

	t.Run("existing identity with unverified email still returns linked user without refreshing email", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "user@example.com", "", true)
		fixture.userRepo.users[user.ID] = user
		fixture.identityRepo.identities[testOAuthIdentityID] = &model.AuthIdentity{
			ID:              testOAuthIdentityID,
			UserID:          user.ID,
			Provider:        model.OAuthProviderGoogle,
			ProviderSubject: "subject",
			ProviderEmail:   testOldGoogleEmail,
		}

		got, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGoogle,
			ProviderSubject:       "subject",
			ProviderEmail:         "new@gmail.com",
			ProviderEmailVerified: false,
		})
		if err != nil {
			t.Fatalf("AuthenticateOAuth() unverified existing identity error = %v", err)
		}

		if got.ID != user.ID || fixture.identityRepo.markedID != testOAuthIdentityID || fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail != testOldGoogleEmail {
			t.Fatalf(
				"AuthenticateOAuth() user/marked/email = %q/%q/%q, want linked user and unchanged identity email",
				got.ID,
				fixture.identityRepo.markedID,
				fixture.identityRepo.identities[testOAuthIdentityID].ProviderEmail,
			)
		}
	})
}

func testAuthenticateOAuthExistingEmailWithoutIdentity(t *testing.T) {
	t.Helper()

	t.Run("existing email without identity is not linked", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "user@example.com", "", true)
		fixture.userRepo.users[user.ID] = user
		_, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGoogle,
			ProviderSubject:       "subject",
			ProviderEmail:         user.PrimaryEmail,
			ProviderEmailVerified: true,
		})
		if !errors.Is(err, service.ErrOAuthIdentityNotLinked) {
			t.Fatalf("AuthenticateOAuth() error = %v, want ErrOAuthIdentityNotLinked", err)
		}
	})
}

func testAuthenticateOAuthNewAccountProvisioning(t *testing.T) {
	t.Helper()

	t.Run("new oauth account provisions user profile subscription and identity", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGitHub,
			ProviderSubject:       "github-subject",
			ProviderEmail:         serviceTestNewEmail,
			ProviderEmailVerified: true,
		})
		if err != nil {
			t.Fatalf("AuthenticateOAuth() new user error = %v", err)
		}

		if user.PrimaryEmail != serviceTestNewEmail || fixture.authRepo.provisionedIdentity == nil || fixture.authRepo.provisionedSubscription.PlanID != model.SubscriptionPlanFree {
			t.Fatalf("AuthenticateOAuth() user/identity/sub = %#v/%#v/%#v, want provisioned OAuth account", user, fixture.authRepo.provisionedIdentity, fixture.authRepo.provisionedSubscription)
		}
		if fixture.authRepo.provisionedPrimaryEmail == nil ||
			fixture.authRepo.provisionedPrimaryEmail.Email != serviceTestNewEmail {
			t.Fatalf("AuthenticateOAuth() primary email = %#v, want primary email row", fixture.authRepo.provisionedPrimaryEmail)
		}
	})
}

func testAuthenticateOAuthRejectsUnverifiedProviderEmail(t *testing.T) {
	t.Helper()

	t.Run("new oauth account rejects unverified provider email", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		_, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGitHub,
			ProviderSubject:       "github-subject",
			ProviderEmail:         serviceTestNewEmail,
			ProviderEmailVerified: false,
		})
		if !errors.Is(err, service.ErrEmailNotVerified) {
			t.Fatalf("AuthenticateOAuth() unverified new account error = %v, want ErrEmailNotVerified", err)
		}
		if fixture.authRepo.provisionedIdentity != nil {
			t.Fatalf("provisioned identity = %#v, want no provisioning", fixture.authRepo.provisionedIdentity)
		}
	})
}

func testAuthenticateOAuthRejectsSubjectOnlyIdentity(t *testing.T) {
	t.Helper()

	t.Run("new oauth account rejects subject only identity", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		_, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
			Provider:        model.OAuthProviderGitHub,
			ProviderSubject: "github-subject",
		})
		if !errors.Is(err, service.ErrEmailNotVerified) {
			t.Fatalf("AuthenticateOAuth() subject-only new account error = %v, want ErrEmailNotVerified", err)
		}
		if fixture.authRepo.provisionedIdentity != nil {
			t.Fatalf("provisioned identity = %#v, want no provisioning", fixture.authRepo.provisionedIdentity)
		}
	})
}

func testSignInMethodsReportAvailableMethods(t *testing.T) {
	t.Helper()

	t.Run("sign-in methods report password magic link and oauth identities", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "user@example.com", "password", true)
		fixture.userRepo.users[user.ID] = user
		fixture.identityRepo.identities[testOAuthIdentityID] = &model.AuthIdentity{ID: testOAuthIdentityID, UserID: user.ID, Provider: model.OAuthProviderGoogle}

		methods, err := fixture.service.SignInMethods(context.Background(), user.ID)
		if err != nil {
			t.Fatalf("SignInMethods() error = %v", err)
		}

		if !methods.Password.Enabled || methods.MagicLink.Email != user.PrimaryEmail || len(methods.OAuthIdentities) != 1 {
			t.Fatalf("SignInMethods() = %#v, want password, magic link, and one OAuth identity", methods)
		}
	})
}

func TestAuthServiceOAuthCreatedUserCanStartMagicLinkSignIn(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
		Provider:              model.OAuthProviderGitHub,
		ProviderSubject:       "github-subject",
		ProviderEmail:         serviceTestNewEmail,
		ProviderEmailVerified: true,
	})
	if err != nil {
		t.Fatalf("AuthenticateOAuth() new user error = %v", err)
	}

	fixture.userRepo.users[user.ID] = user

	start, err := fixture.service.SendMagicLink(context.Background(), serviceTestNewEmail)
	if err != nil {
		t.Fatalf("SendMagicLink() oauth-created user error = %v", err)
	}

	if start.LoginAttemptID == "" || len(fixture.email.magicLinkEmails) != 1 {
		t.Fatalf("SendMagicLink() start/emails = %#v/%#v, want email sign-in available", start, fixture.email.magicLinkEmails)
	}
}

func TestAuthServiceAuthenticateOAuthRejectsExistingAliasWithoutIdentity(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	verifiedAt := timestamp.Now()
	fixture.userEmailRepo.emails["alias@example.com"] = &model.UserEmail{
		ID:        "alias-email",
		UserID:    serviceTestUserID,
		Email:     "alias@example.com",
		CreatedAt: verifiedAt,
		UpdatedAt: verifiedAt,
	}

	_, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
		Provider:              model.OAuthProviderGoogle,
		ProviderSubject:       "unknown-subject",
		ProviderEmail:         "alias@example.com",
		ProviderEmailVerified: true,
	})
	if !errors.Is(err, service.ErrOAuthIdentityNotLinked) {
		t.Fatalf("AuthenticateOAuth() error = %v, want ErrOAuthIdentityNotLinked", err)
	}

	if fixture.authRepo.provisionedUser != nil {
		t.Fatalf("AuthenticateOAuth() provisioned user = %#v, want nil", fixture.authRepo.provisionedUser)
	}
}

func TestAuthServiceOnboardingAndRecentAuth(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "user@example.com", "", true)
	fixture.userRepo.users[user.ID] = user
	fixture.profileRepo.profiles[user.ID] = &model.Profile{UserID: user.ID, Name: ""}

	fixture.email.notificationErr = errWelcomeEmailDown
	err := fixture.service.CompleteOnboarding(context.Background(), user.ID, serviceTestDisplayName)
	if err != nil {
		t.Fatalf("CompleteOnboarding() returned best-effort email error = %v", err)
	}

	if fixture.authRepo.completedOnboardingUserID != user.ID ||
		fixture.authRepo.completedOnboardingName != serviceTestDisplayName ||
		len(fixture.email.welcomeEmails) != 1 ||
		fixture.email.welcomeEmails[0].email != user.PrimaryEmail ||
		fixture.email.welcomeEmails[0].name != serviceTestDisplayName {
		t.Fatalf("CompleteOnboarding() emails=%#v, want updated profile and welcome email attempt", fixture.email.welcomeEmails)
	}

	if err := fixture.service.RequireRecentAuth(ctxkeys.Set(context.Background(), ctxkeys.RecentAuthVerified, true), ""); err != nil {
		t.Fatalf("RequireRecentAuth() verified context error = %v", err)
	}

	if err := fixture.service.RequireRecentAuth(context.Background(), ""); !errors.Is(err, service.ErrRecentAuthRequired) {
		t.Fatalf("RequireRecentAuth() missing session error = %v, want ErrRecentAuthRequired", err)
	}

	fixture.sessionRepo.sessionsByID["old-session"] = &model.Session{ID: "old-session", RecentAuthVerifiedAt: timestamp.From(time.Now().Add(-time.Hour))}
	if err := fixture.service.RequireRecentAuth(context.Background(), "old-session"); !errors.Is(err, service.ErrRecentAuthRequired) {
		t.Fatalf("RequireRecentAuth() old session error = %v, want ErrRecentAuthRequired", err)
	}

	fixture.sessionRepo.sessionsByID["fresh-session"] = &model.Session{ID: "fresh-session", RecentAuthVerifiedAt: timestamp.Now(), ExpiresAt: timestamp.From(time.Now().Add(time.Hour))}
	if err := fixture.service.RequireRecentAuth(context.Background(), "fresh-session"); err != nil {
		t.Fatalf("RequireRecentAuth() fresh session error = %v", err)
	}
}

func TestAuthServiceRecentAuthState(t *testing.T) {
	t.Parallel()

	t.Run("fresh session returns verified with expiry", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		verifiedAt := time.Now().Add(-time.Minute)
		fixture.sessionRepo.sessionsByID["fresh-session"] = &model.Session{ID: "fresh-session", CreatedAt: timestamp.From(time.Now().Add(-time.Hour)), RecentAuthVerifiedAt: timestamp.From(verifiedAt)}

		state, err := fixture.service.RecentAuthState(context.Background(), "fresh-session")
		if err != nil {
			t.Fatalf("RecentAuthState() error = %v", err)
		}

		wantExpiresAt := verifiedAt.Add(15 * time.Minute)
		if !state.Verified || state.ExpiresAt == nil || !state.ExpiresAt.Equal(timestamp.From(wantExpiresAt).Time) {
			t.Fatalf("RecentAuthState() = %#v, want verified with expiry %v", state, wantExpiresAt)
		}
	})

	t.Run("stale session returns unverified with expiry", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		verifiedAt := time.Now().Add(-16 * time.Minute)
		fixture.sessionRepo.sessionsByID["stale-session"] = &model.Session{ID: "stale-session", CreatedAt: timestamp.Now(), RecentAuthVerifiedAt: timestamp.From(verifiedAt)}

		state, err := fixture.service.RecentAuthState(context.Background(), "stale-session")
		if err != nil {
			t.Fatalf("RecentAuthState() error = %v", err)
		}

		wantExpiresAt := verifiedAt.Add(15 * time.Minute)
		if state.Verified || state.ExpiresAt == nil || !state.ExpiresAt.Equal(timestamp.From(wantExpiresAt).Time) {
			t.Fatalf("RecentAuthState() = %#v, want unverified with expiry %v", state, wantExpiresAt)
		}
	})

	t.Run("missing session id and missing row return default state", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		state, err := fixture.service.RecentAuthState(context.Background(), "")
		if err != nil {
			t.Fatalf("RecentAuthState(empty) error = %v", err)
		}
		if state.Verified || state.ExpiresAt != nil {
			t.Fatalf("RecentAuthState(empty) = %#v, want default unverified state", state)
		}

		state, err = fixture.service.RecentAuthState(context.Background(), "missing-session")
		if err != nil {
			t.Fatalf("RecentAuthState(missing) error = %v", err)
		}
		if state.Verified || state.ExpiresAt != nil {
			t.Fatalf("RecentAuthState(missing) = %#v, want default unverified state", state)
		}
	})

	t.Run("unexpected repository errors are surfaced", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		fixture.sessionRepo.byIDErr = errTemporaryWriteFailure
		if _, err := fixture.service.RecentAuthState(context.Background(), "session-1"); !errors.Is(err, errTemporaryWriteFailure) {
			t.Fatalf("RecentAuthState() error = %v, want wrapped errTemporaryWriteFailure", err)
		}
	})
}
