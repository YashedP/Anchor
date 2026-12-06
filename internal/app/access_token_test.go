//nolint:testpackage // The access-token startup guard is intentionally kept private to the composition root.
package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/authtoken"
	"github.com/YashedP/Anchor/internal/config"
)

// Hypothesis: production starts with an ephemeral key (tokens silently die on
// restart and differ per instance), or the development warning logs the key.
//
//nolint:paralleltest // Replaces the process-global slog default.
func TestNewAccessTokenServiceKeySources(t *testing.T) {
	var logs strings.Builder

	original := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })

	base := config.Config{AppEnv: "production", AppURL: "https://api.example.com", AccessTokenExpiry: 5 * time.Minute}

	if _, err := newAccessTokenService(context.Background(), &base); !errors.Is(err, ErrAccessTokenKeyMissing) {
		t.Fatalf("production without key error = %v, want ErrAccessTokenKeyMissing", err)
	}

	invalid := base

	invalid.AccessTokenSigningKey = []byte("-----BEGIN PRIVATE KEY-----\nbm90IGEga2V5\n-----END PRIVATE KEY-----\n")
	if _, err := newAccessTokenService(context.Background(), &invalid); !errors.Is(err, ErrInvalidAccessTokenKeySet) {
		t.Fatalf("invalid key error = %v, want ErrInvalidAccessTokenKeySet", err)
	}

	key, err := authtoken.GenerateKey(authtoken.AlgorithmMLDSA44)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	encoded, err := authtoken.MarshalPrivateKeyPEM(key)
	if err != nil {
		t.Fatalf("MarshalPrivateKeyPEM() error = %v", err)
	}

	configured := base
	configured.AccessTokenSigningKey = encoded

	tokens, err := newAccessTokenService(context.Background(), &configured)
	if err != nil {
		t.Fatalf("configured key error = %v", err)
	}

	if tokens.Issuer() != "https://api.example.com" {
		t.Fatalf("Issuer() = %q, want APP_URL", tokens.Issuer())
	}

	development := config.Config{AppEnv: "development", AppURL: "http://localhost:8090", AccessTokenExpiry: 5 * time.Minute}

	ephemeral, err := newAccessTokenService(context.Background(), &development)
	if err != nil {
		t.Fatalf("development ephemeral key error = %v", err)
	}

	token, err := ephemeral.Issue("user-1", "session-1", time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	if _, err := ephemeral.Verify(token.Value); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}

	output := logs.String()
	if !strings.Contains(output, "ephemeral development key") || !strings.Contains(output, `"alg":"ML-DSA-44"`) {
		t.Fatalf("logs = %s, want an ML-DSA-44 ephemeral-key warning", output)
	}

	if strings.Contains(output, "PRIVATE KEY") || strings.Contains(output, string(encoded)) {
		t.Fatal("logs contain private key material")
	}
}

// Hypothesis: an issuer and signing key whose worst-case token overflows the
// browser cookie limit start the server, and browsers then silently drop the
// access cookie on every response.
func TestNewAccessTokenServiceRejectsTokensThatOverflowTheCookie(t *testing.T) {
	t.Parallel()

	key, err := authtoken.GenerateKey(authtoken.AlgorithmMLDSA44)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	encoded, err := authtoken.MarshalPrivateKeyPEM(key)
	if err != nil {
		t.Fatalf("MarshalPrivateKeyPEM() error = %v", err)
	}

	newConfig := func(appURL string) *config.Config {
		return &config.Config{AppEnv: "production", AppURL: appURL, AccessTokenExpiry: 5 * time.Minute, AccessTokenSigningKey: encoded}
	}

	for name, appURL := range map[string]string{
		"long host":     "https://" + strings.Repeat("a", 200) + ".example.com",
		"long path":     "https://api.example.com/" + strings.Repeat("p", 150),
		"very long URL": "https://api.example.com/" + strings.Repeat("p", 2000),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := newAccessTokenService(context.Background(), newConfig(appURL)); !errors.Is(err, ErrAccessTokenCookieTooLarge) {
				t.Fatalf("newAccessTokenService(%d-byte APP_URL) error = %v, want ErrAccessTokenCookieTooLarge", len(appURL), err)
			}
		})
	}

	t.Run("control: a typical APP_URL fits with room to spare", func(t *testing.T) {
		t.Parallel()

		tokens, err := newAccessTokenService(context.Background(), newConfig("https://api.example-product.com"))
		if err != nil {
			t.Fatalf("newAccessTokenService() error = %v", err)
		}

		if size := len("__Host-access_token") + tokens.MaxTokenBytes(); size > maxCookieBytes {
			t.Fatalf("worst-case cookie = %d bytes", size)
		}
	})
}
