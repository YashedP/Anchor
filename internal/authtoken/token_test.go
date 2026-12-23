//nolint:testpackage // Forged-token tests need the private signing key and claim types.
package authtoken

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	testIssuer = "https://api.example-product.com"
	// Realistic UUID-shaped identifiers, as the application issues them.
	testSubject   = "3f2b8c4e-9d1a-4e7b-8c6f-2a5d9e0b1c34"
	testSessionID = "7a1c9e2d-4b3f-4a8e-9c5d-6e2f1a0b3d47"
)

func newTestService(t *testing.T, algorithm jose.SignatureAlgorithm, retired ...crypto.PublicKey) *Service {
	t.Helper()

	key, err := GenerateKey(algorithm)
	if err != nil {
		t.Fatalf("GenerateKey(%s) error = %v", algorithm, err)
	}

	keys, err := NewKeySet(key, retired...)
	if err != nil {
		t.Fatalf("NewKeySet() error = %v", err)
	}

	service, err := NewService(keys, testIssuer, 5*time.Minute)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	return service
}

func validClaims(now time.Time) wireClaims {
	return wireClaims{
		Issuer:    testIssuer,
		Subject:   testSubject,
		Audience:  jwt.Audience{testIssuer},
		Expiry:    jwt.NewNumericDate(now.Add(5 * time.Minute)),
		IssuedAt:  jwt.NewNumericDate(now),
		ID:        "token-id",
		SessionID: testSessionID,
		AuthTime:  jwt.NewNumericDate(now),
	}
}

// signWith signs arbitrary claims and headers with an arbitrary key so tests
// can forge tokens the issuer would never produce.
func signWith(t *testing.T, algorithm jose.SignatureAlgorithm, key any, claims any, headers map[jose.HeaderKey]any) string {
	t.Helper()

	options := &jose.SignerOptions{}
	for name, value := range headers {
		options = options.WithHeader(name, value)
	}

	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: algorithm, Key: key}, options)
	if err != nil {
		t.Fatalf("NewSigner(%s) error = %v", algorithm, err)
	}

	value, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatalf("Serialize() error = %v", err)
	}

	return value
}

func activeHeaders(service *Service) map[jose.HeaderKey]any {
	return map[jose.HeaderKey]any{
		jose.HeaderType:       TokenType,
		jose.HeaderKey("kid"): service.keys.active.id,
	}
}

func assertRejected(t *testing.T, service *Service, value string) {
	t.Helper()

	if _, err := service.Verify(value); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Verify() error = %v, want ErrInvalidToken", err)
	}
}

func TestIssueAndVerifyRoundTripForEverySupportedAlgorithm(t *testing.T) {
	t.Parallel()

	for _, algorithm := range []jose.SignatureAlgorithm{AlgorithmMLDSA44, AlgorithmES256, AlgorithmRS256} {
		t.Run(string(algorithm), func(t *testing.T) {
			t.Parallel()

			service := newTestService(t, algorithm)
			authTime := time.Now().Add(-time.Minute)

			token, err := service.Issue(testSubject, testSessionID, authTime, time.Now().Add(time.Hour))
			if err != nil {
				t.Fatalf("Issue() error = %v", err)
			}

			claims, err := service.Verify(token.Value)
			if err != nil {
				t.Fatalf("Verify() error = %v", err)
			}

			if claims.Subject != testSubject || claims.SessionID != testSessionID || claims.TokenID == "" {
				t.Fatalf("claims = %#v", claims)
			}

			if !claims.AuthTime.Equal(authTime.Truncate(time.Second)) {
				t.Fatalf("AuthTime = %s, want %s", claims.AuthTime, authTime.Truncate(time.Second))
			}

			if got := claims.ExpiresAt.Sub(claims.IssuedAt); got != 5*time.Minute {
				t.Fatalf("lifetime = %s, want 5m", got)
			}
		})
	}
}

// Hypothesis: the ML-DSA-44 token outgrows the browser cookie limit.
func TestMLDSA44AccessTokenCookieStaysUnderSizeBudget(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmMLDSA44)

	token, err := service.Issue(testSubject, testSessionID, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	cookie := "__Host-access_token=" + token.Value
	t.Logf("ML-DSA-44 access token cookie is %d bytes", len(cookie))

	if len(cookie) >= 3900 {
		t.Fatalf("access token cookie is %d bytes, want < 3900", len(cookie))
	}

	segments := strings.Split(token.Value, ".")
	if len(segments) != 3 {
		t.Fatalf("token has %d segments, want compact JWS", len(segments))
	}

	payload, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}

	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}

	want := []string{"iss", "sub", "aud", "exp", "iat", "jti", "sid", "auth_time"}
	if len(claims) != len(want) {
		t.Fatalf("claims = %v, want exactly %v", claims, want)
	}

	for _, name := range want {
		if _, ok := claims[name]; !ok {
			t.Fatalf("claims missing %q: %v", name, claims)
		}
	}

	if claims["aud"] != testIssuer || claims["iss"] != testIssuer {
		t.Fatalf("iss/aud = %v/%v, want %s", claims["iss"], claims["aud"], testIssuer)
	}
}

func TestIssuedHeaderIsMinimalAndPinned(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmMLDSA44)

	token, err := service.Issue(testSubject, testSessionID, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(token.Value, ".")[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}

	var header map[string]any
	if err := json.Unmarshal(raw, &header); err != nil {
		t.Fatalf("unmarshal header: %v", err)
	}

	if len(header) != 3 || header["alg"] != "ML-DSA-44" || header["typ"] != TokenType || header["kid"] != service.keys.ActiveKeyID() {
		t.Fatalf("header = %v", header)
	}
}

// Hypothesis: algorithm confusion lets a forged token verify.
func TestVerifyRejectsAlgorithmConfusion(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmES256)
	now := time.Now()

	t.Run("none", func(t *testing.T) {
		t.Parallel()

		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"at+jwt","kid":"` + service.keys.active.id + `"}`))

		payload, err := json.Marshal(validClaims(now))
		if err != nil {
			t.Fatalf("marshal claims: %v", err)
		}

		assertRejected(t, service, header+"."+base64.RawURLEncoding.EncodeToString(payload)+".")
	})

	t.Run("HS256 keyed with the public key", func(t *testing.T) {
		t.Parallel()

		publicDER, err := x509.MarshalPKIXPublicKey(service.keys.active.public)
		if err != nil {
			t.Fatalf("MarshalPKIXPublicKey() error = %v", err)
		}

		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"at+jwt","kid":"` + service.keys.active.id + `"}`))
		payload, _ := json.Marshal(validClaims(now))
		signingInput := header + "." + base64.RawURLEncoding.EncodeToString(payload)
		mac := hmac.New(sha256.New, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))
		_, _ = mac.Write([]byte(signingInput))
		assertRejected(t, service, signingInput+"."+base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	})

	t.Run("header algorithm disagrees with the key", func(t *testing.T) {
		t.Parallel()

		attacker, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("GenerateKey() error = %v", err)
		}

		assertRejected(t, service, signWith(t, jose.RS256, attacker, validClaims(now), activeHeaders(service)))
	})

	t.Run("attacker key under the real kid", func(t *testing.T) {
		t.Parallel()

		attacker, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("GenerateKey() error = %v", err)
		}

		assertRejected(t, service, signWith(t, jose.ES256, attacker, validClaims(now), activeHeaders(service)))
	})
}

// Hypothesis: the verifier trusts a key the token carries or points to.
func TestVerifyIgnoresEmbeddedAndRemoteKeyHeaders(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmES256)

	attacker, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	attackerJWK := jose.JSONWebKey{Key: attacker.Public(), Algorithm: string(jose.ES256)}

	thumbprint, err := attackerJWK.Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatalf("Thumbprint() error = %v", err)
	}

	for name, kid := range map[string]string{
		"real kid":     service.keys.active.id,
		"attacker kid": base64.RawURLEncoding.EncodeToString(thumbprint),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			signer, err := jose.NewSigner(
				jose.SigningKey{Algorithm: jose.ES256, Key: attacker},
				(&jose.SignerOptions{EmbedJWK: true}).
					WithType(TokenType).
					WithHeader(jose.HeaderKey("kid"), kid).
					WithHeader(jose.HeaderKey("jku"), "https://attacker.example/jwks.json").
					WithHeader(jose.HeaderKey("x5u"), "https://attacker.example/cert.pem"),
			)
			if err != nil {
				t.Fatalf("NewSigner() error = %v", err)
			}

			value, err := jwt.Signed(signer).Claims(validClaims(time.Now())).Serialize()
			if err != nil {
				t.Fatalf("Serialize() error = %v", err)
			}

			assertRejected(t, service, value)
		})
	}
}

// Hypothesis: a correctly signed token for another issuer, audience, or
// token type is accepted.
func TestVerifyRequiresExactIssuerAudienceTypeAndClaims(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmMLDSA44)
	now := time.Now()

	tests := map[string]struct {
		mutate  func(*wireClaims)
		headers map[jose.HeaderKey]any
	}{
		"wrong issuer":          {mutate: func(c *wireClaims) { c.Issuer = "https://evil.example.com" }},
		"issuer with slash":     {mutate: func(c *wireClaims) { c.Issuer = testIssuer + "/" }},
		"wrong audience":        {mutate: func(c *wireClaims) { c.Audience = jwt.Audience{"https://other.example.com"} }},
		"missing audience":      {mutate: func(c *wireClaims) { c.Audience = nil }},
		"missing subject":       {mutate: func(c *wireClaims) { c.Subject = "" }},
		"missing session":       {mutate: func(c *wireClaims) { c.SessionID = "" }},
		"missing token id":      {mutate: func(c *wireClaims) { c.ID = "" }},
		"missing expiry":        {mutate: func(c *wireClaims) { c.Expiry = nil }},
		"missing issued at":     {mutate: func(c *wireClaims) { c.IssuedAt = nil }},
		"missing auth time":     {mutate: func(c *wireClaims) { c.AuthTime = nil }},
		"expired beyond leeway": {mutate: func(c *wireClaims) { c.Expiry = jwt.NewNumericDate(now.Add(-Leeway - 2*time.Second)) }},
		"issued in the future":  {mutate: func(c *wireClaims) { c.IssuedAt = jwt.NewNumericDate(now.Add(time.Minute)) }},
		"not yet valid":         {mutate: func(c *wireClaims) { c.NotBefore = jwt.NewNumericDate(now.Add(time.Minute)) }},
		"id token type": {headers: map[jose.HeaderKey]any{
			jose.HeaderType: "JWT", jose.HeaderKey("kid"): service.keys.active.id,
		}},
		"missing type":    {headers: map[jose.HeaderKey]any{jose.HeaderKey("kid"): service.keys.active.id}},
		"missing kid":     {headers: map[jose.HeaderKey]any{jose.HeaderType: TokenType}},
		"unknown kid":     {headers: map[jose.HeaderKey]any{jose.HeaderType: TokenType, jose.HeaderKey("kid"): "unknown"}},
		"case-folded typ": {headers: map[jose.HeaderKey]any{jose.HeaderType: "AT+JWT", jose.HeaderKey("kid"): service.keys.active.id}},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			claims := validClaims(now)
			if test.mutate != nil {
				test.mutate(&claims)
			}

			headers := test.headers
			if headers == nil {
				headers = activeHeaders(service)
			}

			assertRejected(t, service, signWith(t, AlgorithmMLDSA44, service.keys.signingKey, claims, headers))
		})
	}

	t.Run("control: the same forging helper produces an accepted token", func(t *testing.T) {
		t.Parallel()

		if _, err := service.Verify(signWith(t, AlgorithmMLDSA44, service.keys.signingKey, validClaims(now), activeHeaders(service))); err != nil {
			t.Fatalf("Verify() error = %v", err)
		}
	})
}

func TestVerifyAllowsOnlySecondsOfExpiryLeeway(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmES256)
	now := time.Now()
	service.now = func() time.Time { return now }

	claims := validClaims(now)
	claims.Expiry = jwt.NewNumericDate(now.Add(-2 * time.Second))

	if _, err := service.Verify(signWith(t, AlgorithmES256, service.keys.signingKey, claims, activeHeaders(service))); err != nil {
		t.Fatalf("Verify() within leeway error = %v", err)
	}

	claims.Expiry = jwt.NewNumericDate(now.Add(-Leeway - time.Second))
	assertRejected(t, service, signWith(t, AlgorithmES256, service.keys.signingKey, claims, activeHeaders(service)))
}

func TestVerifyRejectsTamperedAndMalformedTokens(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmMLDSA44)

	token, err := service.Issue(testSubject, testSessionID, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	parts := strings.Split(token.Value, ".")
	forgedPayload := []byte(`{"sub":"other-user"}`)

	for name, value := range map[string]string{
		"empty":           "",
		"garbage":         "not-a-token",
		"payload swapped": parts[0] + "." + base64.RawURLEncoding.EncodeToString(forgedPayload) + "." + parts[2],
		"signature cut":   parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-8],
		"oversized":       strings.Repeat("a", maxTokenBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assertRejected(t, service, value)
		})
	}
}

// Hypothesis: key rotation breaks tokens signed before the rotation, or a
// retired key can still sign.
func TestRetiredKeysVerifyButOnlyTheActiveKeySigns(t *testing.T) {
	t.Parallel()

	previous := newTestService(t, AlgorithmMLDSA44)

	oldToken, err := previous.Issue(testSubject, testSessionID, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	rotated := newTestService(t, AlgorithmES256, previous.keys.signingKey.Public())
	if _, err := rotated.Verify(oldToken.Value); err != nil {
		t.Fatalf("Verify(token from retired key) error = %v", err)
	}

	newToken, err := rotated.Issue(testSubject, testSessionID, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	if !strings.Contains(newToken.Value, ".") || rotated.keys.ActiveAlgorithm() != AlgorithmES256 {
		t.Fatal("rotated service did not sign with the active key")
	}

	if _, err := previous.Verify(newToken.Value); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("previous service verified a token from an unknown key: %v", err)
	}

	unrelated := newTestService(t, AlgorithmMLDSA44)
	assertRejected(t, unrelated, oldToken.Value)
}

func TestJWKSPublishesThumbprintKeyIDsWithoutPrivateMaterial(t *testing.T) {
	t.Parallel()

	retired, err := GenerateKey(AlgorithmRS256)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	service := newTestService(t, AlgorithmMLDSA44, retired.Public())

	var document struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(service.JWKS(), &document); err != nil {
		t.Fatalf("unmarshal JWKS: %v", err)
	}

	if len(document.Keys) != 2 {
		t.Fatalf("JWKS keys = %d, want active plus retired", len(document.Keys))
	}

	active := document.Keys[0]
	if active["kty"] != "AKP" || active["alg"] != "ML-DSA-44" || active["use"] != "sig" || active["kid"] != service.keys.ActiveKeyID() {
		t.Fatalf("active JWK = %v", active)
	}

	// RFC 9964 thumbprint input: required members in lexicographic order.
	publicKey, ok := active["pub"].(string)
	if !ok {
		t.Fatalf("active JWK pub = %v", active["pub"])
	}

	input := `{"alg":"ML-DSA-44","kty":"AKP","pub":"` + publicKey + `"}`

	sum := sha256.Sum256([]byte(input))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); active["kid"] != want {
		t.Fatalf("kid = %v, want RFC 7638 thumbprint %s", active["kid"], want)
	}

	if document.Keys[1]["kty"] != "RSA" || document.Keys[1]["alg"] != "RS256" {
		t.Fatalf("retired JWK = %v", document.Keys[1])
	}

	for _, key := range document.Keys {
		for _, private := range []string{"priv", "d", "p", "q", "dp", "dq", "qi"} {
			if _, ok := key[private]; ok {
				t.Fatalf("JWKS exposes private member %q", private)
			}
		}
	}
}

func TestPEMRoundTripAndSingleLineEnvForm(t *testing.T) {
	t.Parallel()

	for _, algorithm := range []jose.SignatureAlgorithm{AlgorithmMLDSA44, AlgorithmES256, AlgorithmRS256} {
		t.Run(string(algorithm), func(t *testing.T) {
			t.Parallel()

			key, err := GenerateKey(algorithm)
			if err != nil {
				t.Fatalf("GenerateKey() error = %v", err)
			}

			encoded, err := MarshalPrivateKeyPEM(key)
			if err != nil {
				t.Fatalf("MarshalPrivateKeyPEM() error = %v", err)
			}

			singleLine := strings.ReplaceAll(strings.TrimSpace(string(encoded)), "\n", `\n`)
			for _, form := range [][]byte{encoded, []byte(singleLine)} {
				parsed, err := ParsePrivateKeyPEM(form)
				if err != nil {
					t.Fatalf("ParsePrivateKeyPEM() error = %v", err)
				}

				original, _ := NewKeySet(key)

				reparsed, _ := NewKeySet(parsed)
				if original.ActiveKeyID() != reparsed.ActiveKeyID() {
					t.Fatal("parsed key differs from generated key")
				}
			}

			public, err := MarshalPublicKeyPEM(key.Public())
			if err != nil {
				t.Fatalf("MarshalPublicKeyPEM() error = %v", err)
			}

			keys, err := ParsePublicKeysPEM(append(public, public...))
			if err != nil || len(keys) != 2 {
				t.Fatalf("ParsePublicKeysPEM() = %d keys, %v", len(keys), err)
			}
		})
	}
}

// Hypothesis: a weak or unlisted algorithm sneaks in through key loading.
func TestKeyLoadingRejectsUnsupportedKeys(t *testing.T) {
	t.Parallel()

	mldsa65, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatalf("GenerateKey(ML-DSA-65) error = %v", err)
	}

	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey(P-384) error = %v", err)
	}

	rsa1024, err := rsa.GenerateKey(rand.Reader, 1024) //nolint:gosec // Deliberately weak key to prove rejection.
	if err != nil {
		t.Fatalf("GenerateKey(RSA-1024) error = %v", err)
	}

	_, ed25519Key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey(Ed25519) error = %v", err)
	}

	for name, key := range map[string]crypto.Signer{
		"ML-DSA-65": mldsa65,
		"P-384":     p384,
		"RSA-1024":  rsa1024,
		"Ed25519":   ed25519Key,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			der, err := x509.MarshalPKCS8PrivateKey(key)
			if err != nil {
				t.Fatalf("MarshalPKCS8PrivateKey() error = %v", err)
			}

			encoded := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
			if _, err := ParsePrivateKeyPEM(encoded); !errors.Is(err, ErrUnsupportedKey) {
				t.Fatalf("ParsePrivateKeyPEM() error = %v, want ErrUnsupportedKey", err)
			}

			if _, err := NewKeySet(key); !errors.Is(err, ErrUnsupportedKey) {
				t.Fatalf("NewKeySet() error = %v, want ErrUnsupportedKey", err)
			}
		})
	}

	if _, err := ParsePrivateKeyPEM([]byte("not pem")); !errors.Is(err, ErrInvalidKeyPEM) {
		t.Fatalf("ParsePrivateKeyPEM(garbage) error = %v, want ErrInvalidKeyPEM", err)
	}

	if _, err := ParseAlgorithm("HS256"); !errors.Is(err, ErrUnsupportedAlgorithm) {
		t.Fatalf("ParseAlgorithm(HS256) error = %v, want ErrUnsupportedAlgorithm", err)
	}
}

// Hypothesis: a token that expired, or one of a replaced key, cannot be told from
// a forged one, or a forged one passes for expired.
func TestVerifySaysWhichKindOfRefusal(t *testing.T) {
	t.Parallel()

	service, stranger := newTestService(t, AlgorithmES256), newTestService(t, AlgorithmES256)

	token, err := service.Issue(testSubject, testSessionID, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	_, unknown := stranger.Verify(token.Value)

	service.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	_, expired := service.Verify(token.Value)

	header, payload, _ := strings.Cut(token.Value, ".")
	payload, signature, _ := strings.Cut(payload, ".")
	forgery := header + "." + payload + "." + strings.Repeat("A", len(signature))
	_, forged := service.Verify(forgery)
	_, forgedUnknown := stranger.Verify(forgery) // The key's name is read before the signature.

	service.now = func() time.Time { return time.Now().Add(-24 * time.Hour) }
	_, early := service.Verify(token.Value)

	for name, test := range map[string]struct {
		err              error
		expired, unknown bool
	}{
		"unknown key": {unknown, false, true}, "forged with an unknown key": {forgedUnknown, false, true}, "expired": {expired, true, false}, "forged": {forged, false, false}, "not yet valid": {early, false, false},
	} {
		if !errors.Is(test.err, ErrInvalidToken) || errors.Is(test.err, ErrTokenExpired) != test.expired || errors.Is(test.err, ErrUnknownKey) != test.unknown {
			t.Errorf("%s: %v", name, test.err)
		}
	}
}
