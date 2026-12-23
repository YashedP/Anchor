//nolint:testpackage // Tests shorten the private timeout to exercise unreachable discovery quickly.
package oidcverify

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

const (
	testClientID = "client-id"
	testNonce    = "expected-nonce"
	testKeyID    = "issuer-key"
	otherClient  = "other-client"
)

// fakeIssuer is a local OpenID provider serving discovery and JWKS.
type fakeIssuer struct {
	server         *httptest.Server
	key            *rsa.PrivateKey
	discoveryHits  atomic.Int32
	discoveryFails atomic.Bool
	jwksHits       atomic.Int32
	jwksFails      atomic.Bool
	jwksHangs      atomic.Bool
}

// newFakeIssuer starts an issuer that shows each request to the observers first.
func newFakeIssuer(t *testing.T, observers ...func(*http.Request)) *fakeIssuer {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	issuer := &fakeIssuer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		issuer.discoveryHits.Add(1)

		if issuer.discoveryFails.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)

			return
		}

		writeJSON(t, w, map[string]any{
			"issuer":                                issuer.server.URL,
			"jwks_uri":                              issuer.server.URL + "/jwks",
			"authorization_endpoint":                issuer.server.URL + "/authorize",
			"token_endpoint":                        issuer.server.URL + "/token",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		issuer.jwksHits.Add(1)

		if issuer.jwksHangs.Load() {
			<-r.Context().Done()

			return
		}

		if issuer.jwksFails.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)

			return
		}

		writeJSON(t, w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &key.PublicKey, KeyID: testKeyID, Algorithm: string(jose.RS256), Use: "sig"},
		}})
	})
	issuer.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, observe := range observers {
			observe(r)
		}

		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(issuer.server.Close)

	return issuer
}

func (f *fakeIssuer) claims() map[string]any {
	now := time.Now()

	return map[string]any{
		"iss":            f.server.URL,
		"sub":            "provider-subject",
		"aud":            testClientID,
		"azp":            testClientID,
		"exp":            now.Add(time.Hour).Unix(),
		"iat":            now.Unix(),
		"nonce":          testNonce,
		"email":          "user@example.com",
		"email_verified": true,
	}
}

func (f *fakeIssuer) sign(t *testing.T, claims map[string]any) string {
	t.Helper()

	return signWith(t, jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: f.key, KeyID: testKeyID}}, claims)
}

func signWith(t *testing.T, key jose.SigningKey, claims map[string]any) string {
	t.Helper()

	signer, err := jose.NewSigner(key, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatalf("NewSigner() error = %v", err)
	}

	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}

	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatalf("Sign() error = %v", err)
	}

	compact, err := signed.CompactSerialize()
	if err != nil {
		t.Fatalf("CompactSerialize() error = %v", err)
	}

	return compact
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("Encode() error = %v", err)
	}
}

func TestVerifyAcceptsValidToken(t *testing.T) {
	t.Parallel()

	issuer := newFakeIssuer(t)

	got, err := New(issuer.server.URL, testClientID).Verify(context.Background(), issuer.sign(t, issuer.claims()), testNonce)
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}

	want := Claims{Subject: "provider-subject", Email: "user@example.com", EmailVerified: true}
	if got != want {
		t.Fatalf("Verify() = %#v, want %#v", got, want)
	}
}

// Hypothesis: a token that fails any issuer, audience, signature, expiry, or
// nonce binding is accepted as a provider identity, enabling account takeover
// through a token minted for another client, issuer, or login attempt.
func TestVerifyRejectsUntrustedTokens(t *testing.T) {
	t.Parallel()

	issuer := newFakeIssuer(t)

	otherRSA, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	otherEC, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	mutated := func(mutate func(map[string]any)) string {
		claims := issuer.claims()
		mutate(claims)

		return issuer.sign(t, claims)
	}

	tests := []struct {
		name  string
		token string
		nonce string
	}{
		{name: "wrong key with trusted kid", token: signWith(t, jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: otherRSA, KeyID: testKeyID}}, issuer.claims())},
		{name: "wrong key with unknown kid", token: signWith(t, jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: otherRSA, KeyID: "other"}}, issuer.claims())},
		{name: "algorithm not advertised", token: signWith(t, jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: otherEC, KeyID: testKeyID}}, issuer.claims())},
		{name: "symmetric algorithm", token: signWith(t, jose.SigningKey{Algorithm: jose.HS256, Key: []byte("0123456789abcdef0123456789abcdef")}, issuer.claims())},
		{name: "wrong issuer", token: mutated(func(c map[string]any) { c["iss"] = "https://issuer.invalid" })},
		{name: "wrong audience", token: mutated(func(c map[string]any) { c["aud"], c["azp"] = otherClient, otherClient })},
		{name: "audience list without authorized party", token: mutated(func(c map[string]any) {
			c["aud"] = []string{testClientID, otherClient}
			delete(c, "azp")
		})},
		{name: "authorized party is another client", token: mutated(func(c map[string]any) { c["azp"] = otherClient })},
		{name: "expired", token: mutated(func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() })},
		{name: "wrong nonce", token: mutated(func(c map[string]any) { c["nonce"] = "other-nonce" })},
		{name: "missing nonce", token: mutated(func(c map[string]any) { delete(c, "nonce") })},
		{name: "empty expected nonce", token: mutated(func(c map[string]any) { c["nonce"] = "" }), nonce: "-"},
		{name: "missing subject", token: mutated(func(c map[string]any) { delete(c, "sub") })},
		{name: "string email_verified", token: mutated(func(c map[string]any) { c["email_verified"] = "true" })},
		{name: "malformed", token: "not-a-jwt"},
	}

	verifier := New(issuer.server.URL, testClientID)

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			nonce := testNonce
			if test.nonce == "-" {
				nonce = ""
			}

			if _, err := verifier.Verify(context.Background(), test.token, nonce); !errors.Is(err, ErrInvalidIDToken) {
				t.Fatalf("Verify() error = %v, want ErrInvalidIDToken", err)
			}
		})
	}
}

// Hypothesis: an unverified or absent email_verified claim is reported as a
// verified email, letting an unproven address provision or claim an account.
func TestVerifyDoesNotReportUnverifiedEmailAsVerified(t *testing.T) {
	t.Parallel()

	issuer := newFakeIssuer(t)
	verifier := New(issuer.server.URL, testClientID)

	for name, mutate := range map[string]func(map[string]any){
		"false":   func(c map[string]any) { c["email_verified"] = false },
		"missing": func(c map[string]any) { delete(c, "email_verified") },
	} {
		claims := issuer.claims()
		mutate(claims)

		got, err := verifier.Verify(context.Background(), issuer.sign(t, claims), testNonce)
		if err != nil {
			t.Fatalf("%s: Verify() error = %v", name, err)
		}

		if got.EmailVerified {
			t.Fatalf("%s: Verify() EmailVerified = true, want false", name)
		}
	}
}

// Hypothesis: discovery runs at construction, blocking startup on the
// network, or a failed discovery is cached so sign-in stays broken after the
// issuer recovers.
func TestVerifyDiscoversLazilyAndRetriesAfterFailure(t *testing.T) {
	t.Parallel()

	issuer := newFakeIssuer(t)
	issuer.discoveryFails.Store(true)

	verifier := New(issuer.server.URL, testClientID)
	if hits := issuer.discoveryHits.Load(); hits != 0 {
		t.Fatalf("discovery hits after New() = %d, want 0", hits)
	}

	token := issuer.sign(t, issuer.claims())
	if _, err := verifier.Verify(context.Background(), token, testNonce); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Verify() error = %v, want ErrIssuerUnavailable", err)
	}

	issuer.discoveryFails.Store(false)

	for range 2 {
		if _, err := verifier.Verify(context.Background(), token, testNonce); err != nil {
			t.Fatalf("Verify() after recovery error = %v", err)
		}
	}

	if hits := issuer.discoveryHits.Load(); hits != 2 {
		t.Fatalf("discovery hits = %d, want 2 (one failure, one cached success)", hits)
	}
}

// Hypothesis: an issuer that accepts connections but never answers hangs the
// OAuth callback instead of failing within a bounded time.
func TestVerifyBoundsHangingDiscovery(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))

	t.Cleanup(func() {
		close(release)
		server.Close()
	})

	verifier := New(server.URL, testClientID)
	verifier.timeout = 100 * time.Millisecond

	started := time.Now()

	_, err := verifier.Verify(context.Background(), "header.payload.signature", testNonce)
	if !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Verify() error = %v, want ErrIssuerUnavailable", err)
	}

	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("Verify() took %s, want bounded by timeout", elapsed)
	}
}

// Hypothesis: discovery returning a different issuer (a misconfigured or
// spoofed discovery URL) is trusted.
func TestVerifyRejectsDiscoveryIssuerMismatch(t *testing.T) {
	t.Parallel()

	issuer := newFakeIssuer(t)

	_, err := New(issuer.server.URL+"/", testClientID).Verify(context.Background(), issuer.sign(t, issuer.claims()), testNonce)
	if !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Verify() error = %v, want ErrIssuerUnavailable", err)
	}
}

// Hypothesis: an issuer key outage (key endpoint down, failing, or hanging) is
// reported as an invalid token, so an operational incident is logged and
// handled as a user's bad credential.
func TestVerifyReportsSigningKeyOutageAsIssuerUnavailable(t *testing.T) {
	t.Parallel()

	for name, configure := range map[string]func(*fakeIssuer){
		"non-2xx": func(issuer *fakeIssuer) { issuer.jwksFails.Store(true) },
		"hanging": func(issuer *fakeIssuer) { issuer.jwksHangs.Store(true) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			issuer := newFakeIssuer(t)
			configure(issuer)

			verifier := New(issuer.server.URL, testClientID)
			verifier.timeout = 300 * time.Millisecond
			verifier.client.Timeout = 300 * time.Millisecond

			_, err := verifier.Verify(context.Background(), issuer.sign(t, issuer.claims()), testNonce)
			if !errors.Is(err, ErrIssuerUnavailable) || errors.Is(err, ErrInvalidIDToken) {
				t.Fatalf("Verify() error = %v, want only ErrIssuerUnavailable", err)
			}
		})
	}

	t.Run("connection refused", func(t *testing.T) {
		t.Parallel()

		issuer := newFakeIssuer(t)
		verifier := New(issuer.server.URL, testClientID)

		// Discover first, then take the key endpoint away.
		if _, err := verifier.idTokenVerifier(context.Background()); err != nil {
			t.Fatalf("discovery error = %v", err)
		}

		issuer.server.Close()

		_, err := verifier.Verify(context.Background(), issuer.sign(t, issuer.claims()), testNonce)
		if !errors.Is(err, ErrIssuerUnavailable) {
			t.Fatalf("Verify() error = %v, want ErrIssuerUnavailable", err)
		}
	})
}

// Hypothesis: the outage classification leaks between concurrent sign-ins,
// so a genuinely bad token is reported as an outage because another
// verification's key fetch failed at the same time.
func TestVerifyClassifiesKeyOutagePerCall(t *testing.T) {
	t.Parallel()

	issuer := newFakeIssuer(t)
	verifier := New(issuer.server.URL, testClientID)
	verifier.timeout = 2 * time.Second

	// Warm discovery and the key cache.
	if _, err := verifier.Verify(context.Background(), issuer.sign(t, issuer.claims()), testNonce); err != nil {
		t.Fatalf("warm Verify() error = %v", err)
	}

	issuer.jwksFails.Store(true)

	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	// A token under an unknown kid forces a key fetch, which fails.
	rotatedKeyToken := signWith(t, jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: otherKey, KeyID: "rotated"}}, issuer.claims())
	// A token whose signature verifies against the cached key but whose claims
	// are bad never needs the key endpoint.
	expired := issuer.claims()
	expired["exp"] = time.Now().Add(-time.Minute).Unix()
	expiredToken := issuer.sign(t, expired)

	const rounds = 8

	var wait sync.WaitGroup

	for range rounds {
		wait.Go(func() {
			if _, err := verifier.Verify(context.Background(), rotatedKeyToken, testNonce); !errors.Is(err, ErrIssuerUnavailable) {
				t.Errorf("rotated-key Verify() error = %v, want ErrIssuerUnavailable", err)
			}
		})
		wait.Go(func() {
			_, err := verifier.Verify(context.Background(), expiredToken, testNonce)
			if !errors.Is(err, ErrInvalidIDToken) || errors.Is(err, ErrIssuerUnavailable) {
				t.Errorf("expired Verify() error = %v, want only ErrInvalidIDToken during a concurrent outage", err)
			}
		})
	}

	wait.Wait()

	if hits := issuer.jwksHits.Load(); hits < 2 {
		t.Fatalf("jwks hits = %d, want the outage to have been exercised", hits)
	}

	// After recovery, a bad signature under a fetched key set is invalid.
	issuer.jwksFails.Store(false)

	if _, err := verifier.Verify(context.Background(), rotatedKeyToken, testNonce); !errors.Is(err, ErrInvalidIDToken) || errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Verify() after recovery error = %v, want only ErrInvalidIDToken", err)
	}
}
