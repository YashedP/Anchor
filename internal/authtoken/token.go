package authtoken

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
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
)

var (
	// ErrInvalidToken reports any access token that must not authenticate a request.
	ErrInvalidToken = errors.New("invalid access token")
	// ErrSessionEnded reports that the session expires before an access token
	// issued now could live a whole second, so no token is issued.
	ErrSessionEnded = errors.New("session ends before an access token can be issued")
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

	return &Service{
		keys:     keys,
		signer:   signer,
		issuer:   issuer,
		audience: issuer,
		ttl:      ttl,
		now:      time.Now,
	}, nil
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

	return Token{Value: value, ExpiresAt: expiresAt}, nil
}

// Verify checks an access token's signature and claims without any storage
// lookup. The kid selects the key, the key pins the algorithm, embedded key
// headers (jwk, jku, x5u, x5c) are ignored, typ must be at+jwt, and iss and aud
// must match exactly.
func (s *Service) Verify(value string) (Claims, error) {
	if value == "" || len(value) > maxTokenBytes {
		return Claims{}, ErrInvalidToken
	}

	parsed, err := jwt.ParseSigned(value, acceptedAlgorithms)
	if err != nil || len(parsed.Headers) != 1 {
		return Claims{}, ErrInvalidToken
	}

	header := parsed.Headers[0]

	key, ok := s.keys.lookup(header.KeyID)
	if !ok || header.Algorithm != string(key.algorithm) {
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

func (s *Service) validateClaims(claims wireClaims) error {
	now := s.now()

	switch {
	case claims.Issuer != s.issuer,
		!slices.Contains(claims.Audience, s.audience),
		claims.Subject == "", claims.SessionID == "", claims.ID == "",
		claims.Expiry == nil, claims.IssuedAt == nil, claims.AuthTime == nil:
		return ErrInvalidToken
	case now.After(claims.Expiry.Time().Add(Leeway)),
		claims.IssuedAt.Time().After(now.Add(Leeway)),
		claims.NotBefore != nil && claims.NotBefore.Time().After(now.Add(Leeway)):
		return ErrInvalidToken
	default:
		return nil
	}
}

func newTokenID() (string, error) {
	bytes := make([]byte, tokenIDBytes)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate access token ID: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(bytes), nil
}
