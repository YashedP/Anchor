//nolint:testpackage // Package-local test injects the narrow Resend contact contract.
package email

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/resend/resend-go/v2"
)

func TestSubscribeNewsletterPropagatesContext(t *testing.T) {
	t.Parallel()

	contacts := &recordingContactCreator{}
	service := &ResendEmailService{
		contacts:   contacts,
		audienceID: "audience",
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := service.SubscribeNewsletter(ctx, "user@example.com")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}

	if !errors.Is(contacts.contextErr, context.Canceled) {
		t.Fatalf("provider context error = %v", contacts.contextErr)
	}
}

type recordingContactCreator struct {
	contextErr error
}

func (c *recordingContactCreator) CreateWithContext(
	ctx context.Context,
	_ *resend.CreateContactRequest,
) (resend.CreateContactResponse, error) {
	c.contextErr = ctx.Err()

	return resend.CreateContactResponse{}, fmt.Errorf("fake contact creation: %w", ctx.Err())
}
