//nolint:testpackage,paralleltest // Reaches the private delay; replaces the process-wide tracer provider and logger.
package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/cryptotest"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/logger/logtest"
	"github.com/YashedP/Anchor/internal/telemetry"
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
