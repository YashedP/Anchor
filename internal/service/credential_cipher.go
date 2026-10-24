package service

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

var (
	ErrCredentialCiphertextInvalid = errors.New("credential ciphertext is invalid")
	ErrCredentialKeyLength         = errors.New("credential encryption key must be 32 bytes")
)

type CredentialCipher struct {
	aead       cipher.AEAD
	keyVersion int
}

func NewCredentialCipher(key []byte, keyVersion int) (*CredentialCipher, error) {
	if len(key) != 32 {
		return nil, ErrCredentialKeyLength
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("initialize credential cipher: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("initialize credential AEAD: %w", err)
	}

	return &CredentialCipher{aead: aead, keyVersion: keyVersion}, nil
}

func (c *CredentialCipher) Encrypt(userID, purpose, plaintext string) ([]byte, []byte, int, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, 0, fmt.Errorf("generate credential nonce: %w", err)
	}

	ciphertext := c.aead.Seal(nil, nonce, []byte(plaintext), []byte(userID+"\x00"+purpose))

	return ciphertext, nonce, c.keyVersion, nil
}

func (c *CredentialCipher) Decrypt(userID, purpose string, ciphertext, nonce []byte, keyVersion int) (string, error) {
	if keyVersion != c.keyVersion || len(nonce) != c.aead.NonceSize() {
		return "", ErrCredentialCiphertextInvalid
	}

	plaintext, err := c.aead.Open(nil, nonce, ciphertext, []byte(userID+"\x00"+purpose))
	if err != nil {
		return "", ErrCredentialCiphertextInvalid
	}

	return string(plaintext), nil
}
