package email

import (
	"context"
)

// EmailService defines the interface that all email services must implement.
// consumeriface:ignore
type EmailService interface {
	SendForgotPasswordEmail(ctx context.Context, email, token string) error

	SendMagicLinkEmail(ctx context.Context, email, token string) error

	SendRecentAuthMagicLinkEmail(ctx context.Context, email, token string) error

	SubscribeNewsletter(ctx context.Context, email string) error

	SendWelcomeEmail(ctx context.Context, email, name string) error

	SendEmailChangeVerification(ctx context.Context, newEmail, token, userName string) error

	SendEmailChangeNotification(ctx context.Context, oldEmail, newEmail, userName string) error

	SendOAuthIdentityConnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error

	SendOAuthIdentityDisconnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error

	SendAccountDeletedEmail(ctx context.Context, email, name string) error
}
