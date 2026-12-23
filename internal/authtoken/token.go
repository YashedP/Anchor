package authtoken

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	// TokenType is the RFC 9068 media type carried in the JWS typ header.
	TokenType = "at+jwt"
	// Leeway is the clock skew tolerated for exp, iat, and nbf.
	Leeway = 5 * time.Second

	tokenIDBytes = 16
	// maxTokenBytes bounds parsing work; an ML-DSA-44 token is about 3.5 KB.
	maxTokenBytes = 8 << 10
	// maxHeaderSegmentBytes bounds the encoded JWS header before it is decoded.
	// The issued header ({"alg","kid","typ"}) encodes to about 120 bytes.
	maxHeaderSegmentBytes = 256
	// MaxIdentifierBytes bounds the sub and sid claims. The application issues
	// 36-byte UUIDs; the bound leaves room without letting a payload grow.
	MaxIdentifierBytes = 64
	// worstCaseNumericDate is the widest NumericDate an issued token carries:
	// ten digits, which lasts until the year 2286.
	worstCaseNumericDate = 9_999_999_999
)

var (
	// ErrInvalidToken reports any access token that must not authenticate a request.
	ErrInvalidToken = errors.New("invalid access token")
	// ErrTokenExpired and ErrUnknownKey are kinds of ErrInvalidToken, for the log
	// alone: a caller of the API is never told which check failed.
	ErrTokenExpired = fmt.Errorf("%w: expired", ErrInvalidToken)
	ErrUnknownKey   = fmt.Errorf("%w: signed with an unknown key", ErrInvalidToken)
	// ErrSessionEnded reports that the session expires before an access token
	// issued now could live a whole second, so no token is issued.
	ErrSessionEnded = errors.New("session ends before an access token can be issued")
	// ErrIdentifierTooLong reports a subject or session ID longer than
	// MaxIdentifierBytes, which the verifier's payload bound would reject.
	ErrIdentifierTooLong = errors.New("access-token subject or session ID is too long")
)

// acceptedAlgorithms is the parser allowlist. It excludes none and every
// symmetric algorithm; the key found by kid then pins the exact algorithm.
//
//nolint:gochecknoglobals // Immutable allowlist shared by every verification.
var acceptedAlgorithms = []jose.SignatureAlgorithm{AlgorithmMLDSA44, AlgorithmES256, AlgorithmRS256}

// Token is a signed access token and its expiry.
type Token struct {
	Value     string
	ExpiresAt time.Time
}

// Claims are the verified claims an access token carries about its session.
type Claims struct {
	Subject   string
	SessionID string
	TokenID   string
	IssuedAt  time.Time
	ExpiresAt time.Time
	AuthTime  time.Time
}

// wireClaims is the complete, minimal claim set. It must stay small: an
// ML-DSA-44 signature alone is 2,420 bytes and the token travels in a cookie.
type wireClaims struct {
	Issuer    string           `json:"iss"`
	Subject   string           `json:"sub"`
	Audience  jwt.Audience     `json:"aud"`
	Expiry    *jwt.NumericDate `json:"exp"`
	IssuedAt  *jwt.NumericDate `json:"iat"`
	NotBefore *jwt.NumericDate `json:"nbf,omitempty"`
	ID        string           `json:"jti"`
	SessionID string           `json:"sid"`
	AuthTime  *jwt.NumericDate `json:"auth_time"`
}

// Service issues and verifies access tokens for one issuer and audience.
type Service struct {
	keys     *KeySet
	signer   jose.Signer
	issuer   string
	audience string
	ttl      time.Duration
	now      func() time.Time
	// maxPayloadSegment is the encoded length of the widest payload this
	// service issues; longer payloads are rejected before they are decoded.
	maxPayloadSegment int
	// maxTokenBytes is the length of the widest token this service issues.
	maxTokenBytes int
}

// NewService creates an access-token service. issuer is also the default audience.
func NewService(keys *KeySet, issuer string, ttl time.Duration) (*Service, error) {
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: keys.active.algorithm, Key: keys.signingKey},
		(&jose.SignerOptions{}).WithType(TokenType).WithHeader(jose.HeaderKey("kid"), keys.active.id),
	)
	if err != nil {
		return nil, fmt.Errorf("create access-token signer: %w", err)
	}

	service := &Service{
		keys:     keys,
		signer:   signer,
		issuer:   issuer,
		audience: issuer,
		ttl:      ttl,
		now:      time.Now,
	}

	if err := service.measureWorstCase(); err != nil {
		return nil, err
	}

	return service, nil
}

// MaxTokenBytes is the length of the widest access token this service issues
// for its issuer and active key. Startup checks it against the cookie limit.
func (s *Service) MaxTokenBytes() int {
	return s.maxTokenBytes
}

// Issuer returns the iss value, which is also the default audience.
func (s *Service) Issuer() string {
	return s.issuer
}

// JWKS returns the public verification key set.
func (s *Service) JWKS() []byte {
	return s.keys.JWKS()
}

// Lifetime is the configured access-token lifetime.
func (s *Service) Lifetime() time.Duration {
	return s.ttl
}

// Issue signs an access token for one session. The token expires after the
// configured lifetime or at sessionExpiresAt, whichever is earlier, so it never
// outlives its session.
func (s *Service) Issue(subject, sessionID string, authTime, sessionExpiresAt time.Time) (Token, error) {
	if len(subject) > MaxIdentifierBytes || len(sessionID) > MaxIdentifierBytes {
		return Token{}, ErrIdentifierTooLong
	}

	now := s.now().UTC().Truncate(time.Second)

	expiresAt := now.Add(s.ttl)
	if limit := sessionExpiresAt.UTC().Truncate(time.Second); limit.Before(expiresAt) {
		expiresAt = limit
	}

	if !expiresAt.After(now) {
		return Token{}, ErrSessionEnded
	}

	tokenID, err := newTokenID()
	if err != nil {
		return Token{}, err
	}

	value, err := jwt.Signed(s.signer).Claims(wireClaims{
		Issuer:    s.issuer,
		Subject:   subject,
		Audience:  jwt.Audience{s.audience},
		Expiry:    jwt.NewNumericDate(expiresAt),
		IssuedAt:  jwt.NewNumericDate(now),
		ID:        tokenID,
		SessionID: sessionID,
		AuthTime:  jwt.NewNumericDate(authTime.UTC().Truncate(time.Second)),
	}).Serialize()
	if err != nil {
		return Token{}, fmt.Errorf("sign access token: %w", err)
	}

	// JSON escaping can lengthen an identifier past the measured worst case;
	// never issue a token this service's own verifier would reject.
	if len(value) > s.maxTokenBytes {
		return Token{}, fmt.Errorf("sign access token: %w", ErrInvalidToken)
	}

	return Token{Value: value, ExpiresAt: expiresAt}, nil
}

// Verify checks an access token's signature and claims without any storage
// lookup. Before anything is decoded, the header and payload segments are
// bounded and every segment must be canonical unpadded base64url. The kid
// selects the key, the key pins the algorithm, embedded key headers (jwk, jku,
// x5u, x5c) are ignored, typ must be at+jwt, iss must match exactly, and aud
// must be exactly the one expected audience.
func (s *Service) Verify(value string) (Claims, error) {
	if !s.wellFormed(value) {
		return Claims{}, ErrInvalidToken
	}

	parsed, err := jwt.ParseSigned(value, acceptedAlgorithms)
	if err != nil || len(parsed.Headers) != 1 {
		return Claims{}, ErrInvalidToken
	}

	header := parsed.Headers[0]

	key, ok := s.keys.lookup(header.KeyID)
	if !ok {
		return Claims{}, ErrUnknownKey
	}

	if header.Algorithm != string(key.algorithm) {
		return Claims{}, ErrInvalidToken
	}

	if typ, _ := header.ExtraHeaders[jose.HeaderType].(string); typ != TokenType {
		return Claims{}, ErrInvalidToken
	}

	var claims wireClaims
	if err := parsed.Claims(key.public, &claims); err != nil {
		return Claims{}, ErrInvalidToken
	}

	if err := s.validateClaims(claims); err != nil {
		return Claims{}, err
	}

	return Claims{
		Subject:   claims.Subject,
		SessionID: claims.SessionID,
		TokenID:   claims.ID,
		IssuedAt:  claims.IssuedAt.Time(),
		ExpiresAt: claims.Expiry.Time(),
		AuthTime:  claims.AuthTime.Time(),
	}, nil
}

// measureWorstCase signs a token with the widest claims this service can issue
// (maximal identifiers and ten-digit dates) with the active key. Signature
// lengths are fixed per key, so the result is the exact upper bound on every
// issued token and its payload segment.
func (s *Service) measureWorstCase() error {
	identifier := strings.Repeat("x", MaxIdentifierBytes)
	date := jwt.NewNumericDate(time.Unix(worstCaseNumericDate, 0))

	value, err := jwt.Signed(s.signer).Claims(wireClaims{
		Issuer:    s.issuer,
		Subject:   identifier,
		Audience:  jwt.Audience{s.audience},
		Expiry:    date,
		IssuedAt:  date,
		ID:        base64.RawURLEncoding.EncodeToString(make([]byte, tokenIDBytes)),
		SessionID: identifier,
		AuthTime:  date,
	}).Serialize()
	if err != nil {
		return fmt.Errorf("measure worst-case access token: %w", err)
	}

	segments := strings.Split(value, ".")
	if len(segments) != 3 || len(segments[0]) > maxHeaderSegmentBytes {
		return fmt.Errorf("measure worst-case access token: %w", ErrInvalidToken)
	}

	s.maxPayloadSegment = len(segments[1])
	s.maxTokenBytes = len(value)

	return nil
}

// validateClaims accepts claims only when this service could have issued them
// and they are inside their validity window. Every failure is an
// ErrInvalidToken. A token past its time, properly signed, is ErrTokenExpired.
func (s *Service) validateClaims(claims wireClaims) error {
	now := s.now()

	switch {
	case !s.issuedHere(claims):
		return ErrInvalidToken
	case withinLifetime(claims, now):
		return nil
	case now.After(claims.Expiry.Time().Add(Leeway)):
		return ErrTokenExpired
	default:
		return ErrInvalidToken
	}
}

// issuedHere reports whether the claims have the exact shape this service
// issues: its issuer, its one audience, and every required claim present.
func (s *Service) issuedHere(claims wireClaims) bool {
	return claims.Issuer == s.issuer &&
		len(claims.Audience) == 1 && claims.Audience[0] == s.audience &&
		validIdentifier(claims.Subject) &&
		validIdentifier(claims.SessionID) &&
		claims.ID != "" &&
		claims.Expiry != nil && claims.IssuedAt != nil && claims.AuthTime != nil
}

func validIdentifier(value string) bool {
	return value != "" && len(value) <= MaxIdentifierBytes
}

// withinLifetime reports whether now falls inside the token's validity window,
// allowing Leeway of clock skew. It requires Expiry and IssuedAt, which
// issuedHere guarantees.
func withinLifetime(claims wireClaims, now time.Time) bool {
	latestStart := now.Add(Leeway)

	return !now.After(claims.Expiry.Time().Add(Leeway)) &&
		!claims.IssuedAt.Time().After(latestStart) &&
		(claims.NotBefore == nil || !claims.NotBefore.Time().After(latestStart))
}

// wellFormed checks the compact serialization without decoding it: exactly
// three segments, a header and payload no longer than any token this service
// issues, and every segment canonical unpadded base64url. Canonical means the
// URL-safe alphabet only (no padding, whitespace, or standard-alphabet
// characters) and zero unused trailing bits, so each byte string has exactly
// one accepted encoding.
func (s *Service) wellFormed(value string) bool {
	if value == "" || len(value) > maxTokenBytes || strings.Count(value, ".") != 2 {
		return false
	}

	segments := strings.Split(value, ".")
	if len(segments[0]) > maxHeaderSegmentBytes || len(segments[1]) > s.maxPayloadSegment {
		return false
	}

	for _, segment := range segments {
		if !canonicalBase64URL(segment) {
			return false
		}
	}

	return true
}

func canonicalBase64URL(segment string) bool {
	if segment == "" {
		return false
	}

	for i := range len(segment) {
		switch c := segment[i]; {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}

	// Strict rejects a length of 1 mod 4 and non-zero unused trailing bits.
	_, err := base64.RawURLEncoding.Strict().DecodeString(segment)

	return err == nil
}

func newTokenID() (string, error) {
	bytes := make([]byte, tokenIDBytes)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate access token ID: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(bytes), nil
}
