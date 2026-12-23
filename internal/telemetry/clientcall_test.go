//nolint:testpackage,paralleltest // Same-package tests swap in-memory exporters; the transports use the process-wide providers.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
)

// Hypothesis: a call whose address is secret leaves the address, or an error
// that quotes it, on its span, or tells the other side about our trace.
func TestClientCallHoldsNothingOfTheRequest(t *testing.T) {
	sdk := installInMemory(t)
	useAllPropagators(t)

	var sent http.Header

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Clone()

		w.WriteHeader(http.StatusTeapot)
	}))
	defer server.Close()

	ctx, root := Tracer().Start(t.Context(), "root")

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/receipts/"+secretMarker+"?token="+secretMarker, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext() error = %v", err)
	}

	answered := StartClientCall(ctx, "pushover.receipt", http.MethodGet, "API.pushover.net")
	response, err := server.Client().Do(request)
	answered.End(StatusCode(response), err)
	answered.End(0, errPanicValue) // Only the first End counts.

	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}

	_ = response.Body.Close()

	failed := StartClientCall(ctx, "pushover.receipt", http.MethodGet, "api.pushover.net")
	failed.End(StatusCode(nil), &url.Error{Op: "Get", URL: "https://api.pushover.net/" + secretMarker, Err: context.DeadlineExceeded})

	mistaken := StartClientCall(ctx, "https://api.example.com/"+secretMarker, "BREW "+secretMarker, "user:"+secretMarker+"@example.com/x")
	mistaken.End(0, nil)

	root.End()

	spans := sdk.endedSpans(t)
	checkMarkerNowhere(t, spans, fmt.Sprint(sent["Traceparent"], sent["Baggage"]))

	if sent.Get("Traceparent") != "" {
		t.Errorf("traceparent = %q was sent", sent.Get("Traceparent"))
	}

	for index, want := range []map[string]string{
		{"client.operation": "pushover.receipt", "http.request.method": "GET", "server.address": "api.pushover.net", "http.response.status_code": "418", "error.type": "418"},
		{"client.operation": "pushover.receipt", "error.type": "timeout"},
		{"client.operation": "invalid", "http.request.method": "_OTHER", "server.address": "invalid"},
	} {
		span := spans[index]
		if span.SpanKind != trace.SpanKindClient || span.Name != want["client.operation"] {
			t.Errorf("span %d is %q, %v", index, span.Name, span.SpanKind)
		}

		for key, value := range want {
			if got, _ := spanAttribute(span, key); got != value {
				t.Errorf("span %d: %s = %q, want %q", index, key, got, value)
			}
		}
	}

	if spans[1].Status.Code != codes.Error || spans[1].Status.Description != "" || spans[2].Status.Code == codes.Error {
		t.Errorf("statuses = %v and %v", spans[1].Status, spans[2].Status)
	}
}

var errRefused = errors.New("refused")

// Hypothesis: outside calls have no limit in one trace, or the limit drops the
// failed call that explains it, breaks a request, or cuts the trace off from our
// own service.
//
//nolint:gocognit // One sequence of calls, checked together.
func TestClientSpanBudget(t *testing.T) {
	bothTransports(t, func(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper) {
		t.Helper()

		sdk := installInMemory(t)
		useAllPropagators(t)

		var headers []string

		client := &http.Client{Transport: wrap(roundTripFunc(func(request *http.Request) (*http.Response, error) {
			headers = append(headers, request.Header.Get("Traceparent"))

			if request.URL.Path == "/fails" {
				return nil, errRefused
			}

			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: request}, nil
		}))}

		ctx, root := Tracer().Start(t.Context(), "root")
		ctx, budget := WithClientSpanBudget(ctx, 4, 1)

		for range 6 {
			get(ctx, t, client, "http://service.internal/works")
		}

		for range 2 {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://service.internal/fails", nil)
			if err != nil {
				t.Fatalf("NewRequestWithContext() error = %v", err)
			}

			if response, err := client.Do(request); !errors.Is(err, errRefused) {
				if response != nil {
					_ = response.Body.Close()
				}

				t.Errorf("Do() error = %v, want the transport's own", err)
			}
		}

		root.End()

		spans := sdk.endedSpans(t)
		if len(spans) != 5 {
			t.Fatalf("exported %v, want 3 calls, the failed one from the reserve and the root", spanNames(spans))
		}

		late := spans[3]
		if path, _ := spanAttribute(late, "url.path"); path != "/fails" || late.Status.Code != codes.Error || late.SpanKind != trace.SpanKindClient {
			t.Errorf("the reserve went to %q, %v, %v", path, late.Status, late.SpanKind)
		}

		if late.Parent.SpanID() != root.SpanContext().SpanID() || late.EndTime.Before(late.StartTime) {
			t.Errorf("the late span's parent is %v, times %v to %v", late.Parent.SpanID(), late.StartTime, late.EndTime)
		}

		// 6 + 2 calls, 4 spans.
		if refused := budget.Refused(); refused != 4 {
			t.Errorf("Refused() = %d, want 4", refused)
		}

		if len(headers) != 8 {
			t.Fatalf("sent %d requests, want 8", len(headers))
		}

		// Past the budget our own service still gets the trace, others never do.
		if last := headers[7]; headers[0] == "" != (last == "") || last != "" && !strings.Contains(last, root.SpanContext().TraceID().String()) {
			t.Errorf("traceparent past the budget = %q", last)
		}
	})
}

// Hypothesis: a slow call past the budget is dropped like a quick one.
func TestSlowCallUsesTheReserve(t *testing.T) {
	sdk := installInMemory(t)

	ctx, root := Tracer().Start(t.Context(), "root")
	ctx, _ = WithClientSpanBudget(ctx, 1, 1)

	_, span := StartClientSpan(ctx, "slow")

	late, ok := span.(*lateSpan)
	if !ok {
		t.Fatalf("span is %T, want one kept back", span)
	}

	late.started = late.started.Add(-SlowClientCall)

	span.End()
	root.End()

	spans := sdk.endedSpans(t)
	if len(spans) != 2 || spans[0].Name != "slow" || spans[0].EndTime.Sub(spans[0].StartTime) < SlowClientCall {
		t.Errorf("exported %v", spanNames(spans))
	}
}

// Hypothesis: a job's outside calls are not counted on its root, or a job a
// request starts lives on what is left of the request's budgets.
func TestJobClientSpanBudget(t *testing.T) {
	sdk := installInMemory(t)
	database := openTestDB(t)

	handler := HTTPMiddleware(WithRequestSpanBudgets(0, 0, 0))(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		call := func(ctx context.Context) {
			StartClientCall(ctx, "test.call", http.MethodGet, "example.com").End(0, nil)
		}

		_ = RunJob(r.Context(), "capped", func(ctx context.Context, job *Job) error {
			for range 5 {
				call(ctx)
			}

			if refused := job.ClientSpanBudget().Refused(); refused != 3 {
				t.Errorf("Refused() = %d, want 3", refused)
			}

			return nil
		}, WithJobClientSpanBudget(2, 0))

		_ = RunJob(r.Context(), "free", func(ctx context.Context, _ *Job) error {
			call(ctx)
			runQueries(ctx, t, database, 1)

			return nil
		})
	}))

	serve(handler, http.MethodGet, "/", nil)

	counts := map[string]int{}

	for _, span := range sdk.endedSpans(t) {
		counts[span.Name]++

		if refused, _ := spanAttribute(span, "client.spans_refused"); span.Name == "capped" && refused != "3" {
			t.Errorf("client.spans_refused = %q, want 3", refused)
		}
	}

	if counts["test.call"] != 3 {
		t.Errorf("spans = %v, want 2 calls of the capped job and 1 of the free one", counts)
	}
}

// Hypothesis: a pause taken on purpose looks like a slow server, a quick one
// doubles the trace, or an app's own text becomes a metric label.
func TestWaitsAreNamed(t *testing.T) {
	sdk := installInMemory(t)

	ctx, root := Tracer().Start(t.Context(), "root")

	pause := func(length time.Duration, err error) func(context.Context) error {
		return func(context.Context) error {
			time.Sleep(length)

			return err
		}
	}

	if err := Wait(ctx, "retry", pause(minWaitSpan, nil)); err != nil {
		t.Errorf("Wait() error = %v", err)
	}

	if err := Wait(ctx, "backoff", pause(minWaitSpan, context.Canceled)); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait() error = %v, want the pause's own", err)
	}

	_ = Wait(ctx, "short", pause(0, nil))
	_ = Wait(ctx, WaitReason("user "+secretMarker), pause(0, nil))
	_ = Wait(t.Context(), "untraced", pause(minWaitSpan, nil))

	root.End()

	spans := sdk.endedSpans(t)
	if names := spanNames(spans); len(names) != 3 || spans[0].Name != "wait retry" || spans[1].Name != "wait backoff" {
		t.Fatalf("spans = %v", names)
	}

	if spans[0].EndTime.Sub(spans[0].StartTime) < minWaitSpan {
		t.Errorf("the wait's span is %s long", spans[0].EndTime.Sub(spans[0].StartTime))
	}

	if cut, _ := spanAttribute(spans[1], "wait.interrupted"); cut != "true" {
		t.Errorf("wait.interrupted = %q", cut)
	}

	sum, ok := sdk.metric(t, "wait").(metricdata.Sum[float64])
	if !ok {
		t.Fatal("no wait metric")
	}

	reasons := map[string]float64{}

	for _, point := range sum.DataPoints {
		reason, _ := point.Attributes.Value("reason")
		reasons[reason.AsString()] = point.Value
	}

	if len(reasons) != 5 || reasons["retry"] < minWaitSpan.Seconds() || reasons["untraced"] < minWaitSpan.Seconds() {
		t.Errorf("waited by reason = %v", reasons)
	}

	if _, found := reasons[invalidName]; !found {
		t.Errorf("reasons = %v, want the unfit one as %q", reasons, invalidName)
	}
}

// metric returns one metric's data, or nil.
func (m inMemory) metric(t *testing.T, name string) metricdata.Aggregation { //nolint:ireturn // The SDK's own interface.
	t.Helper()

	var collected metricdata.ResourceMetrics
	if err := m.reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}

	for _, scope := range collected.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name == name {
				return metric.Data
			}
		}
	}

	return nil
}

// Hypothesis: a failed run counts as a success, or an idle one does not, so the
// alert on an old success is wrong; or a run leaves no sign that it ran.
func TestJobLastRunAndSuccess(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	for name, test := range map[string]struct {
		ctx  context.Context //nolint:containedctx // A test table.
		run  func(context.Context, *Job) error
		want bool
	}{
		"ok":          {t.Context(), func(context.Context, *Job) error { return nil }, true},
		"idle":        {t.Context(), func(_ context.Context, job *Job) error { job.Idle(); return nil }, true}, //nolint:nlreturn // One line.
		"failed":      {t.Context(), func(context.Context, *Job) error { return errJobFailed }, false},
		"interrupted": {canceled, func(context.Context, *Job) error { return errJobFailed }, false},
	} {
		sdk := installInMemory(t)
		before := time.Now().Unix()

		_ = RunJob(test.ctx, testJob, test.run)

		lastRun, ran := sdk.metric(t, "job.last_run").(metricdata.Gauge[float64])
		if !ran || int64(lastRun.DataPoints[0].Value) < before {
			t.Errorf("%s: last run = %+v", name, lastRun)
		} else if job, _ := lastRun.DataPoints[0].Attributes.Value(jobKeyLabel); job.AsString() != testJob {
			t.Errorf("%s: the last run is not named: %v", name, lastRun.DataPoints[0].Attributes)
		}

		gauge, found := sdk.metric(t, "job.last_success").(metricdata.Gauge[float64])
		if found != test.want {
			t.Errorf("%s: recorded = %t, want %t", name, found, test.want)
		}

		if found && int64(gauge.DataPoints[0].Value) < before {
			t.Errorf("%s: time = %f", name, gauge.DataPoints[0].Value)
		}
	}
}
