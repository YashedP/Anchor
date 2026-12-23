//nolint:paralleltest // Replaces the process-wide tracer provider.
package middleware_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// Hypothesis: a request's trace does not say who made it, an anonymous one
// claims a user, or a token, key or cookie gets onto the span.
func TestServerSpanNamesTheCaller(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	authCookies := httpcookie.NewAuthCookies(&config.Config{})
	tokens := newMiddlewareAccessTokens(t)
	accessToken := issueMiddlewareToken(t, tokens)
	rawKey := validRawAPIKeyForTest("ak000000000000000001")

	handler := middleware.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		telemetry.HTTPMiddleware(),
		middleware.RequestContext,
		middleware.APIKeyAuthMiddleware(fakeAPIKeyAuthenticator{key: &model.APIKey{ID: "key-1", UserID: "key-user"}},
			middlewareTestAPIKeyPrefix, fakeClientIPResolver{ip: "127.0.0.1"}, testAPIKeyRateLimiters(), testBearerRoutePolicy()),
		middleware.AuthMiddleware(tokens, authCookies),
	)

	for _, test := range []struct {
		name              string
		prepare           func(*http.Request)
		user, session, id any
	}{
		{"anonymous", func(*http.Request) {}, nil, nil, nil},
		{"session", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: authCookies.AccessTokenCookieName(), Value: accessToken})
		}, "user-1", "session-1", nil},
		{"API key", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+rawKey) }, "key-user", nil, "key-1"},
	} {
		spans.Reset()

		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/goals", nil)
		test.prepare(request)

		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)

		all := spans.GetSpans()
		if response.Code != http.StatusNoContent || len(all) != 1 {
			t.Fatalf("%s: status %d and %d spans", test.name, response.Code, len(all))
		}

		attributes := map[string]any{}
		for _, kv := range all[0].Attributes {
			attributes[string(kv.Key)] = kv.Value.AsInterface()
		}

		if attributes["user.id"] != test.user || attributes["session.id"] != test.session || attributes["api_key.id"] != test.id {
			t.Errorf("%s: %v", test.name, attributes)
		}

		if attributes["request.id"] != response.Header().Get("X-Request-ID") {
			t.Errorf("%s: request.id = %v, want the response's", test.name, attributes["suzu.request.id"])
		}

		if text := fmt.Sprintf("%v %v %v", all[0].Attributes, all[0].Events, all[0].Status); strings.Contains(text, accessToken) || strings.Contains(text, rawKey) {
			t.Errorf("%s: the span holds a credential", test.name)
		}
	}
}
