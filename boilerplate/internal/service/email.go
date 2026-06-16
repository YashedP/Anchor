package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/resend/resend-go/v2"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

var (
	ErrEmailServiceNotConfigured       = errors.New("email service not configured")
	ErrNewsletterAudienceNotConfigured = errors.New("newsletter audience not configured")
)

type EmailService struct {
	client     *resend.Client
	fromEmail  string
	audienceID string
	isDev      bool
	appURL     string
	appName    string
}

func NewEmailService(apiKey, fromEmail, audienceID, appURL, appName string, isDev bool) *EmailService {
	var client *resend.Client
	if apiKey != "" && !isDev {
		client = resend.NewClient(apiKey)
	}

	return &EmailService{
		client:     client,
		fromEmail:  fromEmail,
		audienceID: audienceID,
		isDev:      isDev,
		appURL:     appURL,
		appName:    appName,
	}
}

func (s *EmailService) SendForgotPasswordEmail(ctx context.Context, email, token, name string) error {
	signInURL := fmt.Sprintf("%s/auth/forgot-password/%s", s.appURL, token)
	subject, body := forgotPasswordEmailTemplate(signInURL, s.appName)

	if s.isDev {
		slog.InfoContext(ctx, "email sent (dev mode)", "type", "forgot_password", "to", email, "subject", subject, "url", signInURL)

		return nil
	}

	if s.client == nil {
		return ErrEmailServiceNotConfigured
	}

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
		return fmt.Errorf("send forgot password email: %w", err)
	}

	return nil
}

func (s *EmailService) SendMagicLinkEmail(ctx context.Context, email, token, name string) error {
	magicURL := fmt.Sprintf("%s/auth/magic-link/%s", s.appURL, token)
	subject, body := magicLinkEmailTemplate(magicURL, s.appName)

	if s.isDev {
		slog.InfoContext(ctx, "email sent (dev mode)", "type", "magic_link", "to", email, "subject", subject, "url", magicURL)

		return nil
	}

	if s.client == nil {
		return ErrEmailServiceNotConfigured
	}

	params := &resend.SendEmailRequest{
		From:    s.fromEmail,
		To:      []string{email},
		Subject: subject,
		Text:    body,
	}

	_, err := s.client.Emails.SendWithContext(ctx, params)
	if err == nil {
		slog.InfoContext(ctx, "email sent", "type", "magic_link", "to", email)
	}

	if err != nil {
		return fmt.Errorf("send magic link email: %w", err)
	}

	return nil
}

func (s *EmailService) SubscribeNewsletter(ctx context.Context, email string) error {
	if s.isDev {
		slog.InfoContext(ctx, "newsletter subscription (dev mode)", "email", email)

		return nil
	}

	if s.client == nil {
		return ErrEmailServiceNotConfigured
	}

	if s.audienceID == "" {
		return ErrNewsletterAudienceNotConfigured
	}

	params := &resend.CreateContactRequest{
		Email:      email,
		AudienceId: s.audienceID,
	}

	_, err := s.client.Contacts.Create(params)
	if err != nil {
		return fmt.Errorf("create newsletter contact: %w", err)
	}

	slog.InfoContext(ctx, "newsletter subscription successful", "email", email)

	return nil
}

func (s *EmailService) SendWelcomeEmail(ctx context.Context, email, name string) error {
	cfg := ctxkeys.Get(ctx, ctxkeys.Config)
	dashboardURL := s.appURL + cfg.FrontendAppPath
	subject, body := welcomeEmailTemplate(name, dashboardURL, s.appName)

	if s.isDev {
		slog.InfoContext(ctx, "email sent (dev mode)", "type", "welcome", "to", email, "subject", subject, "url", dashboardURL)

		return nil
	}

	if s.client == nil {
		return ErrEmailServiceNotConfigured
	}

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

func (s *EmailService) SendEmailChangeVerification(ctx context.Context, newEmail, token, userName string) error {
	verifyURL := fmt.Sprintf("%s/auth/verify-email-change/%s", s.appURL, token)
	subject, body := emailChangeVerificationTemplate(userName, verifyURL, s.appName)

	if s.isDev {
		slog.InfoContext(ctx, "email sent (dev mode)", "type", "email_change_verification", "to", newEmail, "subject", subject, "url", verifyURL)

		return nil
	}

	if s.client == nil {
		return ErrEmailServiceNotConfigured
	}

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

func (s *EmailService) SendEmailChangeNotification(ctx context.Context, oldEmail, newEmail, userName string) error {
	subject, body := emailChangeNotificationTemplate(userName, newEmail, s.appName)

	if s.isDev {
		slog.InfoContext(ctx, "email sent (dev mode)", "type", "email_change_notification", "to", oldEmail, "new_email", newEmail)

		return nil
	}

	if s.client == nil {
		return ErrEmailServiceNotConfigured
	}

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

func (s *EmailService) SendAccountDeletedEmail(ctx context.Context, email, name string) error {
	subject, body := accountDeletedEmailTemplate(name, s.appName)

	if s.isDev {
		slog.InfoContext(ctx, "email sent (dev mode)", "type", "account_deleted", "to", email, "subject", subject)

		return nil
	}

	if s.client == nil {
		return ErrEmailServiceNotConfigured
	}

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
