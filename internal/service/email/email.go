package email

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/resend/resend-go/v2"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// resendTimeout is the Resend package's own default.
const resendTimeout = time.Minute

var ErrNewsletterAudienceNotConfigured = errors.New("newsletter audience not configured")

type ResendEmailService struct {
	client     *resend.Client
	fromEmail  string
	audienceID string
	appName    string
}

var _ EmailService = (*ResendEmailService)(nil)

func NewEmailService(apiKey, fromEmail, audienceID, appName string) *ResendEmailService {
	// The Resend package's own default client, with its calls traced.
	client := resend.NewCustomClient(&http.Client{
		Timeout:   resendTimeout,
		Transport: telemetry.ExternalHTTPTransport(nil),
	}, strings.Trim(strings.TrimSpace(apiKey), "'"))

	return &ResendEmailService{
		client:     client,
		fromEmail:  fromEmail,
		audienceID: audienceID,
		appName:    appName,
	}
}

func (s *ResendEmailService) SendPasswordResetCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error {
	subject, body := passwordResetCodeEmailTemplate(code, s.appName, expiry)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{email},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "forgot_password", "to", email)
	}

	if err != nil {
		return fmt.Errorf("send password reset code email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendSignInCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error {
	subject, body := signInCodeEmailTemplate(code, s.appName, expiry)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{email},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "sign_in_code", "to", email)
	}

	if err != nil {
		return fmt.Errorf("send sign-in code email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendRecentAuthCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error {
	subject, body := recentAuthCodeEmailTemplate(code, s.appName, expiry)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{email},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "recent_auth_code", "to", email)
	}

	if err != nil {
		return fmt.Errorf("send recent auth code email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SubscribeNewsletter(ctx context.Context, email string) error {
	if s.audienceID == "" {
		return ErrNewsletterAudienceNotConfigured
	}

	params := &resend.CreateContactRequest{
		Email:      email,
		AudienceId: s.audienceID,
	}

	_, err := s.client.Contacts.CreateWithContext(ctx, params)
	if err != nil {
		return fmt.Errorf("create newsletter contact: %w", err)
	}

	slog.InfoContext(ctx, "newsletter subscription successful", "email", email)

	return nil
}

func (s *ResendEmailService) SendWelcomeEmail(ctx context.Context, email, name string) error {
	cfg := ctxkeys.Get(ctx, ctxkeys.Config)
	dashboardURL := cfg.FrontendURLFor(cfg.FrontendAppPath)
	subject, body := welcomeEmailTemplate(name, dashboardURL, s.appName)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{email},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "welcome", "to", email)
	}

	if err != nil {
		return fmt.Errorf("send welcome email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendEmailChangeCodeEmail(ctx context.Context, newEmail, code, userName string, expiry time.Duration) error {
	subject, body := emailChangeCodeTemplate(userName, code, s.appName, expiry)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{newEmail},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "email_change_verification", "to", newEmail)
	}

	if err != nil {
		return fmt.Errorf("send email change verification: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendEmailChangeNotification(ctx context.Context, oldEmail, newEmail, userName string) error {
	subject, body := emailChangeNotificationTemplate(userName, newEmail, s.appName)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{oldEmail},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "email_change_notification", "to", oldEmail)
	}

	if err != nil {
		return fmt.Errorf("send email change notification: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendOAuthIdentityConnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error {
	subject, body := oauthIdentityConnectedEmailTemplate(userName, provider, providerEmail, s.appName)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{email},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "oauth_identity_connected", "to", email, "provider", provider)
	}

	if err != nil {
		return fmt.Errorf("send oauth identity connected email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendOAuthIdentityDisconnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error {
	subject, body := oauthIdentityDisconnectedEmailTemplate(userName, provider, providerEmail, s.appName)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{email},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "oauth_identity_disconnected", "to", email, "provider", provider)
	}

	if err != nil {
		return fmt.Errorf("send oauth identity disconnected email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendAccountDeletedEmail(ctx context.Context, email, name string) error {
	subject, body := accountDeletedEmailTemplate(name, s.appName)

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{email},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "account_deleted", "to", email)
	}

	if err != nil {
		return fmt.Errorf("send account deleted email: %w", err)
	}

	return nil
}
