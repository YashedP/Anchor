package service

import (
	"bytes"
	"errors"
	"testing"
)

func TestCredentialCipherRoundTripBindingAndTamperDetection(t *testing.T) {
	t.Parallel()

	cipher, err := NewCredentialCipher(bytes.Repeat([]byte{7}, 32), 3)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	ciphertext, nonce, version, err := cipher.Encrypt("owner-1", "pushover_user_key", "secret-value")
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}
	if version != 3 {
		t.Fatalf("key version = %d, want 3", version)
	}

	plaintext, err := cipher.Decrypt("owner-1", "pushover_user_key", ciphertext, nonce, version)
	if err != nil {
		t.Fatalf("Decrypt() error = %v", err)
	}
	if plaintext != "secret-value" {
		t.Fatalf("plaintext = %q, want secret-value", plaintext)
	}

	tampered := append([]byte(nil), ciphertext...)
	tampered[0] ^= 1

	for _, test := range []struct {
		name       string
		owner      string
		purpose    string
		ciphertext []byte
		version    int
	}{
		{name: "owner binding", owner: "owner-2", purpose: "pushover_user_key", ciphertext: ciphertext, version: version},
		{name: "purpose binding", owner: "owner-1", purpose: "pushover_application_token", ciphertext: ciphertext, version: version},
		{name: "tampering", owner: "owner-1", purpose: "pushover_user_key", ciphertext: tampered, version: version},
		{name: "unknown version", owner: "owner-1", purpose: "pushover_user_key", ciphertext: ciphertext, version: 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if _, decryptErr := cipher.Decrypt(test.owner, test.purpose, test.ciphertext, nonce, test.version); !errors.Is(decryptErr, ErrCredentialCiphertextInvalid) {
				t.Fatalf("Decrypt() error = %v, want ErrCredentialCiphertextInvalid", decryptErr)
			}
		})
	}
}
