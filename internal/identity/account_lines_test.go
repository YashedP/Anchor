package identity_test

import (
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/model"
)

// Hypothesis: a change that ends sessions or moves an account leaves no line, or
// a new line holds an e-mail address.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestAccountChangesAreLogged(t *testing.T) {
	lines := logtest.Capture(t)
	fixture := newAuthServiceFixture(t)
	user := testUser(t, identityTestUserID, "old@example.com", "password", true)
	fixture.userRepo.users[user.ID] = user
	fixture.products.profiles[user.ID] = &model.Profile{UserID: user.ID}

	change, err := fixture.service.RequestEmailChange(t.Context(), user.ID, identityTestSessionID, identityTestNewEmail)
	if err != nil {
		t.Fatalf("RequestEmailChange() error = %v", err)
	}

	code := strings.ReplaceAll(fixture.email.emailChangeCodes[0].code, "-", "")
	if _, err := fixture.service.CompleteEmailChange(t.Context(), change.ChallengeID, change.BrowserSecret, code, user.ID, identityTestSessionID); err != nil {
		t.Fatalf("CompleteEmailChange() error = %v", err)
	}

	challenge, err := fixture.service.StartPasswordReset(t.Context(), identityTestNewEmail)
	if err != nil {
		t.Fatalf("StartPasswordReset() error = %v", err)
	}

	code = strings.ReplaceAll(fixture.email.passwordResetCodes[0].code, "-", "")

	grant, err := fixture.service.CompletePasswordResetChallenge(t.Context(), challenge.ChallengeID, challenge.BrowserSecret, code)
	if err != nil {
		t.Fatalf("CompletePasswordResetChallenge() error = %v", err)
	}

	reset, err := fixture.service.ResetPassword(t.Context(), grant.GrantSecret, "new-password", identity.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("ResetPassword() error = %v", err)
	}

	session, err := fixture.service.CreateSession(t.Context(), user.ID, identity.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	if err := fixture.service.DeleteUserSession(t.Context(), user.ID, session.Session.ID); err != nil {
		t.Fatalf("DeleteUserSession() error = %v", err)
	}

	for message, fields := range map[string]map[string]any{
		"account email changed":             {"email_challenge_id": change.ChallengeID},
		"password reset; sessions replaced": {"session_id": reset.SessionStart.Session.ID},
		"session revoked":                   {"target_session_id": session.Session.ID},
	} {
		fields["level"], fields["user_id"], fields["email"] = "INFO", user.ID, nil
		lines.Expect(message, fields)
	}
}

// Hypothesis: a session that ends at its refresh-token limit is not named.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestSessionEndedAtItsLimitIsNamed(t *testing.T) {
	lines := logtest.Capture(t)
	fixture := newRefreshFixture(t, refreshBackends()[0], 5*time.Minute)

	const limit = 68 // 4 * ceil(5/5) + 64.

	token := fixture.start.RefreshToken
	for range limit {
		token = fixture.rotate(t, token)
	}

	fixture.assertRejected(t, token, "rotation past the limit")
	lines.Expect("session reached its refresh-token limit; session ended", map[string]any{
		"level": "WARN", "user_id": fixture.start.Session.UserID, "session_id": fixture.start.Session.ID,
	})
}
