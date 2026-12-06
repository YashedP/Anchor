// Package authtoken signs and verifies the backend's browser access tokens and
// publishes the verification keys other services use to check them offline.
package authtoken

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	jose "github.com/go-jose/go-jose/v4"
)

// Supported signing algorithms. The algorithm is a property of each key and is
// never taken from a token header alone.
const (
	AlgorithmMLDSA44 = jose.MLDSA44
	AlgorithmES256   = jose.ES256
	AlgorithmRS256   = jose.RS256
)

const (
	minRSAKeyBits = 2048
	// rsaPublicExponent is the only accepted RSA public exponent (F4).
	rsaPublicExponent = 65537
	rsaGeneratedBits  = 3072
	pemPrivateKey     = "PRIVATE KEY"
	pemPublicKey      = "PUBLIC KEY"
)

var (
	ErrUnsupportedKey       = errors.New("unsupported access-token key: use ML-DSA-44, ECDSA P-256, or RSA of at least 2048 bits with public exponent 65537")
	ErrUnsupportedAlgorithm = errors.New("unsupported access-token algorithm: use ML-DSA-44, ES256, or RS256")
	ErrInvalidKeyPEM        = errors.New("invalid access-token key PEM")
)

// verificationKey is one key in the published set, pinned to its algorithm.
type verificationKey struct {
	id        string
	algorithm jose.SignatureAlgorithm
	public    crypto.PublicKey
}

// KeySet holds the one active signing key and every key that may verify a
// token: the active key's public half plus retired verification-only keys.
type KeySet struct {
	signingKey crypto.Signer
	active     verificationKey
	keys       map[string]verificationKey
	jwks       []byte
}

// NewKeySet builds a key set from the active private key and any retired public
// keys. Retired keys duplicating the active key are ignored.
func NewKeySet(signingKey crypto.Signer, retired ...crypto.PublicKey) (*KeySet, error) {
	active, err := newVerificationKey(signingKey.Public())
	if err != nil {
		return nil, err
	}

	set := &KeySet{
		signingKey: signingKey,
		active:     active,
		keys:       map[string]verificationKey{active.id: active},
	}
	published := []verificationKey{active}

	for _, public := range retired {
		key, err := newVerificationKey(public)
		if err != nil {
			return nil, fmt.Errorf("retired verification key: %w", err)
		}

		if _, exists := set.keys[key.id]; exists {
			continue
		}

		set.keys[key.id] = key
		published = append(published, key)
	}

	jwks := jose.JSONWebKeySet{Keys: make([]jose.JSONWebKey, 0, len(published))}
	for _, key := range published {
		jwks.Keys = append(jwks.Keys, jose.JSONWebKey{
			Key:       key.public,
			KeyID:     key.id,
			Algorithm: string(key.algorithm),
			Use:       "sig",
		})
	}

	set.jwks, err = json.Marshal(jwks)
	if err != nil {
		return nil, fmt.Errorf("marshal JWKS: %w", err)
	}

	return set, nil
}

// ActiveKeyID returns the kid of the signing key. Key IDs are public.
func (s *KeySet) ActiveKeyID() string {
	return s.active.id
}

// ActiveAlgorithm returns the signing key's algorithm.
func (s *KeySet) ActiveAlgorithm() jose.SignatureAlgorithm {
	return s.active.algorithm
}

// JWKS returns the public JSON Web Key Set document.
func (s *KeySet) JWKS() []byte {
	return bytes.Clone(s.jwks)
}

func (s *KeySet) lookup(kid string) (verificationKey, bool) {
	key, ok := s.keys[kid]

	return key, ok
}

func newVerificationKey(public crypto.PublicKey) (verificationKey, error) {
	algorithm, err := algorithmForPublicKey(public)
	if err != nil {
		return verificationKey{}, err
	}

	jwk := jose.JSONWebKey{Key: public, Algorithm: string(algorithm)}

	thumbprint, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return verificationKey{}, fmt.Errorf("compute key thumbprint: %w", err)
	}

	return verificationKey{
		id:        base64.RawURLEncoding.EncodeToString(thumbprint),
		algorithm: algorithm,
		public:    public,
	}, nil
}

func algorithmForPublicKey(public crypto.PublicKey) (jose.SignatureAlgorithm, error) {
	switch key := public.(type) {
	case *mldsa.PublicKey:
		if key.Parameters() != mldsa.MLDSA44() {
			return "", ErrUnsupportedKey
		}

		return AlgorithmMLDSA44, nil
	case *ecdsa.PublicKey:
		if key.Curve != elliptic.P256() {
			return "", ErrUnsupportedKey
		}

		return AlgorithmES256, nil
	case *rsa.PublicKey:
		if key.N == nil || key.N.BitLen() < minRSAKeyBits || key.E != rsaPublicExponent {
			return "", ErrUnsupportedKey
		}

		return AlgorithmRS256, nil
	default:
		return "", ErrUnsupportedKey
	}
}

// GenerateKey creates a new signing key for algorithm.
func GenerateKey(algorithm jose.SignatureAlgorithm) (crypto.Signer, error) {
	switch algorithm {
	case AlgorithmMLDSA44:
		key, err := mldsa.GenerateKey(mldsa.MLDSA44())
		if err != nil {
			return nil, fmt.Errorf("generate ML-DSA-44 key: %w", err)
		}

		return key, nil
	case AlgorithmES256:
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("generate ES256 key: %w", err)
		}

		return key, nil
	case AlgorithmRS256:
		key, err := rsa.GenerateKey(rand.Reader, rsaGeneratedBits)
		if err != nil {
			return nil, fmt.Errorf("generate RS256 key: %w", err)
		}

		return key, nil
	default:
		return nil, ErrUnsupportedAlgorithm
	}
}

// ParseAlgorithm maps an operator-supplied algorithm name to a supported one.
func ParseAlgorithm(name string) (jose.SignatureAlgorithm, error) {
	switch algorithm := jose.SignatureAlgorithm(strings.TrimSpace(name)); algorithm {
	case AlgorithmMLDSA44, AlgorithmES256, AlgorithmRS256:
		return algorithm, nil
	default:
		return "", ErrUnsupportedAlgorithm
	}
}

// MarshalPrivateKeyPEM encodes a signing key as PKCS #8 PEM.
func MarshalPrivateKeyPEM(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal PKCS #8 private key: %w", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: pemPrivateKey, Bytes: der}), nil
}

// MarshalPublicKeyPEM encodes a public key as PKIX PEM.
func MarshalPublicKeyPEM(key crypto.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal PKIX public key: %w", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: pemPublicKey, Bytes: der}), nil
}

// ParsePrivateKeyPEM parses one PKCS #8 "PRIVATE KEY" PEM block. Literal "\n"
// sequences are accepted so a key can be stored in a single-line env value.
func ParsePrivateKeyPEM(data []byte) (crypto.Signer, error) {
	blocks, err := decodePEMBlocks(data)
	if err != nil {
		return nil, err
	}

	if len(blocks) != 1 || blocks[0].Type != pemPrivateKey {
		return nil, fmt.Errorf("%w: expected exactly one %q block", ErrInvalidKeyPEM, pemPrivateKey)
	}

	parsed, err := x509.ParsePKCS8PrivateKey(blocks[0].Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: parse PKCS #8 private key: %w", ErrInvalidKeyPEM, err)
	}

	signer, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, ErrUnsupportedKey
	}

	if _, err := algorithmForPublicKey(signer.Public()); err != nil {
		return nil, err
	}

	return signer, nil
}

// ParsePublicKeysPEM parses zero or more PKIX "PUBLIC KEY" PEM blocks.
func ParsePublicKeysPEM(data []byte) ([]crypto.PublicKey, error) {
	blocks, err := decodePEMBlocks(data)
	if err != nil {
		return nil, err
	}

	keys := make([]crypto.PublicKey, 0, len(blocks))
	for _, block := range blocks {
		if block.Type != pemPublicKey {
			return nil, fmt.Errorf("%w: expected %q blocks", ErrInvalidKeyPEM, pemPublicKey)
		}

		public, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: parse PKIX public key: %w", ErrInvalidKeyPEM, err)
		}

		if _, err := algorithmForPublicKey(public); err != nil {
			return nil, err
		}

		keys = append(keys, public)
	}

	return keys, nil
}

func decodePEMBlocks(data []byte) ([]*pem.Block, error) {
	rest := bytes.ReplaceAll(bytes.TrimSpace(data), []byte(`\n`), []byte("\n"))

	var blocks []*pem.Block

	for len(bytes.TrimSpace(rest)) > 0 {
		block, remaining := pem.Decode(rest)
		if block == nil {
			return nil, ErrInvalidKeyPEM
		}

		blocks = append(blocks, block)
		rest = remaining
	}

	return blocks, nil
}
