//nolint:testpackage,paralleltest // Reaches the private delay; replaces the process-wide tracer provider and logger.
package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// Hypothesis: the delay before a password-reset answer looks like slow work.
func TestPasswordResetDelayIsAWaitSpan(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	ctx, root := telemetry.Tracer().Start(t.Context(), "root")
	paceForgotPasswordResponse(ctx, time.Now().Add(100*time.Millisecond-forgotPasswordMinDelay))
	root.End()

	if ended := spans.GetSpans(); len(ended) != 2 || ended[0].Name != "wait constant_time_answer" {
		t.Errorf("spans = %v", ended)
	}
}

var errStoreStopped = errors.New("store stopped sending")

// brokenWriter fails like a connection the client closed.
type brokenWriter struct{ *httptest.ResponseRecorder }

func (brokenWriter) Write([]byte) (int, error) {
	return 0, os.NewSyscallError("write", syscall.EPIPE) //nolint:wrapcheck // As net/http returns it.
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errStoreStopped }

type oneAvatar struct {
	accountFileService

	body io.Reader
}

func (oneAvatar) Avatar(context.Context, string, string, string) (*model.File, error) {
	return &model.File{}, nil
}

func (a oneAvatar) Open(context.Context, *model.File) (*storage.Object, error) {
	return &storage.Object{Body: io.NopCloser(a.body), ContentLength: -1}, nil
}

// Hypothesis: a person who leaves the page while an avatar loads raises an
// error, or a store that stops sending does not.
func TestAvatarTellsALeavingClientFromAFault(t *testing.T) {
	for name, test := range map[string]struct {
		writer  http.ResponseWriter
		body    io.Reader
		message string
		level   string
	}{
		"client left":   {brokenWriter{httptest.NewRecorder()}, strings.NewReader("avatar"), "api request cancelled by the client", "INFO"},
		"store stopped": {httptest.NewRecorder(), brokenReader{}, "unhandled api error", "ERROR"},
	} {
		t.Run(name, func(t *testing.T) {
			lines := logtest.Capture(t)
			account := NewAccountHandler(nil, nil, oneAvatar{body: test.body}, nil)

			api.Handle(account.APIAvatar)(test.writer, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/account/avatar", nil))

			lines.Expect(test.message, map[string]any{"level": test.level})
		})
	}
}
