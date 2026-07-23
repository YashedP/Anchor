//nolint:testpackage,paralleltest
package email

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

func TestEmailTemplatesRenderRequiredValues(t *testing.T) {
	tests := []struct {
		name        string
		render      func() (string, string)
		contains    []string
		notContains []string
	}{
		{
			name: "password reset code",
			render: func() (string, string) {
				return passwordResetCodeEmailTemplate("RST1-CODE", "Acme", 7*time.Minute)
			},
			contains: []string{"Reset your password for Acme", "RST1-CODE", "7 minutes", "The Acme Team"},
		},
		{
			name: "sign-in code",
			render: func() (string, string) {
				return signInCodeEmailTemplate("ABCD-EFGH", "Acme", 10*time.Minute)
			},
			contains: []string{
				"Your sign-in code for Acme",
				"ABCD-EFGH",
				"10 minutes",
				"Support will never ask you for this code",
				"The Acme Team",
			},
		},
		{
			name: "recent auth code",
			render: func() (string, string) {
				return recentAuthCodeEmailTemplate("JKMN-PQRS", "Acme", 10*time.Minute)
			},
			contains: []string{
				"Confirm your identity for Acme",
				"JKMN-PQRS",
				"10 minutes",
				"Support will never ask you for this code",
				"The Acme Team",
			},
		},
		{
			name: "welcome",
			render: func() (string, string) {
				return welcomeEmailTemplate("Ada", "https://app.example.com/app/dashboard", "Acme")
			},
			contains: []string{"Welcome to Acme!", "Hi Ada", "https://app.example.com/app/dashboard", "The Acme Team"},
		},
		{
			name: "email change code",
			render: func() (string, string) {
				return emailChangeCodeTemplate("Ada", "MAIL-CODE", "Acme", 12*time.Minute)
			},
			contains: []string{"Verify your new email for Acme", "Hi Ada", "MAIL-CODE", "12 minutes", "The Acme Team"},
		},
		{
			name: "email change notification",
			render: func() (string, string) {
				return emailChangeNotificationTemplate("Ada", "new@example.com", "Acme")
			},
			contains: []string{
				"Email change requested for Acme",
				"Hi Ada",
				"new@example.com",
				"enter the verification code sent to the new address",
				"The Acme Team",
			},
			notContains: []string{"click", "link", "http://", "https://"},
		},
		{
			name: "oauth connected",
			render: func() (string, string) {
				return oauthIdentityConnectedEmailTemplate("Ada", "GitHub", "ada@github.example", "Acme")
			},
			contains: []string{"GitHub connected to your Acme account", "Hi Ada", "GitHub", "ada@github.example", "The Acme Team"},
		},
		{
			name: "oauth disconnected",
			render: func() (string, string) {
				return oauthIdentityDisconnectedEmailTemplate("Ada", "Google", "ada@gmail.example", "Acme")
			},
			contains: []string{"Google disconnected from your Acme account", "Hi Ada", "Google", "ada@gmail.example", "The Acme Team"},
		},
		{
			name: "account deleted",
			render: func() (string, string) {
				return accountDeletedEmailTemplate("Ada", "Acme")
			},
			contains: []string{"Your Acme account has been deleted", "Hi Ada", "permanently deleted from Acme", "The Acme Team"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			subject, body := tt.render()
			if subject == "" || body == "" {
				t.Fatalf("template returned empty subject/body: %q/%q", subject, body)
			}

			combined := subject + "\n" + body
			for _, want := range tt.contains {
				if !strings.Contains(combined, want) {
					t.Fatalf("template output missing %q:\n%s", want, combined)
				}
			}

			for _, unwanted := range tt.notContains {
				if strings.Contains(strings.ToLower(combined), strings.ToLower(unwanted)) {
					t.Fatalf("template output unexpectedly contains %q:\n%s", unwanted, combined)
				}
			}

			if strings.Contains(tt.name, "code") && strings.Contains(body, "http") {
				t.Fatalf("email-code template contains a scanner-followable URL: %s", body)
			}
		})
	}
}

func TestDevEmailServiceMethodsAreLocalNoOps(t *testing.T) {
	service := NewDevEmailService("noreply@example.com", "", "Acme")
	ctx := ctxkeys.Set(context.Background(), ctxkeys.Config, &config.Config{
		FrontendURL:     "https://app.example.com",
		FrontendAppPath: "/app/dashboard",
	})

	tests := []struct {
		name string
		call func() error
	}{
		{name: "password reset code", call: func() error {
			return service.SendPasswordResetCodeEmail(ctx, "ada@example.com", "RST1-CODE", 10*time.Minute)
		}},
		{name: "sign-in code", call: func() error { return service.SendSignInCodeEmail(ctx, "ada@example.com", "ABCD-EFGH", 10*time.Minute) }},
		{name: "recent-auth code", call: func() error {
			return service.SendRecentAuthCodeEmail(ctx, "ada@example.com", "JKMN-PQRS", 10*time.Minute)
		}},
		{name: "newsletter", call: func() error { return service.SubscribeNewsletter(ctx, "ada@example.com") }},
		{name: "welcome", call: func() error { return service.SendWelcomeEmail(ctx, "ada@example.com", "Ada") }},
		{name: "email change code", call: func() error {
			return service.SendEmailChangeCodeEmail(ctx, "new@example.com", "MAIL-CODE", "Ada", 10*time.Minute)
		}},
		{name: "email change notification", call: func() error {
			return service.SendEmailChangeNotification(ctx, "old@example.com", "new@example.com", "Ada")
		}},
		{name: "oauth connected", call: func() error {
			return service.SendOAuthIdentityConnectedEmail(ctx, "ada@example.com", "GitHub", "ada@github.example", "Ada")
		}},
		{name: "oauth disconnected", call: func() error {
			return service.SendOAuthIdentityDisconnectedEmail(ctx, "ada@example.com", "Google", "ada@gmail.example", "Ada")
		}},
		{name: "account deleted", call: func() error { return service.SendAccountDeletedEmail(ctx, "ada@example.com", "Ada") }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); err != nil {
				t.Fatalf("%s error = %v, want nil", tt.name, err)
			}
		})
	}
}

func TestResendSubscribeNewsletterRequiresAudience(t *testing.T) {
	service := NewEmailService("unused-api-key", "noreply@example.com", "", "Acme")

	err := service.SubscribeNewsletter(context.Background(), "ada@example.com")
	if !errors.Is(err, ErrNewsletterAudienceNotConfigured) {
		t.Fatalf("SubscribeNewsletter() error = %v, want ErrNewsletterAudienceNotConfigured", err)
	}
}
