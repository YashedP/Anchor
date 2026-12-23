package identity

import (
	"context"
	"errors"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
)

// recordCodeRefusal records why an e-mail code was not accepted. Every cause has
// one answer (docs/features/authentication.md, "Email Codes"), and each is
// recorded with the same work, after the transaction ended. The code, the
// address and whether an account exists are left out.
func recordCodeRefusal(ctx context.Context, err error, challengeID string, purpose model.EmailAuthChallengePurpose) {
	facts := []decision.Fact{decision.ID("challenge_id", challengeID), decision.Name("purpose", string(purpose))}

	switch {
	case errors.Is(err, store.ErrEmailAuthCodeInvalid):
		decision.Record(ctx, decision.New(decision.CredentialRejected, "email_code_wrong", facts...))
	case errors.Is(err, store.ErrEmailAuthAttemptsUsed): // One kind of ErrEmailAuthChallengeNotFound.
		decision.Record(ctx, decision.New(decision.CredentialRejected, "email_code_last_attempt", facts...))
	case errors.Is(err, store.ErrEmailAuthChallengeNotFound):
		decision.Record(ctx, decision.New(decision.CredentialRejected, "email_challenge_not_live", facts...))
	case errors.Is(err, store.ErrPendingEmailMissing), errors.Is(err, store.ErrPendingEmailMismatch):
		decision.Record(ctx, decision.New(decision.CredentialRejected, "pending_email_changed", facts...))
	}
}

// sessionFacts name the session a choice is about. The refresh route has no
// signed-in caller, so its lines do not have them already.
func sessionFacts(session *model.Session) []decision.Fact {
	return []decision.Fact{decision.ID("user_id", session.UserID), decision.ID("session_id", session.ID)}
}
