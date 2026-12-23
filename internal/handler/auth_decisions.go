package handler

import (
	"context"
	"errors"
	"slices"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/metrics"
	"github.com/YashedP/go-boilerplate/internal/model"
)

// recordChallengeCookieMissing records that a code came from a browser other than
// the one that asked for it, most often because the mail was opened on another
// device. The code itself was not looked at.
func recordChallengeCookieMissing(ctx context.Context, challengeID string, purpose model.EmailAuthChallengePurpose) {
	decision.Record(ctx, decision.New(decision.CredentialRejected, "challenge_cookie_missing",
		decision.ID("challenge_id", challengeID), decision.Name("purpose", string(purpose))))
}

// recordEmailUnverified records that a provider vouched for no address, so the
// sign-in goes on with the provider's account id alone.
func recordEmailUnverified(ctx context.Context, provider model.OAuthProvider) {
	decision.Record(ctx, decision.New(decision.FallbackUsed, "provider_email_unverified", decision.Name("provider", string(provider))))
}

// knownOAuthError is the error a provider sent the browser back with, if it is one
// of the protocol's own (RFC 6749, section 4.1.2.1). The query is the browser's
// to write, so nothing else of it is kept.
func knownOAuthError(value string) string {
	switch {
	case value == "":
		return "none"
	case slices.Contains([]string{
		"access_denied", "invalid_request", "invalid_scope", "server_error", "temporarily_unavailable", "unauthorized_client", "unsupported_response_type",
	}, value):
		return value
	default:
		return "other"
	}
}

// refusedOrFailed is the outcome of an attempt that got this answer.
func refusedOrFailed(answer error) metrics.AuthOutcome {
	if _, ok := errors.AsType[*api.ProblemError](answer); ok {
		return metrics.AuthRefused
	}

	return metrics.AuthFailed
}

// countOAuthSignIn counts a callback that ended early, if it was a sign-in.
func countOAuthSignIn(ctx context.Context, envelope oauthStateEnvelope, provider string, outcome metrics.AuthOutcome) {
	if envelope.Mode == oauthModeSignIn {
		metrics.AuthAttempt(ctx, oauthMethod(provider), outcome)
	}
}

func oauthMethod(provider string) metrics.AuthMethod {
	if provider == string(model.OAuthProviderGitHub) {
		return metrics.AuthGitHub
	}

	return metrics.AuthGoogle
}
