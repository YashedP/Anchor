//nolint:paralleltest // Two tests replace the process-wide logger and meter.
package middleware_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/service"
)

const (
	decisionTestKeyID = "ak000000000000000001"
	// limiterName is the sign-in limiter's, as lines, spans and metrics have it.
	limiterName = "password"
)

// authenticateWith sends a bearer value past an authenticator that answers err.
func authenticateWith(bearer string, err error) (*httptest.ResponseRecorder, decision.Notes) {
	ctx, recorded := decisiontest.Record(context.Background())
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/me", nil)
	request.Header.Set("Authorization", "Bearer "+bearer)

	response := httptest.NewRecorder()
	middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{err: err}, middlewareTestAPIKeyPrefix, fakeClientIPResolver{ip: middlewareTestDeniedIP}, testAPIKeyRateLimiters(), testBearerRoutePolicy(),
	)(http.NotFoundHandler()).ServeHTTP(response, request)

	return response, recorded.Notes()
}

// Hypothesis: a refused API key's reason is wrong, holds the key, or shows in the
// answer: its body, status or headers.
func TestAPIKeyRefusalIsRecordedAndNeverAnswered(t *testing.T) {
	raw := validRawAPIKeyForTest(decisionTestKeyID)

	var first *httptest.ResponseRecorder

	lines := logtest.Capture(t)

	for reason, err := range map[string]error{
		"api_key_not_recognised":      service.ErrAPIKeyInvalid,
		"api_key_malformed":           service.ErrAPIKeyMalformed,
		"api_key_revoked":             service.ErrAPIKeyRevoked,
		"api_key_expired":             service.ErrAPIKeyExpired,
		"api_key_suspended":           service.ErrAPIKeySuspended,
		"api_key_not_yet_valid":       service.ErrAPIKeyNotYetValid,
		"api_key_address_not_allowed": service.ErrAPIKeyIPNotAllowed,
	} {
		response, notes := authenticateWith(raw, err)
		decisiontest.Want(t, notes, "credential_rejected "+reason+" key_id="+decisionTestKeyID)

		if first == nil {
			first = response
		}

		if response.Code != http.StatusUnauthorized || response.Body.String() != first.Body.String() ||
			!maps.EqualFunc(response.Header(), first.Header(), func(a, b []string) bool { return strings.Join(a, "\n") == strings.Join(b, "\n") }) {
			t.Errorf("%s is answered %d %v %s, unlike the others", reason, response.Code, response.Header(), response.Body)
		}
	}

	_, notes := authenticateWith("two words", nil)
	decisiontest.Want(t, notes, "credential_rejected bearer_malformed")

	_, notes = authenticateWith("not-a-key", nil)
	decisiontest.Want(t, notes, "credential_rejected api_key_malformed")

	if strings.Contains(lines.String(), raw) {
		t.Error("a line holds the key")
	}
}

var errVerifier = errors.New("text with a token in it")

type refusingVerifier struct{ err error }

func (v refusingVerifier) Verify(string) (authtoken.Claims, error) { return authtoken.Claims{}, v.err }

// Hypothesis: an access token's refusal is not told apart, or a kind of it is
// missed.
func TestAccessTokenRefusalIsRecorded(t *testing.T) {
	cookies := httpcookie.NewAuthCookies(&config.Config{})

	for reason, err := range map[string]error{
		"access_token_expired":     authtoken.ErrTokenExpired,
		"access_token_unknown_key": authtoken.ErrUnknownKey,
		"access_token_invalid":     errVerifier,
	} {
		ctx, recorded := decisiontest.Record(context.Background())
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/session", nil)
		request.AddCookie(&http.Cookie{Name: cookies.AccessTokenCookieName(), Value: "marker"})

		response := httptest.NewRecorder()
		middleware.AuthMiddleware(refusingVerifier{err}, cookies)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(response, request)

		notes := recorded.Notes()
		decisiontest.Want(t, notes, "credential_rejected "+reason)

		if len(notes[0].Facts) != 0 || len(response.Header()) != 0 {
			t.Errorf("%s has facts %v and headers %v, want none", reason, notes[0].Facts, response.Header())
		}
	}
}

// Hypothesis: a refusal by a limiter is not counted, or counted without the
// limiter's name.
func TestRateLimitRefusalIsCounted(t *testing.T) {
	reader := sdkmetric.NewManualReader()

	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(metricnoop.NewMeterProvider()) })

	limited := api.Handle(middleware.NewAuthRateLimiter(fakeClientIPResolver{ip: middlewareTestDeniedIP}).LimitPasswordLogin(
		func(http.ResponseWriter, *http.Request) error {
			return api.Error(http.StatusUnauthorized, "invalid_credentials", "", "")
		}))

	const tries, allowed = 7, 5

	refused := make(decision.Notes, 0, tries-allowed)

	for range tries {
		ctx, recorded := decisiontest.Record(context.Background())
		limited.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/auth/password", strings.NewReader(`{"email":"a@example.com"}`)))

		refused = append(refused, recorded.Notes()...)
	}

	decisiontest.Want(t, refused, "blocked rate_limited limiter="+limiterName, "blocked rate_limited limiter="+limiterName)

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}

	for _, found := range collected.ScopeMetrics[0].Metrics {
		if sum, ok := found.Data.(metricdata.Sum[int64]); ok && found.Name == "rate_limit.refused" {
			limiter, _ := sum.DataPoints[0].Attributes.Value("limiter")
			if sum.DataPoints[0].Value != 2 || limiter.AsString() != limiterName {
				t.Errorf("counted %d for %q", sum.DataPoints[0].Value, limiter.AsString())
			}

			return
		}
	}

	t.Error("rate_limit.refused was not counted")
}

// Hypothesis: a failure that is answered 401 because the session is gone loses
// what failed.
func TestReclassifiedFailureIsRecorded(t *testing.T) {
	ctx, recorded := decisiontest.Record(sessionAuthContext())
	guard := middleware.EndedSessionGuard(&currentSessionStub{err: identity.ErrSessionNotActive}, httpcookie.NewAuthCookies(&config.Config{}))

	err := guard(func(http.ResponseWriter, *http.Request) error { return context.DeadlineExceeded })(
		httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/goals", nil))
	if err == nil {
		t.Error("no answer")
	}

	decisiontest.Want(t, recorded.Notes(), "answer_reclassified failed_after_session_ended error_kind=timeout")
}
