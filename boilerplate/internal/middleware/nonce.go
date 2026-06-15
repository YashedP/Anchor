package middleware

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

const nonceBytes = 16

// NonceMiddleware generates a cryptographically secure random nonce
// for each request and stores it in the context for CSP header injection.
//
// The nonce is used in Content-Security-Policy to allow specific inline
// scripts while blocking all other inline JavaScript (XSS protection).
func NonceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Generate cryptographically secure random nonce
		nonce, err := generateNonce()
		if err != nil {
			// Fallback: continue without nonce (degraded security but app still works)
			// In production this should be logged/monitored
			next.ServeHTTP(w, r)

			return
		}

		ctx := ctxkeys.Set(r.Context(), ctxkeys.Nonce, nonce)

		// Continue with nonce in context
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// generateNonce creates a cryptographically secure random nonce
// Returns a base64-encoded string of 16 random bytes (24 chars output)
func generateNonce() (string, error) {
	// nonceBytes gives 128 bits of entropy, sufficient for CSP nonces.
	b := make([]byte, nonceBytes)

	_, err := rand.Read(b)
	if err != nil {
		return "", fmt.Errorf("generate nonce bytes: %w", err)
	}
	// Base64 encode: 16 bytes → 24 characters
	return base64.StdEncoding.EncodeToString(b), nil
}
