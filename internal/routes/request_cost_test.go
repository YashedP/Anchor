package routes_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/routes"
)

// BenchmarkRequestThatDecidesNothing is what every request pays for the
// middleware and its records, with a recording span and a request line.
func BenchmarkRequestThatDecidesNothing(b *testing.B) {
	previous := slog.Default()

	slog.SetDefault(slog.New(slog.DiscardHandler))
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	b.Cleanup(func() {
		slog.SetDefault(previous)
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
	})

	handler := routes.SetupRoutes(newSecurityRouteTestApp(b))

	b.ReportAllocs()

	for b.Loop() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/robots.txt", nil))
	}
}
