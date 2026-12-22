package pushover

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientSendOmitsDeviceAndMapsEmergencyFields(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1/messages.json" {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm() error = %v", err)
		}
		if _, exists := r.Form["device"]; exists {
			t.Error("provider request included device, want all-device delivery")
		}
		for key, want := range map[string]string{
			"priority": "2", "retry": "60", "expire": "1800", "sound": "persistent",
			"callback": "https://api.example/webhooks/pushover/receipts/public-id",
			"url":      "https://app.example/respond/public#token=opaque",
		} {
			if got := r.Form.Get(key); got != want {
				t.Errorf("form %s = %q, want %q", key, got, want)
			}
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 1, "request": "request-safe-id", "receipt": "receipt-id",
		})
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	result, err := client.Send(context.Background(), SendRequest{
		Token: "token", User: "user", Title: "title", Message: "message",
		URL: "https://app.example/respond/public#token=opaque", URLTitle: "Respond in Anchor",
		Priority: 2, Retry: 60, Expire: 1800, Sound: "persistent",
		CallbackURL: "https://api.example/webhooks/pushover/receipts/public-id",
	})
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if result.RequestID != "request-safe-id" || result.Receipt != "receipt-id" {
		t.Fatalf("Send() = %+v", result)
	}
}

func TestClientSendMapsHighPriorityWithoutEmergencyFields(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm() error = %v", err)
		}
		if got := r.Form.Get("priority"); got != "1" {
			t.Errorf("priority = %q, want 1", got)
		}
		for _, field := range []string{"retry", "expire", "callback", "sound"} {
			if _, exists := r.Form[field]; exists {
				t.Errorf("high-priority request unexpectedly included %s", field)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 1, "request": "high-priority-request",
		})
	}))
	defer server.Close()

	result, err := NewClient(server.URL, server.Client()).Send(context.Background(), SendRequest{
		Token: "token", User: "user", Title: "title", Message: "message", Priority: 1,
	})
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if result.RequestID != "high-priority-request" || result.Receipt != "" {
		t.Fatalf("Send() = %+v, want request ID without receipt", result)
	}
}

func TestClientSendRejectsEmergencySuccessWithoutReceipt(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 1, "request": "ambiguous-emergency-request",
		})
	}))
	defer server.Close()

	result, err := NewClient(server.URL, server.Client()).Send(context.Background(), SendRequest{
		Token: "token", User: "user", Title: "title", Message: "message",
		Priority: 2, Retry: 60, Expire: 1800,
	})
	if !errors.Is(err, ErrMissingReceipt) {
		t.Fatalf("Send() error = %v, want ErrMissingReceipt", err)
	}
	if result.RequestID != "ambiguous-emergency-request" {
		t.Fatalf("Send() request ID = %q, want ambiguous request ID", result.RequestID)
	}
}

func TestClientReceiptAndCancel(t *testing.T) {
	t.Parallel()

	var canceled atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/1/receipts/receipt-id.json":
			if got := r.URL.Query().Get("token"); got != "token" {
				t.Errorf("receipt token = %q, want token", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 1, "acknowledged": 1, "expired": 0, "called_back": 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/1/receipts/receipt-id/cancel.json":
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			if err := r.ParseForm(); err != nil {
				t.Errorf("ParseForm() error = %v", err)
			}
			if got := r.Form.Get("token"); got != "token" {
				t.Errorf("cancel token = %q, want token", got)
			}
			canceled.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	receipt, err := client.Receipt(context.Background(), "token", "receipt-id")
	if err != nil {
		t.Fatalf("Receipt() error = %v", err)
	}
	if !receipt.Acknowledged || receipt.Expired || !receipt.CalledBack {
		t.Fatalf("Receipt() = %+v", receipt)
	}
	if err := client.Cancel(context.Background(), "token", "receipt-id"); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if !canceled.Load() {
		t.Fatal("Cancel() did not call the provider cancellation endpoint")
	}
}

func TestClientClassifiesFailuresWithoutReturningProviderBodies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		body   map[string]any
		want   error
	}{
		{name: "invalid credentials", status: 400, body: map[string]any{"status": 0, "errors": []string{"user identifier is invalid"}}, want: ErrInvalidCredentials},
		{name: "invalid content", status: 400, body: map[string]any{"status": 0, "errors": []string{"message too long"}}, want: ErrInvalidContent},
		{name: "rate limited", status: 429, body: map[string]any{"status": 0}, want: ErrRateLimited},
		{name: "temporary server", status: 503, body: map[string]any{"status": 0}, want: ErrTemporary},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_ = json.NewEncoder(w).Encode(test.body)
			}))
			defer server.Close()

			_, err := NewClient(server.URL, server.Client()).Send(context.Background(), SendRequest{
				Token: "token", User: "user", Title: "title", Message: "message",
			})
			if !errors.Is(err, test.want) {
				t.Fatalf("Send() error = %v, want %v", err, test.want)
			}
			if status, ok := HTTPStatus(err); !ok || status != test.status {
				t.Fatalf("HTTPStatus(error) = %d/%t, want %d/true", status, ok, test.status)
			}
		})
	}
}

func TestClientTellsQuotaFromShortTermLimit(t *testing.T) {
	t.Parallel()

	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	tests := []struct {
		name             string
		header           map[string]string
		want             error
		minimum, maximum time.Duration
	}{
		{name: "no headers", want: ErrRateLimited},
		{name: "retry after", header: map[string]string{"Retry-After": "30"}, want: ErrRateLimited, minimum: 30 * time.Second, maximum: 30 * time.Second},
		{name: "quota remaining", header: map[string]string{"X-Limit-App-Remaining": "12", "X-Limit-App-Reset": reset}, want: ErrRateLimited},
		{name: "quota exhausted", header: map[string]string{"X-Limit-App-Remaining": "0", "X-Limit-App-Reset": reset}, want: ErrQuotaExhausted, minimum: 59 * time.Minute, maximum: time.Hour},
		{name: "quota exhausted without reset", header: map[string]string{"X-Limit-App-Remaining": "0"}, want: ErrQuotaExhausted},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for key, value := range test.header {
					w.Header().Set(key, value)
				}
				http.Error(w, "not JSON", http.StatusTooManyRequests)
			}))
			defer server.Close()

			_, err := NewClient(server.URL, server.Client()).Send(context.Background(), SendRequest{Token: "token", User: "user"})
			if !errors.Is(err, test.want) {
				t.Fatalf("Send() error = %v, want %v", err, test.want)
			}
			if got := RetryAfter(err); got < test.minimum || got > test.maximum {
				t.Fatalf("RetryAfter() = %s, want [%s,%s]", got, test.minimum, test.maximum)
			}
		})
	}
}

func TestClientLimitsConcurrentProviderRequestsToTwo(t *testing.T) {
	t.Parallel()

	var active atomic.Int32
	var maximum atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		current := active.Add(1)
		for {
			old := maximum.Load()
			if current <= old || maximum.CompareAndSwap(old, current) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		active.Add(-1)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 1, "request": "request-id"})
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	done := make(chan struct{}, 6)
	for range 6 {
		go func() {
			_, _ = client.Send(context.Background(), SendRequest{Token: "token", User: "user", Title: "title", Message: "message"})
			done <- struct{}{}
		}()
	}
	for range 6 {
		<-done
	}
	if got := maximum.Load(); got > 2 {
		t.Fatalf("maximum concurrent requests = %d, want <= 2", got)
	}
}
