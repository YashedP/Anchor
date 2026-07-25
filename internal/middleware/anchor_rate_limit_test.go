package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/YashedP/Anchor/internal/middleware"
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
