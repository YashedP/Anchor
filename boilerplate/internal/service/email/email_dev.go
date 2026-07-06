package email

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

type DevEmailService struct {
	fromEmail  string
	audienceID string
	appURL     string
	appName    string
}

var _ EmailService = (*DevEmailService)(nil)

func NewDevEmailService(fromEmail, audienceID, appURL, appName string) *DevEmailService {
	return &DevEmailService{
		fromEmail:  fromEmail,
		audienceID: audienceID,
		appURL:     appURL,
		appName:    appName,
	}
}

func (s *DevEmailService) SendForgotPasswordEmail(ctx context.Context, email, token string) error {
	signInURL := fmt.Sprintf("%s/auth/forgot-password/%s", s.appURL, token)
	subject, _ := forgotPasswordEmailTemplate(signInURL, s.appName)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "forgot_password", "to", email, "subject", subject, "url", signInURL)

	return nil
}

func (s *DevEmailService) SendMagicLinkEmail(ctx context.Context, email, token string) error {
	magicURL := fmt.Sprintf("%s/auth/magic-link/%s", s.appURL, token)
	subject, _ := magicLinkEmailTemplate(magicURL, s.appName)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "magic_link", "to", email, "subject", subject, "url", magicURL)

	return nil
}

func (s *DevEmailService) SendRecentAuthMagicLinkEmail(ctx context.Context, email, token string) error {
	magicURL := fmt.Sprintf("%s/auth/recent/magic-link/%s", s.appURL, token)
	subject, _ := recentAuthMagicLinkEmailTemplate(magicURL, s.appName)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "recent_auth_magic_link", "to", email, "subject", subject, "url", magicURL)

	return nil
}

func (s *DevEmailService) SubscribeNewsletter(ctx context.Context, email string) error {
	slog.InfoContext(ctx, "newsletter subscription (dev mode)", "email", email)

	return nil
}

func (s *DevEmailService) SendWelcomeEmail(ctx context.Context, email, name string) error {
	cfg := ctxkeys.Get(ctx, ctxkeys.Config)
	dashboardURL := cfg.FrontendURLFor(cfg.FrontendAppPath)
	subject, _ := welcomeEmailTemplate(name, dashboardURL, s.appName)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "welcome", "to", email, "subject", subject, "url", dashboardURL)

	return nil
}

func (s *DevEmailService) SendEmailChangeVerification(ctx context.Context, newEmail, token, userName string) error {
	verifyURL := fmt.Sprintf("%s/auth/verify-email-change/%s", s.appURL, token)
	subject, _ := emailChangeVerificationTemplate(userName, verifyURL, s.appName)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "email_change_verification", "to", newEmail, "subject", subject, "url", verifyURL)

	return nil
}

func (s *DevEmailService) SendEmailChangeNotification(ctx context.Context, oldEmail, newEmail, userName string) error {
	slog.InfoContext(ctx, "email sent (dev mode)", "type", "email_change_notification", "to", oldEmail, "new_email", newEmail)

	return nil
}

func (s *DevEmailService) SendOAuthIdentityConnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error {
	subject, _ := oauthIdentityConnectedEmailTemplate(userName, provider, providerEmail, s.appName)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "oauth_identity_connected", "to", email, "provider", provider, "provider_email", providerEmail, "subject", subject)

	return nil
}

func (s *DevEmailService) SendOAuthIdentityDisconnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error {
	subject, _ := oauthIdentityDisconnectedEmailTemplate(userName, provider, providerEmail, s.appName)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "oauth_identity_disconnected", "to", email, "provider", provider, "provider_email", providerEmail, "subject", subject)

	return nil
}

func (s *DevEmailService) SendAccountDeletedEmail(ctx context.Context, email, name string) error {
	subject, _ := accountDeletedEmailTemplate(name, s.appName)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "account_deleted", "to", email, "subject", subject)

	return nil
}
