package repository_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	dbpkg "github.com/YashedP/Anchor/internal/db"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
)

// TestDispatcherTracesOneDeliveryAndKeepsMetricLabelsFixed covers the ways
// delivery monitoring could go wrong: an idle dispatcher writing a trace every
// second, a delivery whose provider call and queries land in separate traces
// so a slow one cannot be found, a creating request that cannot be tied to its
// notification, credentials or message text reaching a span, and an id used as
// a metric label.
//
// It replaces the process-wide OpenTelemetry providers, so it must not run in
// parallel.
func TestDispatcherTracesOneDeliveryAndKeepsMetricLabelsFixed(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	reader := sdkmetric.NewManualReader()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))

	otel.SetTracerProvider(tracerProvider)
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})

	ctx := context.Background()

	// db.Init opens the pool the way the server does, so queries are traced.
	database, err := dbpkg.Init(ctx, "sqlite", filepath.Join(t.TempDir(), "telemetry.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("db.Init() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	repositoryMigrationMu.Lock()
	err = dbpkg.RunMigrations(database.DB, "sqlite")
	repositoryMigrationMu.Unlock()
	if err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}

	seedUser(t, database, "owner-trace")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{6}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	fake := &fakePushover{status: http.StatusServiceUnavailable, body: "{}"}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	provider := pushover.NewClient(server.URL, server.Client())
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-trace")
	automation := createTestAutomation(t, anchor, "owner-trace", model.ResponseAcknowledge)

	if err := workers.RunDispatcher(ctx); err != nil {
		t.Fatalf("idle RunDispatcher() error = %v", err)
	}
	if idle := recordedSpans(spans.GetSpans()); len(idle) != 0 {
		t.Fatalf("idle dispatcher poll exported %d spans, want 0", len(idle))
	}

	// The creating request: its span must name the notification it made.
	requestCtx, requestSpan := tracerProvider.Tracer("test").Start(ctx, "POST /v1/automations/{automation_id}/trigger")
	notification, _, err := anchor.Trigger(requestCtx, "owner-trace", automation.ID, service.TriggerInput{
		IdempotencyKey: "trace-delivery",
	})
	requestSpan.End()
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	created := spanNamed(t, spans.GetSpans(), "POST /v1/automations/{automation_id}/trigger")
	if got := spanAttribute(created, "anchor.notification_id"); got != notification.ID {
		t.Fatalf("creating request span anchor.notification_id = %q, want %q", got, notification.ID)
	}
	spans.Reset()

	if err := workers.RunSweeper(ctx); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if got := spanAttribute(spanNamed(t, spans.GetSpans(), "anchor.sweeper.notification"), "anchor.notification_id"); got != notification.ID {
		t.Fatalf("sweeper's trace names notification %q, want %q", got, notification.ID)
	}
	spans.Reset()

	// First dispatch fails temporarily and is rescheduled; the second is accepted.
	if err := workers.RunDispatcher(ctx); err != nil {
		t.Fatalf("failing RunDispatcher() error = %v", err)
	}
	retried := spans.GetSpans()
	assertDeliveryTrace(t, retried, notification.ID, "retry_scheduled", "provider_temporary")
	spans.Reset()

	clock.now = clock.now.Add(providerRetryWait)
	fake.answer(http.StatusOK, `{"status":1,"request":"request-trace"}`)
	if err := workers.RunDispatcher(ctx); err != nil {
		t.Fatalf("accepted RunDispatcher() error = %v", err)
	}
	accepted := spans.GetSpans()
	assertDeliveryTrace(t, accepted, notification.ID, "accepted", "")

	for _, span := range append(retried, accepted...) {
		for _, attr := range span.Attributes {
			value := attr.Value.String()
			if strings.Contains(value, strings.Repeat("a", 30)) || strings.Contains(value, strings.Repeat("b", 30)) ||
				strings.Contains(value, "Exercise the delivery lifecycle") || strings.Contains(value, "#token=") {
				t.Errorf("span %q attribute %q holds a credential, message text or response link", span.Name, attr.Key)
			}
		}
	}

	assertDeliveryMetricLabels(t, reader, notification.ID)
}

// providerRetryWait is the first retry delay the dispatcher schedules.
const providerRetryWait = 5 * time.Second

func assertDeliveryTrace(t *testing.T, spans tracetest.SpanStubs, notificationID, wantOutcome, wantErrorType string) {
	t.Helper()

	root := spanNamed(t, spans, "anchor.delivery")
	if root.Parent.IsValid() {
		t.Errorf("anchor.delivery has a parent span, want a root")
	}
	if got := spanAttribute(root, "anchor.notification_id"); got != notificationID {
		t.Errorf("anchor.delivery anchor.notification_id = %q, want %q", got, notificationID)
	}
	if got := spanAttribute(root, "outcome"); got != wantOutcome {
		t.Errorf("anchor.delivery outcome = %q, want %q", got, wantOutcome)
	}
	if got := spanAttribute(root, "error.type"); got != wantErrorType {
		t.Errorf("anchor.delivery error.type = %q, want %q", got, wantErrorType)
	}

	send := spanNamed(t, spans, "pushover.send")
	if send.Parent.SpanID() != root.SpanContext.SpanID() {
		t.Errorf("pushover.send is not a child of anchor.delivery")
	}

	queries := 0
	for _, span := range spans {
		if span.SpanContext.TraceID() != root.SpanContext.TraceID() {
			t.Errorf("span %q is in another trace than its delivery", span.Name)
		}
		if spanAttribute(span, "db.system.name") != "" {
			queries++
		}
	}
	if queries == 0 {
		t.Errorf("delivery trace holds no database spans, want the dispatch queries")
	}
}

func assertDeliveryMetricLabels(t *testing.T, reader *sdkmetric.ManualReader, notificationID string) {
	t.Helper()

	allowed := map[string]map[string]bool{
		"outcome":    {"accepted": true, "retry_scheduled": true, "suspended": true, "failed": true, "error": true},
		"urgency":    {"routine": true, "important": true, "emergency": true},
		"error.type": {"provider_temporary": true},
	}

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}

	seen := map[string]int{}
	check := func(name string, attrs attribute.Set) {
		seen[name]++
		for _, attr := range attrs.ToSlice() {
			if !allowed[string(attr.Key)][attr.Value.String()] {
				t.Errorf("metric %s label %s=%q is not from the fixed list", name, attr.Key, attr.Value.String())
			}
			if strings.Contains(attr.Value.String(), notificationID) {
				t.Errorf("metric %s label %s holds the notification id", name, attr.Key)
			}
		}
	}

	for _, scope := range collected.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if !strings.HasPrefix(metric.Name, "anchor.delivery.") {
				continue
			}
			switch data := metric.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					check(metric.Name, point.Attributes)
				}
			case metricdata.Histogram[float64]:
				for _, point := range data.DataPoints {
					check(metric.Name, point.Attributes)
				}
			}
		}
	}

	// Two dispatches: retry_scheduled and accepted; two sends: error and accepted; one acceptance.
	want := map[string]int{"anchor.delivery.results": 2, "anchor.delivery.send.duration": 2, "anchor.delivery.time_to_accept": 1}
	for name, count := range want {
		if seen[name] != count {
			t.Errorf("metric %s has %d series, want %d", name, seen[name], count)
		}
	}
}

func spanNamed(t *testing.T, spans tracetest.SpanStubs, name string) tracetest.SpanStub {
	t.Helper()

	for _, span := range spans {
		if span.Name == name {
			return span
		}
	}
	t.Fatalf("no span named %q among %d spans", name, len(spans))

	return tracetest.SpanStub{}
}

func spanAttribute(span tracetest.SpanStub, key string) string {
	for _, attr := range span.Attributes {
		if string(attr.Key) == key {
			return attr.Value.String()
		}
	}

	return ""
}
