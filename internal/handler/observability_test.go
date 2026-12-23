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
	"testing/cryptotest"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service/payment"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// resetStart is a password-reset service that takes a given time.
type resetStart struct {
	authAuthService

	work time.Duration
	err  error
}

func (s resetStart) StartPasswordReset(context.Context, string) (*identity.EmailAuthChallengeStart, error) {
	time.Sleep(s.work)

	return &identity.EmailAuthChallengeStart{ChallengeID: "challenge-1", BrowserSecret: "secret"}, s.err
}

// Hypothesis: the delay before a password-reset answer is cut, or differs with
// what the service did, so the answer's time tells whether the account exists.
// It also must not look like slow work on the trace. The clock is synctest's, so
// the times are exact and nobody waits.
func TestPasswordResetAnswerTakesTheSameTimeForEveryAccount(t *testing.T) {
	const seed = 1 // The same jitter for every outcome.

	type timing struct{ total, waited time.Duration }

	answer := func(t *testing.T, service resetStart) timing {
		t.Helper()
		cryptotest.SetGlobalRandom(t, seed)

		var measured timing

		synctest.Test(t, func(t *testing.T) {
			spans := tracetest.NewInMemoryExporter()

			otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
			defer otel.SetTracerProvider(tracenoop.NewTracerProvider())

			ctx, root := telemetry.Tracer().Start(t.Context(), "root")
			auth := &authHandler{authService: service, authCookies: httpcookie.NewAuthCookies(&config.Config{})}
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/auth/password-reset/email-challenges",
				strings.NewReader(`{"email":"a@example.com"}`))
			request.Header.Set("Content-Type", "application/json")

			response := httptest.NewRecorder()
			started := time.Now()

			api.Handle(auth.APIStartPasswordResetChallenge)(response, request)

			measured.total = time.Since(started)

			root.End()

			if response.Code != http.StatusAccepted {
				t.Errorf("status = %d, want 202", response.Code)
			}

			ended := spans.GetSpans()
			if len(ended) != 2 || ended[0].Name != "wait constant_time_answer" {
				t.Fatalf("spans = %v, want the wait and the root", ended)
			}

			measured.waited = ended[0].EndTime.Sub(ended[0].StartTime)
		})

		return measured
	}

	logtest.Capture(t) // The failed delivery logs a warning.

	unknown := answer(t, resetStart{})
	if unknown.total < forgotPasswordMinDelay || unknown.total > forgotPasswordMinDelay+forgotPasswordMaxJitter || unknown.waited != unknown.total {
		t.Errorf("answered after %v with a wait of %v, want %v and at most %v more, all of it waited",
			unknown.total, unknown.waited, forgotPasswordMinDelay, forgotPasswordMaxJitter)
	}

	// As fast as for an unknown account: nothing at all may differ.
	if known := answer(t, resetStart{}); known != unknown {
		t.Errorf("existing account: %+v, unknown account: %+v", known, unknown)
	}

	// Sending the code takes time only for an account that exists. The wait
	// makes up for it.
	const sending = 300 * time.Millisecond

	for name, err := range map[string]error{"sent": nil, "delivery failed": identity.ErrForgotPasswordDelivery} {
		if known := answer(t, resetStart{work: sending, err: err}); known.total != unknown.total || known.waited != unknown.waited-sending {
			t.Errorf("existing account, %s: %+v, unknown account: %+v", name, known, unknown)
		}
	}
}

// refusedPayment answers every webhook with one error.
type refusedPayment struct {
	billingPaymentService

	err error
}

func (p refusedPayment) HandleWebhook(context.Context, string, []byte, http.Header) error {
	return p.err
}

// Hypothesis: a refused payment webhook does not say why on its request line, or
// recording it changes the answer.
func TestRefusedWebhookRecordsItsCode(t *testing.T) {
	const failed = "Failed to process webhook"

	for name, test := range map[string]struct {
		disabled bool
		err      error
		body     io.Reader
		status   int
		text     string
		code     string
	}{
		"billing off":      {true, nil, strings.NewReader("{}"), 404, "Unknown payment provider", "billing_unavailable"},
		"unknown provider": {false, payment.ErrProviderNotFound, strings.NewReader("{}"), 404, "Unknown payment provider", "unknown_payment_provider"},
		"too large":        {false, nil, strings.NewReader(strings.Repeat("a", paymentWebhookBodyLimit+1)), 413, "Webhook payload too large", "payload_too_large"},
		"unreadable":       {false, nil, brokenReader{}, 400, "Failed to read payload", "webhook_unreadable"},
		"bad signature":    {false, payment.ErrWebhookSignature, strings.NewReader("{}"), 400, failed, "invalid_webhook_signature"},
		"malformed":        {false, payment.ErrInvalidWebhook, strings.NewReader("{}"), 400, failed, "invalid_webhook"},
		"not applied":      {false, errStoreStopped, strings.NewReader("{}"), 500, failed, "webhook_failed"},
		"applied":          {false, nil, strings.NewReader("{}"), 200, `{"received":true}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			logtest.Capture(t)

			var facts telemetry.RequestFacts

			billing := NewBillingHandler(nil, nil, refusedPayment{err: test.err}, !test.disabled)
			handler := telemetry.HTTPMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				billing.Webhook(w, r)

				facts = telemetry.FactsOf(r.Context())
			}))
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/payment/stripe", test.body))

			if facts.ProblemCode != test.code {
				t.Errorf("problem code = %q, want %q", facts.ProblemCode, test.code)
			}

			if response.Code != test.status || strings.TrimSpace(response.Body.String()) != test.text {
				t.Errorf("answered %d %q, want %d %q", response.Code, response.Body, test.status, test.text)
			}

			if kind := response.Header().Get("Content-Type"); test.status != http.StatusOK && kind != "text/plain; charset=utf-8" {
				t.Errorf("Content-Type = %q", kind)
			}
		})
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
