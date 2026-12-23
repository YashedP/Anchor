// Package metrics counts what the template's product does. Every label value
// comes from a fixed list in this package or in the code that calls it, never
// from data (docs/features/logging.md, "App Metrics").
package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// AuthMethod is how someone proved who they are.
type AuthMethod string

const (
	AuthPassword  AuthMethod = "password"
	AuthEmailCode AuthMethod = "email_code"
	AuthGoogle    AuthMethod = "google"
	AuthGitHub    AuthMethod = "github"
	AuthAPIKey    AuthMethod = "api_key"
	AuthRefresh   AuthMethod = "refresh"
)

// AuthOutcome is how an attempt ended.
type AuthOutcome string

const (
	AuthOK      AuthOutcome = "ok"
	AuthRefused AuthOutcome = "refused"
	// AuthFailed is a fault of ours or of the provider's.
	AuthFailed AuthOutcome = "failed"
)

// AuthAttempt counts one sign-in, refresh or API-key check. It does the same work
// for every outcome, so it does not show in an answer's time.
func AuthAttempt(ctx context.Context, method AuthMethod, outcome AuthOutcome) {
	telemetry.Counter("auth.attempts", "Sign-ins, refreshes and API-key checks").Add(ctx, 1, metric.WithAttributes(
		attribute.String("method", string(method)), attribute.String("outcome", string(outcome))))
}

// EmailSent counts one call to the e-mail provider. kind is the fixed word for
// what the e-mail is for.
func EmailSent(ctx context.Context, kind string, err error) {
	outcome := "sent"
	if err != nil {
		outcome = "failed"
	}

	telemetry.Counter("emails.sent", "E-mails handed to the provider").Add(ctx, 1, metric.WithAttributes(
		attribute.String("type", kind), attribute.String("outcome", outcome)))
}

// WebhookReceived counts one payment webhook. eventType is one the app handles,
// "other", or "unverified" for one whose signature or body was refused: the type
// in it is whatever its sender wrote.
func WebhookReceived(ctx context.Context, provider, eventType, outcome string) {
	telemetry.Counter("webhooks.received", "Payment webhooks received").Add(ctx, 1, metric.WithAttributes(
		attribute.String("provider", provider), attribute.String("type", eventType), attribute.String("outcome", outcome)))
}

// RateLimitRefused counts one request a rate limiter refused. limiter is its fixed
// name.
func RateLimitRefused(ctx context.Context, limiter string) {
	telemetry.Counter("rate_limit.refused", "Requests refused by a rate limiter").Add(ctx, 1, metric.WithAttributes(
		attribute.String("limiter", limiter)))
}
