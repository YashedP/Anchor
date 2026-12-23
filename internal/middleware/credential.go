package middleware

import (
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/service"
)

// What a refused request came with, as its line and span say it.
const (
	credentialAPIKey        = "api_key"
	credentialBearerOther   = "bearer_other"
	credentialSessionCookie = "session_cookie"
	credentialNone          = "none"
)

// presentedCredential says what kind of credential a request came with, and never
// whether it is a good one: it looks at the shape alone, so a real key and one
// somebody made up take the same steps. keyID is the public part of something
// shaped like an API key of this app; it is no secret (service.APIKeyIDFromRaw).
// Both are empty when Config did not run before.
func presentedCredential(r *http.Request) (kind, keyID string) {
	cfg := ctxkeys.Get(r.Context(), ctxkeys.Config)
	if cfg == nil {
		return "", ""
	}

	// An error is a bearer value too, one that cannot be read.
	if raw, hasBearer, _ := bearerCredential(r); hasBearer {
		if keyID = service.APIKeyIDFromRaw(raw, cfg.APIKeyPrefix); keyID != "" {
			return credentialAPIKey, keyID
		}

		return credentialBearerOther, ""
	}

	cookies := httpcookie.NewAuthCookies(cfg)
	_, hasAccess := cookies.AccessToken(r)
	_, hasRefresh := cookies.RefreshToken(r)

	if hasAccess || hasRefresh {
		return credentialSessionCookie, ""
	}

	return credentialNone, ""
}

func recordCredential(r *http.Request, kind, keyID string) {
	span := trace.SpanFromContext(r.Context())

	if kind != "" {
		span.SetAttributes(attribute.String("credential.kind", kind))
	}

	if keyID != "" {
		span.SetAttributes(attribute.String("api_key.key_id", keyID))
	}
}
