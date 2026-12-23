package identity_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/identity"
)

// Hypothesis: the wrong tries of an e-mail code, the last one, and a challenge
// that is gone are recorded alike, or the caller is told which it was.
func TestCodeRefusalsAreToldApartOnlyInTheRecord(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, time.Hour)
		ctx, recorded := decisiontest.Record(t.Context())

		start, err := fixture.service.StartEmailSignIn(ctx, "someone@example.com")
		if err != nil {
			t.Fatalf("StartEmailSignIn() error = %v", err)
		}

		const tries = 6

		for range tries {
			_, err := fixture.service.CompleteEmailSignIn(ctx, start.ChallengeID, start.BrowserSecret, "WRONGCOD", identity.SessionRequestInfo{})
			if !errors.Is(err, identity.ErrEmailAuthCodeInvalid) && !errors.Is(err, identity.ErrEmailAuthChallengeInvalid) {
				t.Fatalf("CompleteEmailSignIn() error = %v", err)
			}
		}

		subject := " challenge_id=" + start.ChallengeID + " purpose=sign_in"
		wrong := "credential_rejected email_code_wrong" + subject
		decisiontest.Want(t, recorded.Notes(), wrong, wrong, wrong, wrong,
			"credential_rejected email_code_last_attempt"+subject, "credential_rejected email_challenge_not_live"+subject)

		for _, note := range recorded.Notes() {
			for _, fact := range note.Facts {
				if strings.Contains(fact.String(), "@") || strings.Contains(fact.String(), "WRONGCOD") {
					t.Errorf("a fact holds what it must not: %v", fact)
				}
			}
		}
	})
}

// Hypothesis: a session that is ended for a reused token does not say so.
func TestReuseIsRecordedAsTheSessionsEnd(t *testing.T) {
	t.Parallel()

	fixture := newRefreshFixture(t, refreshBackends()[0], time.Hour)
	ctx, recorded := decisiontest.Record(t.Context())
	stolen := fixture.start.RefreshToken

	next := fixture.rotate(t, stolen)
	fixture.rotate(t, next)
	fixture.ageSupersession(t)

	if _, err := fixture.service.Refresh(ctx, stolen); !errors.Is(err, identity.ErrRefreshTokenInvalid) {
		t.Fatalf("Refresh() error = %v", err)
	}

	notes := recorded.Notes()
	decisiontest.Want(t, notes, "session_ended refresh_token_reused session_id="+fixture.start.Session.ID)

	if notes[0].Fact("superseded_for_s") == "0" {
		t.Error("the age of the token is missing")
	}
}
