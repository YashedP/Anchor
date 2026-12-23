//nolint:paralleltest // Same-package tests reach the exporters' transport; some replace the process-wide providers or set the environment.
package telemetry

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// collector takes exports, and loses the connection of the first ones it is told
// to, once it has read them.
type collector struct {
	*httptest.Server

	mu          sync.Mutex
	losing      map[string]int
	bodies      map[string][]string
	connections int
}

func startCollector(t *testing.T, losing map[string]int) *collector {
	t.Helper()

	c := &collector{losing: losing, bodies: map[string][]string{}}
	c.Server = httptest.NewUnstartedServer(http.HandlerFunc(c.take))
	c.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			c.mu.Lock()
			c.connections++
			c.mu.Unlock()
		}
	}
	c.Start()
	t.Cleanup(c.Close)

	return c
}

func (c *collector) take(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.losing[r.URL.Path] > 0 {
		c.losing[r.URL.Path]--

		if connection, _, err := http.NewResponseController(w).Hijack(); err == nil {
			if tcp, ok := connection.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0) // A reset, not an orderly end.
			}

			_ = connection.Close()
		}

		return
	}

	c.bodies[r.URL.Path] = append(c.bodies[r.URL.Path], string(body))
}

func (c *collector) received(path string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.bodies[path]
}

// Hypothesis: a command that ends at once loses its only sample when the collector
// drops the connection, an idle run is not exported or has no name there, or the
// final flush gives up on the metrics because of the spans.
func TestShortCommandDeliversItsOnlySample(t *testing.T) {
	const once = 1

	c := startCollector(t, map[string]int{tracesPath: once, metricsPath: once})
	lines := captureAllLines(t)

	flush := Setup(t.Context(), Config{ServiceName: testService, Environment: testEnv, Endpoint: c.URL})
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})

	for _, idle := range []bool{true, false} {
		if err := RunJob(t.Context(), testJob, func(_ context.Context, job *Job) error {
			if idle {
				job.Idle()
			}

			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	flush()

	metrics := c.received(metricsPath)
	if len(metrics) != 1 {
		t.Fatalf("the collector got %d metric exports, want 1; logged %s", len(metrics), lines)
	}

	// Names and values are plain text in the export.
	for _, want := range []string{jobRunsMetric, jobRunMetric, jobSuccessMetric, jobKeyLabel, testJob, jobOutcomeIdle, jobOutcomeOK} {
		if !strings.Contains(metrics[0], want) {
			t.Errorf("the export does not have %q", want)
		}
	}

	if traces := c.received(tracesPath); len(traces) != 1 || !strings.Contains(traces[0], testJob) {
		t.Errorf("the collector got %d trace exports", len(traces))
	}

	if lines.Len() != 0 {
		t.Errorf("a lost connection that was made good is logged: %s", lines)
	}
}

// Hypothesis: the second try goes on for ever, happens without a lost connection,
// or takes a connection that was kept.
func TestLostExportIsSentOnceMore(t *testing.T) {
	post := func(t *testing.T, client *http.Client, address string) error {
		t.Helper()

		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, address+metricsPath, strings.NewReader("export"))
		if err != nil {
			t.Fatal(err)
		}

		response, err := client.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}

		return err //nolint:wrapcheck // Looked at by the test.
	}

	for name, test := range map[string]struct {
		losing, connections int
		delivered           bool
	}{
		"kept":       {0, 1, true},
		"lost once":  {1, 2, true},
		"lost twice": {2, 2, false},
	} {
		c := startCollector(t, map[string]int{metricsPath: test.losing})

		err := post(t, exportClient("METRICS"), c.URL)
		if (err == nil) != test.delivered || len(c.received(metricsPath)) == 1 != test.delivered || c.connections != test.connections {
			t.Errorf("%s: error %v after %d connections, received %q", name, err, c.connections, c.received(metricsPath))
		}
	}

	// A connection that was idle for longer than the limit is not used again.
	c := startCollector(t, nil)
	client := &http.Client{Transport: newExportTransport(20 * time.Millisecond)}

	for range 2 {
		if err := post(t, client, c.URL); err != nil {
			t.Error(err)
		}

		time.Sleep(200 * time.Millisecond)
	}

	if c.connections != 2 {
		t.Errorf("%d connections for two exports with a long pause, want 2", c.connections)
	}

	if collectorKeeps := time.Minute; exportIdleTimeout >= collectorKeeps {
		t.Errorf("a connection is kept for %s, and the collector closes it after %s", exportIdleTimeout, collectorKeeps)
	}

	if connectionLost(errors.New("connect: connection refused")) { //nolint:err113 // The input under test.
		t.Error("a collector that is not there is asked again at once")
	}

	if !connectionLost(errors.New(serverClosedIdle)) { //nolint:err113 // As net/http gives it.
		t.Error("a connection the collector had closed is not taken for a lost one")
	}
}

// Hypothesis: an app that set the exporters' own variables loses them.
func TestExportClientHonoursTheEnvironment(t *testing.T) {
	if client := exportClient("TRACES"); client == nil || client.Timeout != exportTimeout {
		t.Errorf("client = %+v", client)
	}

	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "3000")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_TIMEOUT", "2000")

	if traces, metrics := exportClient("TRACES"), exportClient("METRICS"); traces.Timeout != 3*time.Second || metrics.Timeout != 2*time.Second {
		t.Errorf("timeouts = %s and %s", traces.Timeout, metrics.Timeout)
	}

	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", "/ca.pem")

	if exportClient("TRACES") != nil || exportClient("METRICS") == nil {
		t.Error("the certificate is ignored, or takes the other signal's client")
	}
}
