package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
)

// Hypothesis: the generator emits a key the server cannot load, or the
// derived public key does not match the signing key it came from.
func TestGeneratedKeysLoadAndDerivePublicKeys(t *testing.T) {
	t.Parallel()

	for _, algorithm := range []string{"ML-DSA-44", "ES256", "RS256"} {
		t.Run(algorithm, func(t *testing.T) {
			t.Parallel()

			var private bytes.Buffer
			if err := run([]string{"-alg", algorithm, "-single-line"}, nil, &private); err != nil {
				t.Fatalf("run() error = %v", err)
			}

			if strings.Count(private.String(), "\n") != 1 {
				t.Fatalf("single-line output has %d newlines", strings.Count(private.String(), "\n"))
			}

			signingKey, err := authtoken.ParsePrivateKeyPEM(private.Bytes())
			if err != nil {
				t.Fatalf("ParsePrivateKeyPEM() error = %v", err)
			}

			var public bytes.Buffer
			if err := run([]string{"-public"}, &private, &public); err != nil {
				t.Fatalf("run(-public) error = %v", err)
			}

			if strings.Contains(public.String(), "PRIVATE") {
				t.Fatal("public output contains private key material")
			}

			retired, err := authtoken.ParsePublicKeysPEM(public.Bytes())
			if err != nil || len(retired) != 1 {
				t.Fatalf("ParsePublicKeysPEM() = %d keys, %v", len(retired), err)
			}

			active, _ := authtoken.NewKeySet(signingKey)

			derived, _ := authtoken.NewKeySet(signingKey, retired...)
			if !bytes.Equal(active.JWKS(), derived.JWKS()) {
				t.Fatal("derived public key differs from the signing key")
			}
		})
	}
}

func TestGeneratorRejectsUnsupportedAlgorithms(t *testing.T) {
	t.Parallel()

	for _, algorithm := range []string{"HS256", "none", "EdDSA", "ML-DSA-65"} {
		if err := run([]string{"-alg", algorithm}, nil, &bytes.Buffer{}); err == nil {
			t.Fatalf("run(-alg %s) succeeded, want error", algorithm)
		}
	}
}
