//nolint:wsl_v5 // Service tests group setup, action, and assertions tightly for readability.
package service_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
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

		if fixture.userRepo.lastByEmail != "user@example.com" {
			t.Fatalf("ByEmail() email = %q, want normalized email", fixture.userRepo.lastByEmail)
		}
	})

	t.Run("pending email cannot password login to account", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "account@example.com", "correct-password", true)
		pendingEmail := "pending@example.com"
		user.PendingEmail = &pendingEmail
		fixture.userRepo.users[user.ID] = user

		if _, err := fixture.service.Login(context.Background(), pendingEmail, "correct-password"); !errors.Is(err, service.ErrInvalidCredentials) {
			t.Fatalf("Login() pending email error = %v, want ErrInvalidCredentials", err)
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
		if _, err := passwordlessFixture.service.Login(context.Background(), passwordless.Email, "password"); !errors.Is(err, service.ErrPasswordlessAccount) {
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

	decoded, err := base64.RawURLEncoding.DecodeString(start.RefreshToken)
	if err != nil {
		t.Fatalf("CreateSession() refresh token is not raw URL base64: %v", err)
	}

	if len(decoded) != 32 {
		t.Fatalf("CreateSession() decoded refresh token length = %d, want 32", len(decoded))
	}

	if fixture.sessionRepo.created.TokenHash == "" || fixture.sessionRepo.created.TokenHash == start.RefreshToken {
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

	claims, err := fixture.accessTokens.Verify(start.AccessToken.Value)
	if err != nil {
		t.Fatalf("Verify(access token) error = %v", err)
	}

	if claims.Subject != serviceTestUserID || claims.SessionID != start.Session.ID || !claims.AuthTime.Equal(start.Session.RecentAuthVerifiedAt.Time) {
		t.Fatalf("access token claims = %#v, want user, session, and recent-auth time", claims)
	}

	if !start.AccessToken.ExpiresAt.Equal(claims.ExpiresAt) {
		t.Fatalf("AccessToken.ExpiresAt = %v, want token exp %v", start.AccessToken.ExpiresAt, claims.ExpiresAt)
	}
}

// Hypothesis: a refresh leaves the old token valid, or never rotates, so a
// stolen refresh token stays usable indefinitely.
func TestAuthServiceRefreshRotatesAndUpdatesLastSeen(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	start, err := fixture.service.CreateSession(context.Background(), serviceTestUserID, service.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	stale := timestamp.From(time.Now().Add(-time.Hour))
	fixture.sessionRepo.sessionsByID[start.Session.ID].LastSeenAt = stale

	result, err := fixture.service.Refresh(context.Background(), start.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}

	if result.RefreshToken == "" || result.RefreshToken == start.RefreshToken {
		t.Fatalf("Refresh() refresh token = %q, want a new rotated token", result.RefreshToken)
	}

	stored := fixture.sessionRepo.sessionsByID[start.Session.ID]
	if stored.TokenHash == start.Session.TokenHash || stored.PreviousTokenHash == nil || *stored.PreviousTokenHash != start.Session.TokenHash {
		t.Fatalf("stored hashes = current %q previous %v, want rotation", stored.TokenHash, stored.PreviousTokenHash)
	}

	if !stored.LastSeenAt.After(stale.Time) {
		t.Fatalf("LastSeenAt = %v, want updated on refresh", stored.LastSeenAt)
	}

	claims, err := fixture.accessTokens.Verify(result.AccessToken.Value)
	if err != nil || claims.SessionID != start.Session.ID || claims.Subject != serviceTestUserID {
		t.Fatalf("refreshed access token claims = %#v, %v", claims, err)
	}

	if _, err := fixture.service.Refresh(context.Background(), result.RefreshToken); err != nil {
		t.Fatalf("Refresh(rotated token) error = %v", err)
	}
}

// Hypothesis: concurrent refreshes from one browser sign it out, because the
// second request presents the token the first just rotated.
func TestAuthServiceRefreshGraceWindowIssuesAccessTokenWithoutRotating(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	start, err := fixture.service.CreateSession(context.Background(), serviceTestUserID, service.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	first, err := fixture.service.Refresh(context.Background(), start.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh() first error = %v", err)
	}

	currentHash := fixture.sessionRepo.sessionsByID[start.Session.ID].TokenHash

	second, err := fixture.service.Refresh(context.Background(), start.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh() inside grace window error = %v", err)
	}

	if second.RefreshToken != "" {
		t.Fatal("grace-window refresh rotated again; the browser already holds the first rotation's token")
	}

	if _, err := fixture.accessTokens.Verify(second.AccessToken.Value); err != nil {
		t.Fatalf("grace-window access token invalid: %v", err)
	}

	if fixture.sessionRepo.sessionsByID[start.Session.ID].TokenHash != currentHash {
		t.Fatal("grace-window refresh changed the current refresh-token hash")
	}

	if _, err := fixture.service.Refresh(context.Background(), first.RefreshToken); err != nil {
		t.Fatalf("Refresh(first rotation token) after grace use error = %v", err)
	}
}

// Hypothesis: replaying a rotated refresh token after the grace window keeps
// working, so a thief and the user share the session.
func TestAuthServiceRefreshReuseAfterGraceWindowEndsSession(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	start, err := fixture.service.CreateSession(context.Background(), serviceTestUserID, service.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	rotated, err := fixture.service.Refresh(context.Background(), start.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}

	expiredGrace := timestamp.From(time.Now().Add(-service.RefreshGraceWindow - time.Second))
	fixture.sessionRepo.sessionsByID[start.Session.ID].RotatedAt = &expiredGrace

	if _, err := fixture.service.Refresh(context.Background(), start.RefreshToken); !errors.Is(err, service.ErrRefreshTokenInvalid) {
		t.Fatalf("Refresh(replayed token) error = %v, want ErrRefreshTokenInvalid", err)
	}

	if _, ok := fixture.sessionRepo.sessionsByID[start.Session.ID]; ok {
		t.Fatal("refresh-token reuse did not delete the session")
	}

	if _, err := fixture.service.Refresh(context.Background(), rotated.RefreshToken); !errors.Is(err, service.ErrRefreshTokenInvalid) {
		t.Fatalf("Refresh(legitimate holder after theft) error = %v, want ErrRefreshTokenInvalid", err)
	}
}

func TestAuthServiceRefreshRejectsUnknownMalformedAndExpiredTokens(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	start, err := fixture.service.CreateSession(context.Background(), serviceTestUserID, service.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	unknown := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	for name, token := range map[string]string{
		"empty":      "",
		"not base64": "not base64!",
		"too short":  base64.RawURLEncoding.EncodeToString(make([]byte, 8)),
		"unknown":    unknown,
	} {
		if _, err := fixture.service.Refresh(context.Background(), token); !errors.Is(err, service.ErrRefreshTokenInvalid) {
			t.Fatalf("Refresh(%s) error = %v, want ErrRefreshTokenInvalid", name, err)
		}
	}

	fixture.sessionRepo.sessionsByID[start.Session.ID].ExpiresAt = timestamp.From(time.Now().Add(-time.Minute))
	fixture.sessionRepo.sessionsByHash[start.Session.TokenHash].ExpiresAt = timestamp.From(time.Now().Add(-time.Minute))
	if _, err := fixture.service.Refresh(context.Background(), start.RefreshToken); !errors.Is(err, service.ErrRefreshTokenInvalid) {
		t.Fatalf("Refresh(expired session) error = %v, want ErrRefreshTokenInvalid", err)
	}
}

// Hypothesis: GET /v1/session or a recent-auth route accepts a session row
// that is gone, expired, or owned by another user.
func TestAuthServiceCurrentSessionRequiresActiveOwnedRow(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	start, err := fixture.service.CreateSession(context.Background(), serviceTestUserID, service.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	if session, err := fixture.service.CurrentSession(context.Background(), serviceTestUserID, start.Session.ID); err != nil || session.ID != start.Session.ID {
		t.Fatalf("CurrentSession() = %#v, %v", session, err)
	}

	for name, ids := range map[string][2]string{
		"other user":    {"user-2", start.Session.ID},
		"missing row":   {serviceTestUserID, "missing-session"},
		"empty subject": {"", start.Session.ID},
		"empty session": {serviceTestUserID, ""},
	} {
		if _, err := fixture.service.CurrentSession(context.Background(), ids[0], ids[1]); !errors.Is(err, service.ErrSessionNotActive) {
			t.Fatalf("CurrentSession(%s) error = %v, want ErrSessionNotActive", name, err)
		}
	}

	fixture.sessionRepo.byIDErr = errTemporaryWriteFailure
	if _, err := fixture.service.CurrentSession(context.Background(), serviceTestUserID, start.Session.ID); !errors.Is(err, errTemporaryWriteFailure) || errors.Is(err, service.ErrSessionNotActive) {
		t.Fatalf("CurrentSession() repository error = %v, want wrapped operational error", err)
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

	fixture.sessionRepo.revokeErr = errTemporaryWriteFailure
	if err := fixture.service.DeleteUserSession(context.Background(), serviceTestUserID, "session-owned"); !errors.Is(err, errTemporaryWriteFailure) {
		t.Fatalf("DeleteUserSession() repository error = %v, want wrapped errTemporaryWriteFailure", err)
	}
}

func TestAuthServiceConfirmRecentAuthPasswordRefreshesOnlyCurrentSession(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "user@example.com", "correct-password", true)
	fixture.userRepo.users[user.ID] = user
	fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{ID: serviceTestSessionID, UserID: user.ID, TokenHash: "hash-1", RecentAuthVerifiedAt: timestamp.From(time.Now().Add(-time.Hour))}

	if _, err := fixture.service.ConfirmRecentAuthPassword(context.Background(), user.ID, serviceTestSessionID, "wrong-password"); !errors.Is(err, service.ErrInvalidCredentials) {
		t.Fatalf("ConfirmRecentAuthPassword() wrong password error = %v, want ErrInvalidCredentials", err)
	}
	if fixture.sessionRepo.recentAuthSessionID != "" {
		t.Fatalf("recent auth updated after wrong password for session %q", fixture.sessionRepo.recentAuthSessionID)
	}

	accessToken, err := fixture.service.ConfirmRecentAuthPassword(context.Background(), user.ID, serviceTestSessionID, "correct-password")
	if err != nil {
		t.Fatalf("ConfirmRecentAuthPassword() error = %v", err)
	}
	if fixture.sessionRepo.recentAuthSessionID != serviceTestSessionID || fixture.sessionRepo.recentAuthUserID != user.ID {
		t.Fatalf("recent auth update scoped to session/user = %q/%q", fixture.sessionRepo.recentAuthSessionID, fixture.sessionRepo.recentAuthUserID)
	}

	// Hypothesis: confirming recent auth leaves a stale auth_time in the token.
	claims, err := fixture.accessTokens.Verify(accessToken.Value)
	if err != nil {
		t.Fatalf("Verify(reissued token) error = %v", err)
	}
	if !claims.AuthTime.Equal(fixture.sessionRepo.recentAuthVerifiedAt.Time) || claims.SessionID != serviceTestSessionID {
		t.Fatalf("reissued claims = %#v, want auth_time %v", claims, fixture.sessionRepo.recentAuthVerifiedAt)
	}

	if _, err := fixture.service.ConfirmRecentAuthPassword(context.Background(), user.ID, "deleted-session", "correct-password"); !errors.Is(err, service.ErrSessionNotActive) {
		t.Fatalf("ConfirmRecentAuthPassword(deleted session) error = %v, want ErrSessionNotActive", err)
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
	if _, err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); !errors.Is(err, service.ErrOAuthIdentityNotLinked) {
		t.Fatalf("CompleteRecentAuthOAuth() missing subject error = %v, want ErrOAuthIdentityNotLinked", err)
	}

	fixture.identityRepo.identities["identity-other"] = &model.AuthIdentity{ID: "identity-other", UserID: "other-user", Provider: model.OAuthProviderGoogle, ProviderSubject: "subject-1", ProviderEmail: "other@gmail.com"}
	if _, err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); !errors.Is(err, service.ErrOAuthIdentityNotLinked) {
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
	if _, err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); err != nil {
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
	if _, err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); err != nil {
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
	if _, err := fixture.service.CompleteRecentAuthOAuth(context.Background(), serviceTestUserID, serviceTestSessionID, input); err != nil {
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

	if _, err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, user.Email); !errors.Is(err, service.ErrEmailAlreadySet) {
		t.Fatalf("RequestEmailChange() same email error = %v, want ErrEmailAlreadySet", err)
	}

	duplicate := testUser(t, "user-2", serviceTestNewEmail, "password", true)
	fixture.userRepo.users[duplicate.ID] = duplicate
	if _, err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, duplicate.Email); !errors.Is(err, service.ErrEmailAlreadyExists) {
		t.Fatalf("RequestEmailChange() duplicate error = %v, want ErrEmailAlreadyExists", err)
	}
	delete(fixture.userRepo.users, duplicate.ID)

	start, err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, serviceTestNewEmail)
	if err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}

	updated := fixture.userRepo.users[user.ID]
	if updated.PendingEmail == nil || *updated.PendingEmail != serviceTestNewEmail {
		t.Fatalf("RequestEmailChange() pending email = %v, want %s", updated.PendingEmail, serviceTestNewEmail)
	}

	challenge := fixture.emailChallengeRepo.challenges[start.ChallengeID]
	if challenge == nil || challenge.Purpose != model.EmailAuthChallengePurposeEmailChange || challenge.SessionID == nil || *challenge.SessionID != serviceTestSessionID || challenge.BrowserSecretHash == start.BrowserSecret {
		t.Fatalf("RequestEmailChange() challenge = %#v, want session-bound hashed browser proof", challenge)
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

	if len(fixture.email.emailChangeCodes) != 1 || fixture.email.emailChangeCodes[0].userName != serviceTestDisplayName {
		t.Fatalf("RequestEmailChange() code emails = %#v, want named verification", fixture.email.emailChangeCodes)
	}

	code := strings.ReplaceAll(fixture.email.emailChangeCodes[0].code, "-", "")
	if _, err := fixture.service.CompleteEmailChange(context.Background(), start.ChallengeID, start.BrowserSecret, code, user.ID, "wrong-session"); !errors.Is(err, service.ErrEmailAuthChallengeInvalid) {
		t.Fatalf("CompleteEmailChange() wrong session error = %v, want ErrEmailAuthChallengeInvalid", err)
	}

	verified, err := fixture.service.CompleteEmailChange(context.Background(), start.ChallengeID, start.BrowserSecret, code, user.ID, serviceTestSessionID)
	if err != nil {
		t.Fatalf("VerifyEmailChange() error = %v", err)
	}

	if verified.Email != serviceTestNewEmail || verified.PendingEmail != nil {
		t.Fatalf("VerifyEmailChange() user = %#v, want email moved and pending cleared", verified)
	}
}

func TestAuthServiceBrowserBoundEmailCodeFlow(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "user@example.com", "", true)
	fixture.userRepo.users[user.ID] = user

	start, err := fixture.service.StartEmailSignIn(context.Background(), user.Email)
	if err != nil {
		t.Fatalf("StartEmailSignIn() error = %v", err)
	}
	if start.ChallengeID == "" || start.BrowserSecret == "" || len(fixture.email.signInCodeEmails) != 1 {
		t.Fatalf("start/email = %#v/%#v, want browser proof and one code email", start, fixture.email.signInCodeEmails)
	}
	formattedCode := fixture.email.signInCodeEmails[0].code
	if len(formattedCode) != 9 || formattedCode[4] != '-' {
		t.Fatalf("emailed code = %q, want XXXX-XXXX", formattedCode)
	}
	for _, character := range strings.ReplaceAll(formattedCode, "-", "") {
		if !strings.ContainsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", character) {
			t.Fatalf("emailed code %q contains non-Crockford character %q", formattedCode, character)
		}
	}
	challenge := fixture.emailChallengeRepo.challenges[start.ChallengeID]
	if challenge == nil || challenge.UserID == nil || *challenge.UserID != user.ID || challenge.BrowserSecretHash == start.BrowserSecret {
		t.Fatalf("stored challenge = %#v, want bound user and hashed browser secret", challenge)
	}
	if _, err := fixture.service.CompleteEmailSignIn(context.Background(), start.ChallengeID, "wrong-browser-secret", strings.ReplaceAll(formattedCode, "-", ""), service.SessionRequestInfo{}); !errors.Is(err, service.ErrEmailAuthChallengeInvalid) {
		t.Fatalf("wrong-browser error = %v, want ErrEmailAuthChallengeInvalid", err)
	}

	if completion, err := fixture.service.CompleteEmailSignIn(
		context.Background(), start.ChallengeID, start.BrowserSecret, "00000000", service.SessionRequestInfo{},
	); !errors.Is(err, service.ErrEmailAuthCodeInvalid) || completion != nil {
		t.Fatalf("wrong code completion = %#v, %v; want ErrEmailAuthCodeInvalid", completion, err)
	}
	if challenge.FailedAttempts != 1 {
		t.Fatalf("failed attempts = %d, want 1", challenge.FailedAttempts)
	}

	code := strings.ReplaceAll(fixture.email.signInCodeEmails[0].code, "-", "")
	completion, err := fixture.service.CompleteEmailSignIn(
		context.Background(), start.ChallengeID, start.BrowserSecret, code,
		service.SessionRequestInfo{UserAgent: "test-agent", IPAddress: "203.0.113.10"},
	)
	if err != nil {
		t.Fatalf("CompleteEmailSignIn() error = %v", err)
	}
	if completion.User.ID != user.ID || completion.SessionStart.Session.UserID != user.ID {
		t.Fatalf("completion = %#v, want existing user session", completion)
	}
	if _, err := fixture.service.CompleteEmailSignIn(context.Background(), start.ChallengeID, start.BrowserSecret, code, service.SessionRequestInfo{}); !errors.Is(err, service.ErrEmailAuthChallengeInvalid) {
		t.Fatalf("replay error = %v, want ErrEmailAuthChallengeInvalid", err)
	}
}

func TestAuthServiceRecentEmailCodeBindsInitiatingSession(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "user@example.com", "", true)
	fixture.userRepo.users[user.ID] = user
	fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{ID: serviceTestSessionID, UserID: user.ID, TokenHash: "session-hash"}

	start, err := fixture.service.StartRecentEmailAuth(context.Background(), user.ID, serviceTestSessionID)
	if err != nil {
		t.Fatalf("StartRecentEmailAuth() error = %v", err)
	}
	challenge := fixture.emailChallengeRepo.challenges[start.ChallengeID]
	if challenge == nil || challenge.SessionID == nil || *challenge.SessionID != serviceTestSessionID || len(fixture.email.recentAuthCodeEmails) != 1 {
		t.Fatalf("recent challenge/email = %#v/%#v, want initiating session and one email", challenge, fixture.email.recentAuthCodeEmails)
	}
	code := strings.ReplaceAll(fixture.email.recentAuthCodeEmails[0].code, "-", "")
	if _, err := fixture.service.CompleteRecentEmailAuth(context.Background(), start.ChallengeID, start.BrowserSecret, code, user.ID, "other-session"); !errors.Is(err, service.ErrEmailAuthChallengeInvalid) {
		t.Fatalf("wrong-session error = %v, want ErrEmailAuthChallengeInvalid", err)
	}
	accessToken, err := fixture.service.CompleteRecentEmailAuth(context.Background(), start.ChallengeID, start.BrowserSecret, code, user.ID, serviceTestSessionID)
	if err != nil {
		t.Fatalf("CompleteRecentEmailAuth() error = %v", err)
	}
	if claims, err := fixture.accessTokens.Verify(accessToken.Value); err != nil || claims.SessionID != serviceTestSessionID || claims.Subject != user.ID {
		t.Fatalf("reissued access token claims = %#v, %v", claims, err)
	}
	if fixture.sessionRepo.recentAuthSessionID != serviceTestSessionID {
		t.Fatalf("refreshed session = %q, want %q", fixture.sessionRepo.recentAuthSessionID, serviceTestSessionID)
	}
}

func TestAuthServiceVerifyEmailChangeRequiresPendingEmail(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "old@example.com", "password", true)
	fixture.userRepo.users[user.ID] = user
	start, err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, serviceTestNewEmail)
	if err != nil {
		t.Fatalf("RequestEmailChange() setup error = %v", err)
	}

	stored := fixture.userRepo.users[user.ID]
	stored.PendingEmail = nil
	code := strings.ReplaceAll(fixture.email.emailChangeCodes[0].code, "-", "")
	_, err = fixture.service.CompleteEmailChange(context.Background(), start.ChallengeID, start.BrowserSecret, code, user.ID, serviceTestSessionID)
	if !errors.Is(err, service.ErrPendingEmailMissing) {
		t.Fatalf("VerifyEmailChange() missing pending error = %v, want ErrPendingEmailMissing", err)
	}
}

func TestAuthServiceVerifyEmailChangeRejectsPendingEmailMismatch(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	user := testUser(t, serviceTestUserID, "old@example.com", "password", true)
	fixture.userRepo.users[user.ID] = user
	start, err := fixture.service.RequestEmailChange(context.Background(), user.ID, serviceTestSessionID, serviceTestNewEmail)
	if err != nil {
		t.Fatalf("RequestEmailChange() setup error = %v", err)
	}

	differentPendingEmail := "different@example.com"
	fixture.userRepo.users[user.ID].PendingEmail = &differentPendingEmail
	code := strings.ReplaceAll(fixture.email.emailChangeCodes[0].code, "-", "")
	_, err = fixture.service.CompleteEmailChange(context.Background(), start.ChallengeID, start.BrowserSecret, code, user.ID, serviceTestSessionID)
	if !errors.Is(err, service.ErrPendingEmailMismatch) {
		t.Fatalf("CompleteEmailChange() mismatch error = %v, want ErrPendingEmailMismatch", err)
	}
}

//nolint:gocyclo // One test keeps the complete recovery state machine and its denial cases together.
func TestAuthServicePasswordResetFlow(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	missingStart, err := fixture.service.StartPasswordReset(context.Background(), "missing@example.com")
	if err != nil || missingStart == nil || len(fixture.email.passwordResetCodes) != 0 {
		t.Fatalf("StartPasswordReset() missing account = %#v, %v, emails %#v; want indistinguishable accepted start", missingStart, err, fixture.email.passwordResetCodes)
	}

	passwordless := testUser(t, serviceTestUserID, "passwordless@example.com", "", true)
	fixture.userRepo.users[passwordless.ID] = passwordless
	passwordlessStart, err := fixture.service.StartPasswordReset(context.Background(), passwordless.Email)
	if err != nil || passwordlessStart == nil || len(fixture.email.passwordResetCodes) != 0 {
		t.Fatalf("StartPasswordReset() passwordless = %#v, %v, emails %#v; want indistinguishable accepted start", passwordlessStart, err, fixture.email.passwordResetCodes)
	}

	user := testUser(t, "user-2", "user@example.com", "old-password", true)
	pendingEmail := "pending@example.com"
	user.PendingEmail = &pendingEmail
	fixture.userRepo.users[user.ID] = user
	pendingStart, err := fixture.service.StartPasswordReset(context.Background(), pendingEmail)
	if err != nil || pendingStart == nil {
		t.Fatalf("StartPasswordReset() pending email = %#v, %v; want accepted fake challenge", pendingStart, err)
	}
	if len(fixture.email.passwordResetCodes) != 0 {
		t.Fatalf("pending email recovery emails = %#v, want none", fixture.email.passwordResetCodes)
	}
	challengeStart, err := fixture.service.StartPasswordReset(context.Background(), user.Email)
	if err != nil {
		t.Fatalf("StartPasswordReset() error = %v", err)
	}
	if fixture.userRepo.lastByEmail != user.Email {
		t.Fatalf("StartPasswordReset() lookup email = %q, want %q", fixture.userRepo.lastByEmail, user.Email)
	}

	challenge := fixture.emailChallengeRepo.challenges[challengeStart.ChallengeID]
	if challenge == nil || challenge.Purpose != model.EmailAuthChallengePurposePasswordReset || challenge.UserID == nil || *challenge.UserID != user.ID || challenge.BrowserSecretHash == challengeStart.BrowserSecret {
		t.Fatalf("StartPasswordReset() challenge = %#v, want user-bound hashed browser proof", challenge)
	}

	if len(fixture.email.passwordResetCodes) != 1 {
		t.Fatalf("StartPasswordReset() emails = %#v, want one reset code", fixture.email.passwordResetCodes)
	}

	code := strings.ReplaceAll(fixture.email.passwordResetCodes[0].code, "-", "")
	if _, err := fixture.service.CompletePasswordResetChallenge(context.Background(), challengeStart.ChallengeID, "wrong-browser", code); !errors.Is(err, service.ErrEmailAuthChallengeInvalid) {
		t.Fatalf("CompletePasswordResetChallenge() wrong browser error = %v", err)
	}
	start, err := fixture.service.CompletePasswordResetChallenge(context.Background(), challengeStart.ChallengeID, challengeStart.BrowserSecret, code)
	if err != nil {
		t.Fatalf("CompletePasswordResetChallenge() error = %v", err)
	}

	if start.GrantSecret == "" || fixture.authRepo.grant == nil || fixture.authRepo.grant.Type != model.AuthGrantTypePasswordReset {
		t.Fatalf("CompletePasswordResetChallenge() start = %#v grant = %#v, want password reset grant", start, fixture.authRepo.grant)
	}

	completion, err := fixture.service.ResetPassword(context.Background(), start.GrantSecret, "new-password", service.SessionRequestInfo{
		UserAgent: "reset-agent",
		IPAddress: "203.0.113.20",
	})
	if err != nil {
		t.Fatalf("ResetPassword() error = %v", err)
	}

	if completion.UserID != serviceTestUserID || completion.SessionStart.RefreshToken == "" || completion.SessionStart.AccessToken.Value == "" {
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

func TestAuthServicePasswordResetMapsMissingChallengeAndGrant(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)
	fixture.authRepo.completeResetChallengeErr = repository.ErrEmailAuthChallengeNotFound
	if _, err := fixture.service.CompletePasswordResetChallenge(context.Background(), "missing-challenge", "browser-secret", "ABCDEFGH"); !errors.Is(err, service.ErrEmailAuthChallengeInvalid) {
		t.Fatalf("CompletePasswordResetChallenge() error = %v, want ErrEmailAuthChallengeInvalid", err)
	}

	fixture.authRepo.completeResetChallengeErr = nil
	fixture.authRepo.completePasswordResetErr = repository.ErrAuthGrantNotFound
	if _, err := fixture.service.ResetPassword(context.Background(), "missing-grant", "new-password", service.SessionRequestInfo{}); !errors.Is(err, service.ErrInvalidVerifyToken) {
		t.Fatalf("ResetPassword() error = %v, want ErrInvalidVerifyToken", err)
	}
}

func TestAuthServiceEmailChallengesUsePostLockOwnership(t *testing.T) {
	t.Parallel()

	t.Run("sign-in reclassifies an address moved from its observed owner", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "old@example.com", "old-password", true)
		fixture.userRepo.users[user.ID] = user
		fixture.emailChallengeRepo.createErrors = []error{repository.ErrEmailAuthChallengeOwnerChanged, nil}

		start, err := fixture.service.StartEmailSignIn(context.Background(), user.Email)
		if err != nil {
			t.Fatalf("StartEmailSignIn() error = %v", err)
		}
		challenge := fixture.emailChallengeRepo.challenges[start.ChallengeID]
		if challenge == nil || challenge.UserID != nil || challenge.Email != user.Email {
			t.Fatalf("reclassified challenge = %#v, want unbound requested email", challenge)
		}
		if len(fixture.email.signInCodeEmails) != 1 || fixture.email.signInCodeEmails[0].email != user.Email {
			t.Fatalf("sign-in emails = %#v, want requested email", fixture.email.signInCodeEmails)
		}
	})

	t.Run("recent auth sends to the email loaded under the repository lock", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "old@example.com", "old-password", true)
		fixture.userRepo.users[user.ID] = user
		fixture.emailChallengeRepo.currentUserEmail = "new@example.com"

		if _, err := fixture.service.StartRecentEmailAuth(context.Background(), user.ID, serviceTestSessionID); err != nil {
			t.Fatalf("StartRecentEmailAuth() error = %v", err)
		}
		if len(fixture.email.recentAuthCodeEmails) != 1 || fixture.email.recentAuthCodeEmails[0].email != "new@example.com" {
			t.Fatalf("recent-auth emails = %#v, want current locked email", fixture.email.recentAuthCodeEmails)
		}
	})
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

	t.Run("remove password preserves email-code fallback", func(t *testing.T) {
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

		if err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, "", input); !errors.Is(err, service.ErrSessionNotActive) {
			t.Fatalf("ConnectOAuthIdentity() no session error = %v, want ErrSessionNotActive", err)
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
		if err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, serviceTestSessionID, input); !errors.Is(err, service.ErrOAuthProviderAlreadyConnected) {
			t.Fatalf("ConnectOAuthIdentity() duplicate provider error = %v, want ErrOAuthProviderAlreadyConnected", err)
		}
	})

	t.Run("connect oauth treats another account email as provider metadata", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		now := timestamp.Now()
		fixture.sessionRepo.sessionsByID[serviceTestSessionID] = &model.Session{ID: serviceTestSessionID, UserID: serviceTestUserID, CreatedAt: now, ExpiresAt: now.Add(time.Hour), RecentAuthVerifiedAt: now}
		fixture.userRepo.users[serviceTestUserID] = testUser(t, serviceTestUserID, "account@example.com", "password", true)
		fixture.userRepo.users["other-user"] = testUser(t, "other-user", "linked@gmail.com", "password", true)

		err := fixture.service.ConnectOAuthIdentity(context.Background(), serviceTestUserID, serviceTestSessionID, service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGoogle,
			ProviderSubject:       "subject-1",
			ProviderEmail:         "linked@gmail.com",
			ProviderEmailVerified: true,
		})
		if err != nil {
			t.Fatalf("ConnectOAuthIdentity() error = %v", err)
		}
		if fixture.authRepo.connectedIdentity == nil || fixture.authRepo.connectedIdentity.ProviderEmail != "linked@gmail.com" {
			t.Fatalf("ConnectOAuthIdentity() identity = %#v, want provider email metadata", fixture.authRepo.connectedIdentity)
		}
		if fixture.userRepo.users["other-user"].Email != "linked@gmail.com" {
			t.Fatalf("other account email = %q, want unchanged", fixture.userRepo.users["other-user"].Email)
		}

		authenticated, err := fixture.service.AuthenticateOAuth(context.Background(), service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGoogle,
			ProviderSubject:       "subject-1",
			ProviderEmail:         "linked@gmail.com",
			ProviderEmailVerified: true,
		})
		if err != nil || authenticated.ID != serviceTestUserID {
			t.Fatalf("AuthenticateOAuth() user/error = %#v/%v, want original subject owner", authenticated, err)
		}

		otherSessionID := "other-session"
		fixture.sessionRepo.sessionsByID[otherSessionID] = &model.Session{ID: otherSessionID, UserID: "other-user", CreatedAt: now, ExpiresAt: now.Add(time.Hour), RecentAuthVerifiedAt: now}
		err = fixture.service.ConnectOAuthIdentity(context.Background(), "other-user", otherSessionID, service.OAuthIdentityInput{
			Provider:              model.OAuthProviderGoogle,
			ProviderSubject:       "subject-1",
			ProviderEmail:         "linked@gmail.com",
			ProviderEmailVerified: true,
		})
		if !errors.Is(err, service.ErrOAuthIdentityAlreadyLinked) {
			t.Fatalf("ConnectOAuthIdentity() duplicate subject error = %v, want ErrOAuthIdentityAlreadyLinked", err)
		}
	})

	t.Run("disconnect oauth is idempotent and preserves email-code fallback", func(t *testing.T) {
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
			ProviderEmail:         user.Email,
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

		if user.Email != serviceTestNewEmail || fixture.authRepo.provisionedIdentity == nil || fixture.authRepo.provisionedSubscription.PlanID != model.SubscriptionPlanFree {
			t.Fatalf("AuthenticateOAuth() user/identity/sub = %#v/%#v/%#v, want provisioned OAuth account", user, fixture.authRepo.provisionedIdentity, fixture.authRepo.provisionedSubscription)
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

	t.Run("sign-in methods report password email code and oauth identities", func(t *testing.T) {
		t.Parallel()

		fixture := newAuthServiceFixture(t)
		user := testUser(t, serviceTestUserID, "user@example.com", "password", true)
		fixture.userRepo.users[user.ID] = user
		fixture.identityRepo.identities[testOAuthIdentityID] = &model.AuthIdentity{ID: testOAuthIdentityID, UserID: user.ID, Provider: model.OAuthProviderGoogle}

		methods, err := fixture.service.SignInMethods(context.Background(), user.ID)
		if err != nil {
			t.Fatalf("SignInMethods() error = %v", err)
		}

		if !methods.Password.Enabled || methods.EmailCode.Email != user.Email || len(methods.OAuthIdentities) != 1 {
			t.Fatalf("SignInMethods() = %#v, want password, email code, and one OAuth identity", methods)
		}
	})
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
		fixture.email.welcomeEmails[0].email != user.Email ||
		fixture.email.welcomeEmails[0].name != serviceTestDisplayName {
		t.Fatalf("CompleteOnboarding() emails=%#v, want updated profile and welcome email attempt", fixture.email.welcomeEmails)
	}

	if err := fixture.service.RequireRecentAuth(ctxkeys.Set(context.Background(), ctxkeys.RecentAuthVerified, true), user.ID, ""); err != nil {
		t.Fatalf("RequireRecentAuth() verified context error = %v", err)
	}

	// Hypothesis: a deleted session passes a sensitive route on its still-valid
	// access token.
	if err := fixture.service.RequireRecentAuth(context.Background(), user.ID, ""); !errors.Is(err, service.ErrSessionNotActive) {
		t.Fatalf("RequireRecentAuth() missing session error = %v, want ErrSessionNotActive", err)
	}

	if err := fixture.service.RequireRecentAuth(context.Background(), user.ID, "deleted-session"); !errors.Is(err, service.ErrSessionNotActive) {
		t.Fatalf("RequireRecentAuth() deleted session error = %v, want ErrSessionNotActive", err)
	}

	fixture.sessionRepo.sessionsByID["old-session"] = &model.Session{ID: "old-session", UserID: user.ID, RecentAuthVerifiedAt: timestamp.From(time.Now().Add(-time.Hour)), ExpiresAt: timestamp.From(time.Now().Add(time.Hour))}
	if err := fixture.service.RequireRecentAuth(context.Background(), user.ID, "old-session"); !errors.Is(err, service.ErrRecentAuthRequired) {
		t.Fatalf("RequireRecentAuth() old session error = %v, want ErrRecentAuthRequired", err)
	}

	fixture.sessionRepo.sessionsByID["fresh-session"] = &model.Session{ID: "fresh-session", UserID: user.ID, RecentAuthVerifiedAt: timestamp.Now(), ExpiresAt: timestamp.From(time.Now().Add(time.Hour))}
	if err := fixture.service.RequireRecentAuth(context.Background(), user.ID, "fresh-session"); err != nil {
		t.Fatalf("RequireRecentAuth() fresh session error = %v", err)
	}

	if err := fixture.service.RequireRecentAuth(context.Background(), "user-2", "fresh-session"); !errors.Is(err, service.ErrSessionNotActive) {
		t.Fatalf("RequireRecentAuth() another user's session error = %v, want ErrSessionNotActive", err)
	}
}

func TestAuthServiceOnboardingLogOmitsDisplayName(t *testing.T) { //nolint:paralleltest // Temporarily replaces the process-global slog default.
	const privateDisplayName = "Private Display Name"

	var logs bytes.Buffer
	originalLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(originalLogger) })

	fixture := newAuthServiceFixture(t)
	if err := fixture.service.CompleteOnboarding(context.Background(), serviceTestUserID, privateDisplayName); err != nil {
		t.Fatalf("CompleteOnboarding() error = %v", err)
	}

	output := logs.String()
	if !strings.Contains(output, `"msg":"onboarding completed"`) || !strings.Contains(output, `"user_id":"`+serviceTestUserID+`"`) {
		t.Fatalf("CompleteOnboarding() log = %q, want event and user_id", output)
	}
	if strings.Contains(output, privateDisplayName) || strings.Contains(output, `"name":`) {
		t.Fatalf("CompleteOnboarding() log = %q, want no display name", output)
	}
	if fixture.authRepo.completedOnboardingName != privateDisplayName || len(fixture.email.welcomeEmails) != 1 || fixture.email.welcomeEmails[0].name != privateDisplayName {
		t.Fatalf("CompleteOnboarding() did not preserve display name persistence and welcome email behavior")
	}
}

func TestAuthServiceRecentAuthStateOf(t *testing.T) {
	t.Parallel()

	fixture := newAuthServiceFixture(t)

	freshAt := time.Now().Add(-time.Minute)
	fresh := fixture.service.RecentAuthStateOf(&model.Session{RecentAuthVerifiedAt: timestamp.From(freshAt)})
	if want := timestamp.From(freshAt).Add(15 * time.Minute); !fresh.Verified || fresh.ExpiresAt == nil || !fresh.ExpiresAt.Equal(want.Time) {
		t.Fatalf("RecentAuthStateOf(fresh) = %#v, want verified until %v", fresh, want)
	}

	staleAt := time.Now().Add(-16 * time.Minute)
	stale := fixture.service.RecentAuthStateOf(&model.Session{RecentAuthVerifiedAt: timestamp.From(staleAt)})
	if want := timestamp.From(staleAt).Add(15 * time.Minute); stale.Verified || stale.ExpiresAt == nil || !stale.ExpiresAt.Equal(want.Time) {
		t.Fatalf("RecentAuthStateOf(stale) = %#v, want unverified with expiry %v", stale, want)
	}
}
