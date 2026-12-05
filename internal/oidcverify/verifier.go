// Package oidcverify verifies inbound OpenID Connect ID tokens from any issuer
// through discovery and JWKS. It holds no provider-specific rules: Google is
// configured only by its issuer URL and client ID.
package oidcverify

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// GoogleIssuer is Google's OpenID Connect issuer and discovery base URL.
const GoogleIssuer = "https://accounts.google.com"

// DefaultTimeout bounds discovery and key fetches for one verification.
const DefaultTimeout = 5 * time.Second

var (
	// ErrDiscoveryUnavailable means the issuer's discovery document could not
	// be fetched or did not match the configured issuer. Nothing is cached, so
	// the next verification retries discovery.
	ErrDiscoveryUnavailable = errors.New("oidc discovery unavailable")
	// ErrInvalidIDToken means the token failed signature, issuer, audience,
	// expiry, nonce, or claim checks.
	ErrInvalidIDToken = errors.New("invalid oidc id token")
)

// Claims are the identity claims the backend consumes from a verified ID token.
type Claims struct {
	Subject       string
	Email         string
	EmailVerified bool
}

// Verifier verifies ID tokens for one issuer and client ID. Discovery runs
// lazily on first use, so process start never depends on the network.
type Verifier struct {
	issuer   string
	clientID string
	client   *http.Client
	timeout  time.Duration

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier
}

// New returns a verifier for issuer whose tokens must name clientID as audience.
func New(issuer, clientID string) *Verifier {
	return &Verifier{
		issuer:   issuer,
		clientID: clientID,
		client:   &http.Client{Timeout: DefaultTimeout},
		timeout:  DefaultTimeout,
	}
}

// Verify checks rawIDToken's signature against the issuer's published keys and
// its issuer, audience, expiry, and nonce, then returns its identity claims.
// email_verified is true only when the token says so as a JSON boolean.
func (v *Verifier) Verify(ctx context.Context, rawIDToken, expectedNonce string) (Claims, error) {
	ctx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()

	verifier, err := v.idTokenVerifier(ctx)
	if err != nil {
		return Claims{}, err
	}

	token, err := verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return Claims{}, fmt.Errorf("%w: %w", ErrInvalidIDToken, err)
	}

	if expectedNonce == "" || subtle.ConstantTimeCompare([]byte(token.Nonce), []byte(expectedNonce)) != 1 {
		return Claims{}, fmt.Errorf("%w: nonce mismatch", ErrInvalidIDToken)
	}

	var raw struct {
		AuthorizedParty *string `json:"azp"`
		Email           any     `json:"email"`
		EmailVerified   any     `json:"email_verified"`
	}
	if err := token.Claims(&raw); err != nil {
		return Claims{}, fmt.Errorf("%w: decode claims: %w", ErrInvalidIDToken, err)
	}

	// go-oidc accepts any audience list containing the client ID; OIDC Core
	// 3.1.3.7 additionally binds a multi-audience token to this client via azp.
	if (raw.AuthorizedParty != nil && *raw.AuthorizedParty != v.clientID) ||
		(len(token.Audience) > 1 && raw.AuthorizedParty == nil) {
		return Claims{}, fmt.Errorf("%w: authorized party mismatch", ErrInvalidIDToken)
	}

	claims := Claims{Subject: strings.TrimSpace(token.Subject)}
	if claims.Subject == "" {
		return Claims{}, fmt.Errorf("%w: missing subject", ErrInvalidIDToken)
	}

	if raw.Email != nil {
		email, ok := raw.Email.(string)
		if !ok {
			return Claims{}, fmt.Errorf("%w: email is not a string", ErrInvalidIDToken)
		}

		claims.Email = email
	}

	if raw.EmailVerified != nil {
		verified, ok := raw.EmailVerified.(bool)
		if !ok {
			return Claims{}, fmt.Errorf("%w: email_verified is not a boolean", ErrInvalidIDToken)
		}

		claims.EmailVerified = verified
	}

	return claims, nil
}

// idTokenVerifier returns the cached verifier, running discovery on first use.
// The lock is not held during discovery, so a slow issuer cannot serialize
// concurrent callbacks; a failed discovery is not cached.
func (v *Verifier) idTokenVerifier(ctx context.Context) (*oidc.IDTokenVerifier, error) {
	v.mu.Lock()
	cached := v.verifier
	v.mu.Unlock()

	if cached != nil {
		return cached, nil
	}

	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, v.client), v.issuer)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDiscoveryUnavailable, err)
	}

	verifier := provider.Verifier(&oidc.Config{ClientID: v.clientID})

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.verifier == nil {
		v.verifier = verifier
	}

	return v.verifier, nil
}
