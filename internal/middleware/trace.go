package middleware

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/go-boilerplate/internal/model"
)

// tracePrincipal names the caller on the request's server span, so traces can
// be searched by user (docs/features/logging.md, "Who made the request"): the
// user's id and the id of the session or API key that authenticated them, and
// never an e-mail address, a token or a key. A session id is the session
// row's id, which is not a credential (docs/features/security.md).
func tracePrincipal(ctx context.Context, principal model.Principal) {
	attributes := []attribute.KeyValue{attribute.String("user.id", principal.Subject)}

	if principal.HasSession() {
		attributes = append(attributes, attribute.String("session.id", principal.SessionID))
	}

	if principal.CredentialID != "" {
		attributes = append(attributes, attribute.String("api_key.id", principal.CredentialID))
	}

	trace.SpanFromContext(ctx).SetAttributes(attributes...)
}
