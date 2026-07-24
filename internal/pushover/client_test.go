package pushover

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
