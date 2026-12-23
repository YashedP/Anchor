//nolint:testpackage // Same-package tests swap in-memory exporters behind the private provider builder.
package telemetry

import (
	"net/http"
	"testing"
)

func TestRouteLabelIsAFixedWordWhenNoPatternMatched(t *testing.T) {
	t.Parallel()

	// Stands in for a middleware, such as CORS or a rate limit, that answers
	// before the router is reached.
	rejectBeforeRouter := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})
	}

	// With no catch-all pattern the mux answers a wrong method by itself.
	getOnly := http.NewServeMux()
	getOnly.HandleFunc("GET /v1/goals/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	tests := []struct {
		name       string
		inner      func(http.Handler) http.Handler
		mux        *http.ServeMux
		method     string
		wantStatus int
	}{
		{name: "rejected before the router", inner: rejectBeforeRouter, mux: testMux(), method: http.MethodGet, wantStatus: http.StatusForbidden},
		{name: "answered by the mux with no pattern", inner: copyRequest, mux: getOnly, method: http.MethodDelete, wantStatus: http.StatusMethodNotAllowed},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			const rawID = "8f2c1a77"

			sdk := newInMemory(t)
			handler := sdk.middleware()(test.inner(RouteMiddleware(test.mux)))

			if response := serve(handler, test.method, "/v1/goals/"+rawID, nil); response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			sets := sdk.requestDurationAttributes(t)
			if len(sets) != 1 {
				t.Fatalf("http.server.request.duration has %d label sets, want 1: %v", len(sets), sets)
			}

			route, found := sets[0].Value("http.route")
			if !found || route.AsString() != unmatchedRoute {
				t.Errorf("http.route = %q (present %t), want %q", route.AsString(), found, unmatchedRoute)
			}

			spans := sdk.endedSpans(t)
			if len(spans) != 1 {
				t.Fatalf("exported %d spans, want 1", len(spans))
			}

			// The word is a metric label only: a span has a route when a pattern matched.
			if route, found := spanAttribute(spans[0], "http.route"); found {
				t.Errorf("span http.route = %q, want none", route)
			}
		})
	}
}
