//nolint:testpackage // Same-package tests reach the private endpoint check and log sink.
package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
)

func TestParseEndpoint(t *testing.T) {
	t.Parallel()

	valid := map[string]string{
		"":                               "",
		"   ":                            "",
		"http://otelcol-agent:4318":      "http://otelcol-agent:4318",
		" http://otelcol-agent:4318/ ":   "http://otelcol-agent:4318",
		"https://collector.example":      "https://collector.example",
		"http://127.0.0.1:4318/otlp//":   "http://127.0.0.1:4318/otlp",
		"http://[::1]:4318":              "http://[::1]:4318",
		"http://otelcol-agent:4317":      "http://otelcol-agent:4317",
		"https://collector.example/base": "https://collector.example/base",
	}
	for raw, want := range valid {
		parsed, err := parseEndpoint(raw)
		if err != nil {
			t.Errorf("parseEndpoint(%q) error = %v, want none", raw, err)

			continue
		}

		got := ""
		if parsed != nil {
			got = parsed.String()
		}

		if got != want {
			t.Errorf("parseEndpoint(%q) = %q, want %q", raw, got, want)
		}
	}

	invalid := map[string]error{
		"otelcol-agent:4318":                errEndpointScheme,
		"127.0.0.1:1":                       errEndpointUnparseable,
		"localhost":                         errEndpointScheme,
		"//otelcol-agent:4318":              errEndpointScheme,
		"grpc://otelcol-agent:4317":         errEndpointScheme,
		"http://exa mple:4318":              errEndpointUnparseable,
		"http://":                           errEndpointHost,
		"http://:4318":                      errEndpointHost,
		"http://user:hunter2@otelcol:4318":  errEndpointCredentials,
		"http://otelcol-agent:4318?key=abc": errEndpointQuery,
		"http://otelcol-agent:4318#part":    errEndpointQuery,
	}
	for raw, want := range invalid {
		parsed, err := parseEndpoint(raw)
		if !errors.Is(err, want) {
			t.Errorf("parseEndpoint(%q) error = %v, want %v", raw, err, want)
		}

		if parsed != nil {
			t.Errorf("parseEndpoint(%q) returned a URL with an error", raw)
		}
	}
}

// levelWarn is how slog's JSON handler prints the warn level.
const levelWarn = "WARN"

// captureLogs sends slog's default output to a buffer as JSON for one test.
// Callers do not run in parallel: the default logger is process-wide.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	previous := slog.Default()
	buffer := &bytes.Buffer{}

	slog.SetDefault(slog.New(NewLogHandler(slog.NewJSONHandler(buffer, nil), testService, testEnv)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	return buffer
}

// logLines decodes every captured line, failing on one that is not JSON.
func logLines(t *testing.T, buffer *bytes.Buffer) []map[string]any {
	t.Helper()

	var lines []map[string]any

	scanner := bufio.NewScanner(bytes.NewReader(buffer.Bytes()))
	for scanner.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("log line %q is not a JSON object: %v", scanner.Text(), err)
		}

		lines = append(lines, line)
	}

	return lines
}

//nolint:paralleltest // Captures the process-wide default logger.
func TestMalformedEndpointTurnsExportOffWithOneWarning(t *testing.T) {
	for _, endpoint := range []string{
		"collector.internal:4318",
		"127.0.0.1:1",
		"http://exa mple:4318",
		"http://user:hunter2@otelcol-agent:4318",
	} {
		buffer := captureLogs(t)

		sdk := newProviders(context.Background(), Config{ServiceName: testService, Environment: testEnv, Endpoint: endpoint})
		if sdk.exporting {
			t.Errorf("endpoint %q: export is on, want off", endpoint)
		}

		lines := logLines(t, buffer)
		if len(lines) != 1 {
			t.Fatalf("endpoint %q: %d log lines, want one warning: %s", endpoint, len(lines), buffer.String())
		}

		line := lines[0]
		if line["level"] != levelWarn || line["service"] != testService {
			t.Errorf("endpoint %q: line = %v, want a WARN line with the service field", endpoint, line)
		}

		if message, _ := line["msg"].(string); !strings.Contains(message, "OTEL_EXPORTER_OTLP_ENDPOINT") {
			t.Errorf("endpoint %q: msg = %q, want it to name the variable", endpoint, message)
		}

		// The value may hold credentials, so the line never quotes it.
		if strings.Contains(buffer.String(), endpoint) || strings.Contains(buffer.String(), "hunter2") {
			t.Errorf("endpoint %q: the warning quotes the value: %s", endpoint, buffer.String())
		}

		// With export off there is nothing to flush, so exit does not wait
		// out the five-second deadline.
		started := time.Now()

		sdk.shutdown(context.Background())

		if elapsed := time.Since(started); elapsed > time.Second {
			t.Errorf("endpoint %q: shutdown took %s with export off", endpoint, elapsed)
		}

		if after := logLines(t, buffer); len(after) != 1 {
			t.Errorf("endpoint %q: shutdown logged: %s", endpoint, buffer.String())
		}
	}
}

//nolint:paralleltest // Captures the process-wide default logger.
func TestGRPCPortIsFlaggedAndExportStaysOn(t *testing.T) {
	buffer := captureLogs(t)

	sdk := newProviders(context.Background(), Config{ServiceName: testService, Environment: testEnv, Endpoint: "http://127.0.0.1:4317"})
	if !sdk.exporting {
		t.Error("export is off for a well-formed endpoint on port 4317")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sdk.shutdown(ctx)

	if !strings.Contains(buffer.String(), "4318") {
		t.Errorf("no hint about the HTTP port in: %s", buffer.String())
	}
}

// OpenTelemetry's own diagnostics must come out as slog lines. The stock
// logger prints plain text on stderr, which Docker's log would carry with no
// level and no service field.
//
//nolint:paralleltest // Setup replaces process-wide OpenTelemetry globals and the test captures the default logger.
func TestSDKDiagnosticsGoThroughSlog(t *testing.T) {
	buffer := captureLogs(t)

	shutdown := Setup(context.Background(), Config{ServiceName: testService, Environment: testEnv})
	t.Cleanup(shutdown)

	// The exporter reports a URL it cannot parse through OpenTelemetry's
	// internal logger and carries on. No connection is made.
	exporter, err := otlptracehttp.New(context.Background(), otlptracehttp.WithEndpointURL("http://exa mple:4318"))
	if err != nil {
		t.Fatalf("otlptracehttp.New() error = %v", err)
	}

	t.Cleanup(func() { _ = exporter.Shutdown(context.Background()) })

	lines := logLines(t, buffer)
	if len(lines) != 1 {
		t.Fatalf("%d log lines, want one from the SDK: %s", len(lines), buffer.String())
	}

	line := lines[0]
	if line["msg"] != "telemetry internal" || line["level"] != levelWarn || line["service"] != testService {
		t.Errorf("line = %v, want a WARN \"telemetry internal\" line with the service field", line)
	}

	if detail, _ := line["detail"].(string); !strings.Contains(detail, "parse endpoint url") {
		t.Errorf("detail = %q, want the SDK's message", detail)
	}
}

//nolint:paralleltest // Captures the process-wide default logger.
func TestInternalLogSinkKeepsWarningsAndDropsChatter(t *testing.T) {
	buffer := captureLogs(t)

	newInternalLogger().V(4).Info("info chatter")
	newInternalLogger().V(8).Info("debug chatter")

	if buffer.Len() != 0 {
		t.Fatalf("info and debug lines were printed: %s", buffer.String())
	}

	newInternalLogger().V(1).Info("queue full", "dropped", 3)

	limited := newInternalLogger().WithName("exporter").WithValues("signal", "traces")
	for range 3 {
		limited.Error(errors.New("boom"), "export failed") //nolint:err113 // A one-off error value is the input under test.
	}

	lines := logLines(t, buffer)
	if len(lines) != 2 {
		t.Fatalf("%d log lines, want the warning and one of three errors: %s", len(lines), buffer.String())
	}

	if lines[0]["detail"] != "queue full" || lines[0]["level"] != levelWarn {
		t.Errorf("warning line = %v", lines[0])
	}

	failure := lines[1]
	if failure["level"] != levelWarn || failure["error"] != "boom" || failure["component"] != "exporter" || failure["signal"] != "traces" {
		t.Errorf("error line = %v, want WARN with error, component and signal", failure)
	}
}
