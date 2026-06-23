//nolint:testpackage,paralleltest // Package-local tests exercise the webhook HTTP boundary.
package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/service/payment"
)

var errWebhookInfrastructure = errors.New("webhook database unavailable")

func TestPaymentWebhookResponseClassification(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		provider   string
		serviceErr error
		wantStatus int
	}{
		{
			name:       "oversized payload",
			body:       strings.Repeat("x", paymentWebhookBodyLimit+1),
			provider:   "stripe",
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:       "invalid signature",
			body:       `{}`,
			provider:   "stripe",
			serviceErr: payment.ErrInvalidWebhook,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "unknown provider",
			body:       `{}`,
			provider:   "unknown",
			serviceErr: payment.ErrProviderNotFound,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "infrastructure failure",
			body:       `{}`,
			provider:   "stripe",
			serviceErr: errWebhookInfrastructure,
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "success",
			body:       `{}`,
			provider:   "stripe",
			wantStatus: http.StatusOK,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payments := &stubBillingPaymentService{webhookErr: test.serviceErr}
			handler := NewBillingHandler(nil, nil, nil, payments)
			request := httptest.NewRequestWithContext(
				t.Context(),
				http.MethodPost,
				"/webhooks/payment/"+test.provider,
				strings.NewReader(test.body),
			)
			request.SetPathValue("provider", test.provider)

			response := httptest.NewRecorder()

			handler.Webhook(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; body=%q", response.Code, test.wantStatus, response.Body.String())
			}

			if test.wantStatus == http.StatusRequestEntityTooLarge && payments.webhookCalls != 0 {
				t.Fatalf("provider called %d times for oversized payload", payments.webhookCalls)
			}
		})
	}
}

type stubBillingPaymentService struct {
	webhookErr   error
	webhookCalls int
}

func (s *stubBillingPaymentService) DefaultName() string {
	return "stripe"
}

func (s *stubBillingPaymentService) CreateCheckoutURL(context.Context, string, string, string, string, string, string) (string, error) {
	return "", nil
}

func (s *stubBillingPaymentService) CustomerPortalURL(context.Context, string, string) (string, error) {
	return "", nil
}

func (s *stubBillingPaymentService) HandleWebhook(context.Context, string, []byte, http.Header) error {
	s.webhookCalls++

	return s.webhookErr
}
