//nolint:testpackage // Forged-token tests need the private signing key and claim types.
package authtoken

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const base64URLAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

func issueTestToken(t *testing.T, service *Service) []string {
	t.Helper()

	token, err := service.Issue(testSubject, testSessionID, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	if _, err := service.Verify(token.Value); err != nil {
		t.Fatalf("Verify(issued) error = %v", err)
	}

	return strings.Split(token.Value, ".")
}

func withSegment(segments []string, index int, value string) string {
	changed := append([]string(nil), segments...)
	changed[index] = value

	return strings.Join(changed, ".")
}

// sameBytesOtherLastChar returns an encoding of segment that differs only in
// its last character and decodes, leniently, to the same bytes: the unused
// trailing bits are no longer zero.
func sameBytesOtherLastChar(t *testing.T, segment string) (string, bool) {
	t.Helper()

	want, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		t.Fatalf("decode segment: %v", err)
	}

	for _, character := range base64URLAlphabet {
		candidate := segment[:len(segment)-1] + string(character)
		if candidate == segment {
			continue
		}

		if got, err := base64.RawURLEncoding.DecodeString(candidate); err == nil && string(got) == string(want) {
			return candidate, true
		}
	}

	return "", false
}

// Hypothesis: the verifier accepts several encodings of one token (padding,
// non-zero trailing bits, whitespace, the standard alphabet), so a token
// string is not a unique key for revocation lists or logs.
func TestVerifyRejectsNonCanonicalBase64URL(t *testing.T) {
	t.Parallel()

	for _, algorithm := range []jose.SignatureAlgorithm{AlgorithmMLDSA44, AlgorithmES256, AlgorithmRS256} {
		t.Run(string(algorithm), func(t *testing.T) {
			t.Parallel()

			service := newTestService(t, algorithm)
			segments := issueTestToken(t, service)
			trailingBitVariants := 0

			for index, name := range []string{"header", "payload", "signature"} {
				segment := segments[index]

				variants := map[string]string{
					"padding":                paddedBase64(segment),
					"single padding":         segment + "=",
					"CRLF inside":            segment[:4] + "\r\n" + segment[4:],
					"LF at end":              segment + "\n",
					"space inside":           segment[:4] + " " + segment[4:],
					"standard alphabet plus": segment[:2] + "+" + segment[3:],
					"standard alphabet /":    segment[:2] + "/" + segment[3:],
					"one char past a block":  segment + strings.Repeat("A", (5-len(segment)%4)%4),
				}

				if variant, ok := sameBytesOtherLastChar(t, segment); ok {
					variants["non-zero trailing bits"] = variant
					trailingBitVariants++
				}

				for variantName, variant := range variants {
					assertRejectedValue(t, service, name+" "+variantName, withSegment(segments, index, variant))
				}
			}

			if trailingBitVariants == 0 {
				t.Fatal("no segment had unused trailing bits; the trailing-bit case was not exercised")
			}
		})
	}
}

// Hypothesis: a validly signed token with an oversized header or payload is
// decoded and parsed in full before it is rejected, or accepted outright.
func TestVerifyBoundsHeaderAndPayloadBeforeDecoding(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmES256)
	now := time.Now()

	t.Run("oversized header signed by the real key", func(t *testing.T) {
		t.Parallel()

		headers := activeHeaders(service)
		headers[jose.HeaderKey("x")] = strings.Repeat("a", maxHeaderSegmentBytes)
		assertRejected(t, service, signWith(t, AlgorithmES256, service.keys.signingKey, validClaims(now), headers))
	})

	for name, mutate := range map[string]func(*wireClaims){
		"long subject":    func(c *wireClaims) { c.Subject = strings.Repeat("a", 4000) },
		"long session ID": func(c *wireClaims) { c.SessionID = strings.Repeat("a", MaxIdentifierBytes+1) },
		"long token ID":   func(c *wireClaims) { c.ID = strings.Repeat("a", 512) },
	} {
		t.Run(name+" signed by the real key", func(t *testing.T) {
			t.Parallel()

			claims := validClaims(now)
			mutate(&claims)
			assertRejected(t, service, signWith(t, AlgorithmES256, service.keys.signingKey, claims, activeHeaders(service)))
		})
	}

	t.Run("deeply nested payload", func(t *testing.T) {
		t.Parallel()

		segments := issueTestToken(t, service)
		nested := base64.RawURLEncoding.EncodeToString([]byte(`{"x":` + strings.Repeat("[", 3000) + strings.Repeat("]", 3000) + `}`))
		assertRejected(t, service, withSegment(segments, 1, nested))
	})

	t.Run("control: maximal identifiers still verify", func(t *testing.T) {
		t.Parallel()

		identifier := strings.Repeat("a", MaxIdentifierBytes)

		token, err := service.Issue(identifier, identifier, now, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("Issue() error = %v", err)
		}

		if _, err := service.Verify(token.Value); err != nil {
			t.Fatalf("Verify() error = %v", err)
		}

		if len(token.Value) > service.MaxTokenBytes() {
			t.Fatalf("issued token is %d bytes, above the measured worst case %d", len(token.Value), service.MaxTokenBytes())
		}
	})

	t.Run("issue refuses identifiers the verifier would reject", func(t *testing.T) {
		t.Parallel()

		long := strings.Repeat("a", MaxIdentifierBytes+1)
		for _, ids := range [][2]string{{long, testSessionID}, {testSubject, long}} {
			if _, err := service.Issue(ids[0], ids[1], now, now.Add(time.Hour)); !errors.Is(err, ErrIdentifierTooLong) {
				t.Fatalf("Issue(%d, %d bytes) error = %v, want ErrIdentifierTooLong", len(ids[0]), len(ids[1]), err)
			}
		}
	})
}

// Hypothesis: a token minted for several audiences, one of them ours, is
// accepted although the docs promise an exact audience.
func TestVerifyRequiresExactlyTheExpectedAudience(t *testing.T) {
	t.Parallel()

	service := newTestService(t, AlgorithmES256)
	now := time.Now()

	for name, test := range map[string]struct {
		audience jwt.Audience
		accepted bool
	}{
		"single string":                {audience: jwt.Audience{testIssuer}, accepted: true},
		"other audience first":         {audience: jwt.Audience{"https://evil.example.com", testIssuer}},
		"other audience second":        {audience: jwt.Audience{testIssuer, "https://evil.example.com"}},
		"ours twice":                   {audience: jwt.Audience{testIssuer, testIssuer}},
		"empty":                        {audience: jwt.Audience{}},
		"empty string":                 {audience: jwt.Audience{""}},
		"case-folded":                  {audience: jwt.Audience{strings.ToUpper(testIssuer)}},
		"trailing slash":               {audience: jwt.Audience{testIssuer + "/"}},
		"ours plus empty":              {audience: jwt.Audience{testIssuer, ""}},
		"three audiences, ours middle": {audience: jwt.Audience{"a", testIssuer, "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			claims := validClaims(now)
			claims.Audience = test.audience
			value := signWith(t, AlgorithmES256, service.keys.signingKey, claims, activeHeaders(service))

			_, err := service.Verify(value)
			if test.accepted && err != nil {
				t.Fatalf("Verify() error = %v, want accepted", err)
			}

			if !test.accepted && !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("Verify() error = %v, want ErrInvalidToken", err)
			}
		})
	}

	t.Run("one-element array", func(t *testing.T) {
		t.Parallel()

		signer, err := jose.NewSigner(
			jose.SigningKey{Algorithm: AlgorithmES256, Key: service.keys.signingKey},
			(&jose.SignerOptions{}).WithType(TokenType).WithHeader(jose.HeaderKey("kid"), service.keys.active.id),
		)
		if err != nil {
			t.Fatalf("NewSigner() error = %v", err)
		}

		unix := strconv.FormatInt(now.Unix(), 10)
		payload := `{"iss":"` + testIssuer + `","sub":"` + testSubject + `","aud":["` + testIssuer + `"],"exp":` +
			strconv.FormatInt(now.Add(time.Minute).Unix(), 10) + `,"iat":` + unix + `,"jti":"j","sid":"` + testSessionID +
			`","auth_time":` + unix + `}`

		signed, err := signer.Sign([]byte(payload))
		if err != nil {
			t.Fatalf("Sign() error = %v", err)
		}

		value, err := signed.CompactSerialize()
		if err != nil {
			t.Fatalf("CompactSerialize() error = %v", err)
		}

		if _, err := service.Verify(value); err != nil {
			t.Fatalf("Verify(aud as one-element array) error = %v", err)
		}
	})
}

// rsaPublicStub is an RSA "private key" whose public half carries an arbitrary
// exponent; only Public is used before the key set rejects it.
type rsaPublicStub struct{ public *rsa.PublicKey }

func (s rsaPublicStub) Public() crypto.PublicKey { return s.public }

var errNotSigningKey = errors.New("not a signing key")

func (rsaPublicStub) Sign(io.Reader, []byte, crypto.SignerOpts) ([]byte, error) {
	return nil, errNotSigningKey
}

// Hypothesis: an RSA key with a small or unusual public exponent (e = 3 makes
// signature forgery practical for some verifiers) is accepted as the active or
// a retired key.
func TestKeyLoadingRejectsRSAExponentsOtherThan65537(t *testing.T) {
	t.Parallel()

	generated, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	for _, exponent := range []int{3, 5, 17, 257, 65539, 1<<31 - 1} {
		t.Run(strconv.Itoa(exponent), func(t *testing.T) {
			t.Parallel()

			public := &rsa.PublicKey{N: new(big.Int).Set(generated.N), E: exponent}

			if _, err := NewKeySet(rsaPublicStub{public: public}); !errors.Is(err, ErrUnsupportedKey) {
				t.Fatalf("NewKeySet(active e=%d) error = %v, want ErrUnsupportedKey", exponent, err)
			}

			active, err := GenerateKey(AlgorithmMLDSA44)
			if err != nil {
				t.Fatalf("GenerateKey() error = %v", err)
			}

			if _, err := NewKeySet(active, public); !errors.Is(err, ErrUnsupportedKey) {
				t.Fatalf("NewKeySet(retired e=%d) error = %v, want ErrUnsupportedKey", exponent, err)
			}

			der, err := x509.MarshalPKIXPublicKey(public)
			if err != nil {
				t.Fatalf("MarshalPKIXPublicKey() error = %v", err)
			}

			if _, err := ParsePublicKeysPEM(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})); !errors.Is(err, ErrUnsupportedKey) {
				t.Fatalf("ParsePublicKeysPEM(e=%d) error = %v, want ErrUnsupportedKey", exponent, err)
			}
		})
	}

	t.Run("control: 65537", func(t *testing.T) {
		t.Parallel()

		if _, err := NewKeySet(generated); err != nil {
			t.Fatalf("NewKeySet(e=65537) error = %v", err)
		}
	})
}

// Hypothesis: the measured worst case understates a real token, so the
// startup cookie check passes a configuration whose cookies browsers drop.
func TestMaxTokenBytesBoundsEveryIssuedToken(t *testing.T) {
	t.Parallel()

	for _, algorithm := range []jose.SignatureAlgorithm{AlgorithmMLDSA44, AlgorithmES256, AlgorithmRS256} {
		t.Run(string(algorithm), func(t *testing.T) {
			t.Parallel()

			service := newTestService(t, algorithm)
			identifier := strings.Repeat("a", MaxIdentifierBytes)
			farFuture := time.Unix(worstCaseNumericDate, 0)

			token, err := service.Issue(identifier, identifier, farFuture, farFuture.Add(time.Hour))
			if err != nil {
				t.Fatalf("Issue() error = %v", err)
			}

			if len(token.Value) > service.MaxTokenBytes() {
				t.Fatalf("token is %d bytes, measured worst case %d", len(token.Value), service.MaxTokenBytes())
			}
		})
	}
}

func assertRejectedValue(t *testing.T, service *Service, name, value string) {
	t.Helper()

	if _, err := service.Verify(value); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("Verify(%s) error = %v, want ErrInvalidToken", name, err)
	}
}

// paddedBase64 adds the "=" padding standard base64 would use, or a whole
// padding block when the segment is already a multiple of four.
func paddedBase64(segment string) string {
	if missing := (4 - len(segment)%4) % 4; missing != 0 {
		return segment + strings.Repeat("=", missing)
	}

	return segment + "===="
}

// JSON escaping (<, >, & become six bytes each) can make an identifier within
// MaxIdentifierBytes produce a payload longer than the measured worst case.
// Issue must refuse it instead of signing a token Verify would reject.
func TestIssueNeverSignsATokenItsVerifierRejects(t *testing.T) {
	t.Parallel()

	service := newTestService(t, jose.ES256)
	now := time.Now()

	for _, identifier := range []string{
		strings.Repeat("<", MaxIdentifierBytes),
		strings.Repeat("&", MaxIdentifierBytes),
		strings.Repeat("<", 30),
		strings.Repeat("x", MaxIdentifierBytes),
		testSubject,
	} {
		token, err := service.Issue(identifier, testSessionID, now, now.Add(time.Hour))
		if err != nil {
			continue
		}

		if _, err := service.Verify(token.Value); err != nil {
			t.Fatalf("Issue signed a token for a %d-byte subject that Verify rejects: %v", len(identifier), err)
		}
	}

	if _, err := service.Issue(testSubject, testSessionID, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("Issue() for ordinary identifiers error = %v", err)
	}
}
