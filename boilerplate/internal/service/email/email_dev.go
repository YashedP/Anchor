package email

import (
	"context"
	"log/slog"
	"time"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

type DevEmailService struct {
	fromEmail  string
	audienceID string
	appName    string
}

var _ EmailService = (*DevEmailService)(nil)

func NewDevEmailService(fromEmail, audienceID, appName string) *DevEmailService {
	return &DevEmailService{
		fromEmail:  fromEmail,
		audienceID: audienceID,
		appName:    appName,
	}
}

func (s *DevEmailService) SendPasswordResetCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error {
	subject, _ := passwordResetCodeEmailTemplate(code, s.appName, expiry)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "password_reset_code", "to", email, "subject", subject, "code", code)

	return nil
}

func (s *DevEmailService) SendSignInCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error {
	subject, _ := signInCodeEmailTemplate(code, s.appName, expiry)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "sign_in_code", "to", email, "subject", subject, "code", code)

	return nil
}

func (s *DevEmailService) SendRecentAuthCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error {
	subject, _ := recentAuthCodeEmailTemplate(code, s.appName, expiry)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "recent_auth_code", "to", email, "subject", subject, "code", code)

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

func (s *DevEmailService) SendEmailChangeCodeEmail(ctx context.Context, newEmail, code, userName string, expiry time.Duration) error {
	subject, _ := emailChangeCodeTemplate(userName, code, s.appName, expiry)

	slog.InfoContext(ctx, "email sent (dev mode)", "type", "email_change_code", "to", newEmail, "subject", subject, "code", code)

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
