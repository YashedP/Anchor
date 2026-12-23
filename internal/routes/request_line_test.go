package routes_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/routes"
)

// Hypothesis: a refused request's line, written outside the layer that refused
// it, says neither which route it was for nor why, or shows the raw path.
//
//nolint:paralleltest,gocognit // Replaces the process-wide tracer provider and slog default; one table.
func TestRequestLineExplainsARefusal(t *testing.T) {
	const marker = "MARKER-51c9"

	spans := tracetest.NewInMemoryExporter()
	previousLogger := slog.Default()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		slog.SetDefault(previousLogger)
	})

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))

	for name, test := range map[string]struct {
		method, target string
		header         http.Header
		status         int
		line           map[string]any
	}{
		"before the router": {
			http.MethodPost, "/v1/goals/" + marker + "/entries/3/complete", nil, http.StatusForbidden,
			map[string]any{"route": "/v1/goals/{id}/entries/{step}/complete", "problem_code": "invalid_csrf_token", "path_prefix": nil},
		},
		"by the route": {
			http.MethodGet, "/v1/goals/" + marker, nil, http.StatusUnauthorized,
			map[string]any{"route": "/v1/goals/{id}", "problem_code": "unauthorized", "path_prefix": nil},
		},
		"key not allowed": {
			http.MethodGet, "/v1/session",
			http.Header{"Authorization": {"Bearer " + marker}},
			http.StatusForbidden,
			map[string]any{"route": "/v1/session", "problem_code": "api_key_not_allowed"},
		},
		"no such page": {
			http.MethodGet, "/v1/" + marker, nil, http.StatusNotFound,
			map[string]any{"route": "/{path...}", "path_prefix": "/v1/", "problem_code": "unknown_path"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer

			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			spans.Reset()

			request := httptest.NewRequestWithContext(context.Background(), test.method, test.target, nil)
			request.Header = test.header.Clone()

			if request.Header == nil {
				request.Header = http.Header{}
			}

			request.Header.Set("X-Forwarded-For", "203.0.113.9")

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			line := requestLogLine(t, logs.String())
			if response.Code != test.status || line["status"] != float64(test.status) {
				t.Errorf("status = %d, logged %v, want %d", response.Code, line["status"], test.status)
			}

			for key, want := range test.line {
				if line[key] != want {
					t.Errorf("%s = %v, want %v", key, line[key], want)
				}
			}

			if strings.Contains(logs.String(), marker) {
				t.Errorf("the log holds the raw path: %s", &logs)
			}

			attributes := map[string]any{}
			for _, kv := range spans.GetSpans()[0].Attributes {
				attributes[string(kv.Key)] = kv.Value.AsInterface()
			}

			if attributes["problem.code"] != test.line["problem_code"] {
				t.Errorf("span problem.code = %v, want %v", attributes["problem.code"], test.line["problem_code"])
			}

			if attributes["client.address"] != line["remote_addr"] || line["remote_addr"] == "203.0.113.9" {
				t.Errorf("client.address = %v, remote_addr = %v, want the checked one in both", attributes["client.address"], line["remote_addr"])
			}

			if name == "no such page" && strings.Contains(fmt.Sprint(attributes), marker) {
				t.Errorf("the span holds a path nobody serves: %v", attributes)
			}
		})
	}
}
