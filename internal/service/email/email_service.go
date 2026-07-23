package email

import (
	"context"
	"time"
)

// EmailService defines the interface that all email services must implement.
// consumeriface:ignore
type EmailService interface {
	SendPasswordResetCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error

	SendSignInCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error

	SendRecentAuthCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error

	SubscribeNewsletter(ctx context.Context, email string) error

	SendWelcomeEmail(ctx context.Context, email, name string) error

	SendEmailChangeCodeEmail(ctx context.Context, newEmail, code, userName string, expiry time.Duration) error

	SendEmailChangeNotification(ctx context.Context, oldEmail, newEmail, userName string) error

	SendOAuthIdentityConnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error

	SendOAuthIdentityDisconnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error

	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}
