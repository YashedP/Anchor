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
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/metrics"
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

	if err := s.send(ctx, "forgot_password", email, subject, body); err != nil {
		return fmt.Errorf("send password reset code email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendSignInCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error {
	subject, body := signInCodeEmailTemplate(code, s.appName, expiry)

	if err := s.send(ctx, "sign_in_code", email, subject, body); err != nil {
		return fmt.Errorf("send sign-in code email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendRecentAuthCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error {
	subject, body := recentAuthCodeEmailTemplate(code, s.appName, expiry)

	if err := s.send(ctx, "recent_auth_code", email, subject, body); err != nil {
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

	var contactID string

	err := traced(ctx, "add newsletter contact", "newsletter_contact", func(ctx context.Context) (string, error) {
		response, err := s.client.Contacts.CreateWithContext(ctx, params)
		contactID = response.Id

		return contactID, err //nolint:wrapcheck // Wrapped below.
	})
	if err != nil {
		return fmt.Errorf("create newsletter contact: %w", err)
	}

	slog.InfoContext(ctx, "newsletter subscription successful", "email", email, "contact_id", contactID)

	return nil
}

func (s *ResendEmailService) SendWelcomeEmail(ctx context.Context, email, name string) error {
	cfg := ctxkeys.Get(ctx, ctxkeys.Config)
	dashboardURL := cfg.FrontendURLFor(cfg.FrontendAppPath)
	subject, body := welcomeEmailTemplate(name, dashboardURL, s.appName)

	if err := s.send(ctx, "welcome", email, subject, body); err != nil {
		return fmt.Errorf("send welcome email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendEmailChangeCodeEmail(ctx context.Context, newEmail, code, userName string, expiry time.Duration) error {
	subject, body := emailChangeCodeTemplate(userName, code, s.appName, expiry)

	if err := s.send(ctx, "email_change_verification", newEmail, subject, body); err != nil {
		return fmt.Errorf("send email change verification: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendEmailChangeNotification(ctx context.Context, oldEmail, newEmail, userName string) error {
	subject, body := emailChangeNotificationTemplate(userName, newEmail, s.appName)

	if err := s.send(ctx, "email_change_notification", oldEmail, subject, body); err != nil {
		return fmt.Errorf("send email change notification: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendOAuthIdentityConnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error {
	subject, body := oauthIdentityConnectedEmailTemplate(userName, provider, providerEmail, s.appName)

	if err := s.send(ctx, "oauth_identity_connected", email, subject, body, "provider", provider); err != nil {
		return fmt.Errorf("send oauth identity connected email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendOAuthIdentityDisconnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error {
	subject, body := oauthIdentityDisconnectedEmailTemplate(userName, provider, providerEmail, s.appName)

	if err := s.send(ctx, "oauth_identity_disconnected", email, subject, body, "provider", provider); err != nil {
		return fmt.Errorf("send oauth identity disconnected email: %w", err)
	}

	return nil
}

func (s *ResendEmailService) SendAccountDeletedEmail(ctx context.Context, email, name string) error {
	subject, body := accountDeletedEmailTemplate(name, s.appName)

	if err := s.send(ctx, "account_deleted", email, subject, body); err != nil {
		return fmt.Errorf("send account deleted email: %w", err)
	}

	return nil
}

// send sends one e-mail and logs it. kind is a fixed word for what the e-mail is
// for. The span around the call and the line both hold Resend's message id, which
// finds the e-mail in Resend; the span never holds the address or the text.
func (s *ResendEmailService) send(ctx context.Context, kind, to, subject, body string, fields ...any) error {
	var messageID string

	err := traced(ctx, "send email", kind, func(ctx context.Context) (string, error) {
		response, err := s.client.Emails.SendWithContext(ctx, &resend.SendEmailRequest{
			From:    s.fromEmail,
			To:      []string{to},
			Subject: subject,
			Text:    body,
		})
		if err != nil {
			return "", err //nolint:wrapcheck // Every caller names the e-mail.
		}

		messageID = response.Id

		return messageID, nil
	})
	if err != nil {
		return err
	}

	slog.InfoContext(ctx, "email sent", append([]any{"type", kind, "to", to, "message_id", messageID}, fields...)...)

	return nil
}

// traced runs one call to Resend under a span that says what it was for and the
// id Resend gave the result. The request itself is the span below.
func traced(ctx context.Context, name, kind string, call func(ctx context.Context) (string, error)) error {
	return telemetry.Phase(ctx, name, func(ctx context.Context) error { //nolint:wrapcheck // The caller's own error.
		span := trace.SpanFromContext(ctx)
		span.SetAttributes(attribute.String("email.type", kind))

		id, err := call(ctx)
		metrics.EmailSent(ctx, kind, err)

		if id != "" {
			span.SetAttributes(attribute.String("email.message_id", id))
		}

		return err
	})
}
