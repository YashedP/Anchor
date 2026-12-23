//nolint:testpackage,paralleltest // Replaces the private client and the process-wide tracer provider.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// Hypothesis: a storage call leaves no span, hides the package's own retries, or
// puts a credential or the store's answer on it; or the store learns our trace.
func TestStorageCallsAreTraced(t *testing.T) {
	const secretKey = "marker-secret-key"

	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	failures := 1

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Traceparent") != "" {
			t.Errorf("%s sent a traceparent", r.Method)
		}

		switch {
		case strings.HasSuffix(r.URL.Path, "/missing"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>marker-answer</Message></Error>`)
		case r.Method == http.MethodDelete && failures > 0:
			failures--

			w.WriteHeader(http.StatusServiceUnavailable)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, "avatar")
		}
	}))
	defer server.Close()

	store, err := newS3Storage(t.Context(), S3Config{
		Region: "us-east-1", Bucket: "files", AccessKey: "access", SecretKey: secretKey, Endpoint: server.URL, ForcePathStyle: true,
	})
	if err != nil {
		t.Fatalf("newS3Storage() error = %v", err)
	}

	ctx, root := telemetry.Tracer().Start(t.Context(), "root")

	if err := store.PutObject(ctx, "users/1/a.jpg", strings.NewReader("avatar"), PutObjectOptions{}); err != nil {
		t.Errorf("PutObject() error = %v", err)
	}

	object, err := store.GetObject(ctx, "users/1/a.jpg")
	if err != nil {
		t.Fatalf("GetObject() error = %v", err)
	}

	_ = object.Body.Close()

	if err := store.DeleteObject(ctx, "users/1/a.jpg"); err != nil {
		t.Errorf("DeleteObject() error = %v", err)
	}

	if _, err := store.GetObject(ctx, "missing"); err == nil {
		t.Error("GetObject() of a missing object succeeded")
	}

	root.End()

	wanted := []struct {
		name string
		want map[string]string
	}{
		{"storage.put", map[string]string{"http.response.status_code": "200", "storage.key": "users/1/a.jpg", "storage.attempts": "1"}},
		{"storage.get", map[string]string{"http.response.status_code": "200", "storage.bucket": "files", "storage.bytes": "6"}},
		{"storage.delete", map[string]string{"http.response.status_code": "204", "storage.attempts": "2", "server.address": "127.0.0.1"}},
		{"storage.get", map[string]string{"http.response.status_code": "404", "error.type": "404"}},
	}

	ended := spans.GetSpans()
	if len(ended) != len(wanted)+1 {
		t.Fatalf("%d spans, want %d", len(ended), len(wanted)+1)
	}

	for index, expected := range wanted {
		span := ended[index]
		attributes := map[string]string{}

		for _, kv := range span.Attributes {
			attributes[string(kv.Key)] = kv.Value.String()
		}

		if span.Name != expected.name || (span.Status.Code == codes.Error) != (attributes["error.type"] != "") {
			t.Errorf("span %d = %s, %v", index, span.Name, span.Status)
		}

		for key, want := range expected.want {
			if attributes[key] != want {
				t.Errorf("%s %d: %s = %q, want %q", span.Name, index, key, attributes[key], want)
			}
		}

		if text := fmt.Sprint(attributes, span.Events, span.Status); strings.Contains(text, "marker") {
			t.Errorf("%s holds a secret: %s", span.Name, text)
		}
	}
}

// Hypothesis: an account with many files, or a cleanup of thousands, fills the
// trace.
func TestStorageCallsKeepToTheBudget(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	client := &fakeS3Client{}
	store := &S3Storage{client: client, bucket: "files"}

	err := telemetry.RunJob(t.Context(), "cleanup", func(ctx context.Context, _ *telemetry.Job) error {
		for range 10 {
			if err := store.DeleteObject(ctx, "key"); err != nil {
				return err
			}
		}

		client.deleteErr = errS3Delete

		return store.DeleteObject(ctx, "last")
	}, telemetry.WithJobClientSpanBudget(4, 1))
	if !errors.Is(err, errS3Delete) {
		t.Fatalf("RunJob() error = %v", err)
	}

	ended := spans.GetSpans()
	if len(ended) != 5 || ended[3].Status.Code != codes.Error {
		t.Errorf("%d spans, want 3 deletions, the failed one and the root", len(ended))
	}
}
