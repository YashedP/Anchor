package middleware

import (
	"context"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// tracePrincipal names the caller on the request's server span, so traces can
// be searched by user (docs/features/logging.md, "Who made the request"): the
// user's id and the id of the session or API key that authenticated them, and
// never an e-mail address, a token or a key. A session id is the session
// row's id, which is not a credential (docs/features/security.md).
// The request line gets the same ids.
func tracePrincipal(ctx context.Context, principal model.Principal) {
	sessionID := ""
	if principal.HasSession() {
		sessionID = principal.SessionID
	}

	telemetry.RecordCaller(ctx, principal.Subject, sessionID, principal.CredentialID)
}
