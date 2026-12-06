package model

// CredentialKind identifies the credential that authenticated a request.
type CredentialKind string

const (
	CredentialKindSession CredentialKind = "session"
	CredentialKindAPIKey  CredentialKind = "api_key"
)

// Principal is the authenticated caller of one request. The zero value is an
// anonymous caller.
type Principal struct {
	// Subject is the authenticated user's ID.
	Subject string
	// Kind is the credential that authenticated the caller.
	Kind CredentialKind
	// SessionID is the session row ID for session principals.
	SessionID string
	// CredentialID is the API key ID for API-key principals.
	CredentialID string
	// Scopes are the actions granted to API-key principals.
	Scopes APIKeyActions
}

// Authenticated reports whether the principal identifies a user.
func (p Principal) Authenticated() bool {
	return p.Subject != ""
}

// HasSession reports whether a browser session authenticated the principal.
func (p Principal) HasSession() bool {
	return p.Kind == CredentialKindSession && p.SessionID != ""
}
