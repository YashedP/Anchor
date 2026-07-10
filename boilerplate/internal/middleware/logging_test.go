//nolint:testpackage // Same-package coverage verifies the health-log classification helper directly.
package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestShouldLogRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		path       string
		statusCode int
		want       bool
	}{
		{name: "successful health", path: "/health", statusCode: http.StatusOK, want: false},
		{name: "failed health", path: "/health", statusCode: http.StatusInternalServerError, want: true},
		{name: "ordinary request", path: "/api/v1/session", statusCode: http.StatusOK, want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, test.path, nil)
			if got := shouldLogRequest(request, test.statusCode); got != test.want {
				t.Fatalf("shouldLogRequest() = %t, want %t", got, test.want)
			}
		})
	}
}
