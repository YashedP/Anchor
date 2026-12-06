package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
)

func TestAnchorResponseRateLimitCoversIPNotificationAndFailedTokenHash(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAnchorRateLimiter(requestIPResolver{})
	calls := 0
	handler := limiter.LimitResponse(func(http.ResponseWriter, *http.Request) error {
		calls++

		return nil
	})

	for index := range 20 {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/notification-responses/public-1", nil)
		request.Header.Set("X-Test-Ip", "203.0.113.10")
		request.Header.Set("X-Anchor-Response-Token", "wrong-token-"+strconv.Itoa(index))
		request.SetPathValue("notification_public_id", "public-1")
		if err := handler(httptest.NewRecorder(), request); err != nil {
			t.Fatalf("response attempt %d error = %v", index, err)
		}
	}

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/notification-responses/public-1", nil)
	request.Header.Set("X-Test-Ip", "203.0.113.10")
	request.Header.Set("X-Anchor-Response-Token", "another-token")
	request.SetPathValue("notification_public_id", "public-1")
	if err := handler(httptest.NewRecorder(), request); err == nil {
		t.Fatal("twenty-first response attempt was not rate limited")
	}
	if calls != 20 {
		t.Fatalf("wrapped handler calls = %d, want 20", calls)
	}
}

func TestReminderManagementRateLimitIsSharedPerOwner(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAnchorRateLimiter(requestIPResolver{})
	calls := 0
	handler := limiter.LimitReminderManagement(func(http.ResponseWriter, *http.Request) error {
		calls++
		return nil
	})
	ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{Subject: "owner-1", Kind: model.CredentialKindSession})
	for index := range 120 {
		path := "/v1/reminders"
		if index%2 == 1 {
			path = "/v1/birthday-policy"
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodPatch, path, nil)
		if err := handler(httptest.NewRecorder(), request); err != nil {
			t.Fatalf("Reminder write %d error = %v", index, err)
		}
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/reminders", nil)
	if err := handler(httptest.NewRecorder(), request); err == nil {
		t.Fatal("121st Reminder write was not rate limited")
	}
	if calls != 120 {
		t.Fatalf("wrapped handler calls = %d, want 120", calls)
	}
}
