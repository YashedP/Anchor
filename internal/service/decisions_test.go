//nolint:paralleltest // Replaces the process-wide logger.
package service_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type refusingReservations struct {
	repository.CheckoutReservationRepository

	err error
}

func (r refusingReservations) Acquire(context.Context, string, *model.CheckoutReservation) (*model.CheckoutReservation, error) {
	return nil, r.err
}

// Hypothesis: the two causes behind checkout_pending are not told apart, or no
// longer reach the caller as one.
func TestPendingCheckoutSaysWhichKind(t *testing.T) {
	for want, err := range map[string]error{
		"blocked another_plan_pending plan_id=pro": repository.ErrCheckoutOtherPlanPending,
		"blocked paid_waiting_for_webhook":         repository.ErrCheckoutAwaitingWebhook,
	} {
		ctx, recorded := decisiontest.Record(t.Context())
		subscriptions := service.NewSubscriptionService(nil, refusingReservations{err: err})

		if _, got := subscriptions.ReserveCheckout(ctx, serviceTestUserID, service.CheckoutReservationRequest{PlanID: model.SubscriptionPlanPro}); !errors.Is(got, service.ErrCheckoutPending) {
			t.Errorf("ReserveCheckout() error = %v, want ErrCheckoutPending", got)
		}

		decisiontest.Want(t, recorded.Notes(), want)
	}
}

// Hypothesis: front matter or a date that cannot be read goes unnoticed, is
// reported again by every request, or changes what is shown.
func TestBadFrontMatterIsRecordedAndReportedOnce(t *testing.T) {
	content := t.TempDir()

	for name, text := range map[string]string{
		"blog/broken.md":     "---\ntitle: [unclosed\n---\n\n# Broken",
		"blog/good.md":       "---\ntitle: Good\ndate: \"2026-01-02\"\n---\n\nText",
		"blog/undated.md":    "---\ntitle: Undated\ndate: \"soon\"\n---\n\nText",
		"docs/guide.md":      "---\ntitle: [unclosed\n---\n\n# Guide",
		"legal/privacy.md":   "---\ntitle: [unclosed\n---\n\n# Privacy",
		"legal/statement.md": "---\ntitle: Statement\n---\n\nText",
	} {
		path := filepath.Join(content, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	lines := logtest.Capture(t)
	blog, legal, docs := service.NewBlogService(content), service.NewLegalService(content), service.NewDocsService(content)

	if err := docs.BuildDocsTree(); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		ctx, recorded := decisiontest.Record(t.Context())

		posts, err := blog.Posts(ctx, service.BlogSortTitle)
		if err != nil || len(posts) != 3 {
			t.Fatalf("Posts() = %v, %v, want every post still shown", posts, err)
		}

		if _, err := legal.Page(ctx, "privacy"); err != nil {
			t.Fatal(err)
		}

		if _, err := blog.Post(ctx, "undated"); err != nil {
			t.Fatal(err)
		}

		decisiontest.Want(t, recorded.Notes(),
			"record_set_aside front_matter_unreadable content=blog count=1 file=broken.md",
			"record_set_aside date_unreadable content=blog count=1 file=undated.md",
			"record_set_aside front_matter_unreadable content=legal count=1 file=privacy.md",
			"record_set_aside date_unreadable content=blog count=1 file=undated.md",
		)
	}

	files := map[any]any{}
	for _, line := range lines.With("content metadata not read") {
		files[line["content"]] = line["files"]
	}

	if len(lines.With("content metadata not read")) != 3 || files["blog"] != "broken.md, undated.md" || files["docs"] != "guide.md" || files["legal"] != "privacy.md" {
		t.Errorf("lines = %s", lines)
	}
}
