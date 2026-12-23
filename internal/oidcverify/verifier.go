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
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// GoogleIssuer is Google's OpenID Connect issuer and discovery base URL.
const GoogleIssuer = "https://accounts.google.com"

// DefaultTimeout bounds discovery and key fetches for one verification.
const DefaultTimeout = 5 * time.Second

var (
	// ErrIssuerUnavailable means the issuer could not be consulted: discovery
	// failed or did not match the configured issuer, or fetching its signing
	// keys failed at the transport level, timed out, or returned a non-2xx
	// status. It is an operational outage, not a bad token. A failed discovery
	// is not cached, so the next verification retries it.
	ErrIssuerUnavailable = errors.New("oidc issuer unavailable")
	// ErrInvalidIDToken means the token failed signature, issuer, audience,
	// expiry, nonce, or claim checks.
	ErrInvalidIDToken = errors.New("invalid oidc id token")

	// errIssuerHTTPStatus marks an issuer response outside 2xx. The transport
	// returns it as an error so it travels, wrapped, through go-oidc's key
	// fetch to every verification that waited on that fetch.
	errIssuerHTTPStatus = errors.New("oidc issuer returned a non-2xx status")
	errMissingJWKSURI   = errors.New("oidc discovery has no jwks_uri")
)

// signingAlgorithms is the asymmetric allowlist for ID-token signatures; an
// issuer advertising anything else (none, HS256) cannot widen it.
//
//nolint:gochecknoglobals // Immutable allowlist mirroring go-oidc's supported set.
var signingAlgorithms = map[string]bool{
	oidc.RS256: true, oidc.RS384: true, oidc.RS512: true,
	oidc.ES256: true, oidc.ES384: true, oidc.ES512: true,
	oidc.PS256: true, oidc.PS384: true, oidc.PS512: true,
	oidc.EdDSA: true,
}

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
		client: &http.Client{
			Timeout:   DefaultTimeout,
			Transport: statusCheckingTransport{base: telemetry.ExternalHTTPTransport(http.DefaultTransport)},
		},
		timeout: DefaultTimeout,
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

	// go-oidc flattens key-set errors into text, so the key set reports a
	// failed key fetch for this call through outcome instead.
	outcome := &verificationOutcome{}

	token, err := verifier.Verify(context.WithValue(ctx, verificationOutcomeKey{}, outcome), rawIDToken)
	if err != nil {
		if outcome.keysUnavailable != nil {
			return Claims{}, fmt.Errorf("%w: fetch signing keys: %w", ErrIssuerUnavailable, outcome.keysUnavailable)
		}

		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Claims{}, fmt.Errorf("%w: verification timed out: %w", ErrIssuerUnavailable, ctx.Err())
		}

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

	clientCtx := oidc.ClientContext(ctx, v.client)

	provider, err := oidc.NewProvider(clientCtx, v.issuer)
	if err != nil {
		return nil, fmt.Errorf("%w: discovery: %w", ErrIssuerUnavailable, err)
	}

	var metadata struct {
		JWKSURI    string   `json:"jwks_uri"`
		Algorithms []string `json:"id_token_signing_alg_values_supported"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, fmt.Errorf("%w: decode discovery: %w", ErrIssuerUnavailable, err)
	}

	if metadata.JWKSURI == "" {
		return nil, fmt.Errorf("%w: %w", ErrIssuerUnavailable, errMissingJWKSURI)
	}

	// go-oidc still fetches, caches, parses, and verifies the keys; the
	// wrapper only observes whether this call's key fetch failed.
	verifier := oidc.NewVerifier(v.issuer, outcomeKeySet{keys: oidc.NewRemoteKeySet(clientCtx, metadata.JWKSURI)}, &oidc.Config{
		ClientID:             v.clientID,
		SupportedSigningAlgs: allowedAlgorithms(metadata.Algorithms),
	})

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.verifier == nil {
		v.verifier = verifier
	}

	return v.verifier, nil
}

// allowedAlgorithms keeps the advertised algorithms on the asymmetric
// allowlist. An empty result makes go-oidc fall back to RS256.
func allowedAlgorithms(advertised []string) []string {
	allowed := make([]string, 0, len(advertised))

	for _, algorithm := range advertised {
		if signingAlgorithms[algorithm] {
			allowed = append(allowed, algorithm)
		}
	}

	return allowed
}

type verificationOutcomeKey struct{}

// verificationOutcome belongs to one Verify call. go-oidc calls the key set
// synchronously on that call's goroutine, so it needs no locking.
type verificationOutcome struct {
	keysUnavailable error
}

// outcomeKeySet observes go-oidc's remote key set for one verification. When
// concurrent verifications share one in-flight key fetch, go-oidc hands each
// of them that fetch's error, so every caller that depended on a failed fetch
// sees it, and a caller that verified against cached keys, or whose own fetch
// succeeded, sees nothing: unrelated traffic never turns a bad token into an
// outage.
type outcomeKeySet struct {
	keys oidc.KeySet
}

func (s outcomeKeySet) VerifySignature(ctx context.Context, rawJWT string) ([]byte, error) {
	payload, err := s.keys.VerifySignature(ctx, rawJWT)
	if err != nil && keyFetchFailed(err) {
		if outcome, ok := ctx.Value(verificationOutcomeKey{}).(*verificationOutcome); ok {
			outcome.keysUnavailable = err
		}
	}

	return payload, err //nolint:wrapcheck // go-oidc flattens this error; the outcome carries the classification.
}

// keyFetchFailed reports a key fetch that failed at the transport level
// (*url.Error comes only from http.Client.Do), timed out, or returned a
// non-2xx status. A malformed token or a signature no key verifies is not.
func keyFetchFailed(err error) bool {
	var transportErr *url.Error

	return errors.As(err, &transportErr) ||
		errors.Is(err, errIssuerHTTPStatus) ||
		errors.Is(err, context.DeadlineExceeded)
}

// statusCheckingTransport turns issuer responses outside 2xx into transport
// errors so the key fetch's failure is typed rather than only text.
type statusCheckingTransport struct {
	base http.RoundTripper
}

func (t statusCheckingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil {
		return nil, err //nolint:wrapcheck // http.Client wraps transport errors in *url.Error.
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		_ = response.Body.Close()

		return nil, fmt.Errorf("%w: %s", errIssuerHTTPStatus, response.Status)
	}

	return response, nil
}
