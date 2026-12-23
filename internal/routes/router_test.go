package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/routes"
)

func TestRouterTracksKnownAndAPIKeyCapableRoutes(t *testing.T) {
	t.Parallel()

	router := routes.NewRouter()
	router.Handle("GET /v1/session", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	router.HandleFunc("POST /v1/auth/password", func(http.ResponseWriter, *http.Request) {})
	router.HandleAPI("GET /v1/account", func(http.ResponseWriter, *http.Request) error {
		return nil
	})
	router.HandleBearer("GET /v1/automations/{id}", model.APIActionAccountRead, func(http.ResponseWriter, *http.Request) error {
		return nil
	})

	tests := []struct {
		name          string
		method        string
		path          string
		wantExists    bool
		wantAllowsAPI bool
	}{
		{name: "known handle", method: http.MethodGet, path: "/v1/session", wantExists: true},
		{name: "known handle func", method: http.MethodPost, path: "/v1/auth/password", wantExists: true},
		{name: "known api", method: http.MethodGet, path: "/v1/account", wantExists: true},
		{name: "api key route", method: http.MethodGet, path: "/v1/automations/automation-1", wantExists: true, wantAllowsAPI: true},
		{name: "wrong method", method: http.MethodPost, path: "/v1/session"},
		{name: "lookalike path", method: http.MethodGet, path: "/v1/automations/automation-1/extra"},
		{name: "unknown", method: http.MethodGet, path: "/v1/missing"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := router.Exists(tt.method, tt.path); got != tt.wantExists {
				t.Fatalf("Exists(%q, %q) = %v, want %v", tt.method, tt.path, got, tt.wantExists)
			}

			if got := router.AllowsBearer(tt.method, tt.path); got != tt.wantAllowsAPI {
				t.Fatalf("AllowsBearer(%q, %q) = %v, want %v", tt.method, tt.path, got, tt.wantAllowsAPI)
			}
		})
	}
}

func TestRouterHandleAPIAppliesWrappers(t *testing.T) {
	t.Parallel()

	router := routes.NewRouter()
	handlerCalled := false
	wrapperCalled := false
	wrapper := func(next api.HandlerFunc) api.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) error {
			wrapperCalled = true

			return next(w, r)
		}
	}
	router.HandleAPI("GET /v1/session", func(w http.ResponseWriter, _ *http.Request) error {
		handlerCalled = true

		w.WriteHeader(http.StatusNoContent)

		return nil
	}, wrapper)

	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)

	router.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if !wrapperCalled || !handlerCalled {
		t.Fatalf("wrapper called = %t handler called = %t, want both true", wrapperCalled, handlerCalled)
	}

	if router.AllowsBearer(http.MethodGet, "/v1/session") {
		t.Fatal("HandleAPI route is API-key-capable")
	}
}

// Hypothesis: one way to register a route leaves it out of the list telemetry
// finds secret path parameters with.
func TestRouterListsEveryPattern(t *testing.T) {
	t.Parallel()

	router := routes.NewRouter()
	apiHandler := func(http.ResponseWriter, *http.Request) error { return nil }

	router.Handle("GET /handle", http.NotFoundHandler())
	router.HandleFunc("GET /func", http.NotFound)
	router.HandleAPI("GET /api/{id}", apiHandler)
	router.HandleBearer("GET /bearer/{id}", model.APIActionAnchorRead, apiHandler)
	router.HandleFallback("/{path...}", http.NotFound)

	want := []string{"GET /handle", "GET /func", "GET /api/{id}", "GET /bearer/{id}", "/{path...}"}
	if got := router.Patterns(); !slices.Equal(got, want) {
		t.Errorf("Patterns() = %v, want %v", got, want)
	}
}

func TestRouterFallbackDoesNotMakeUnknownPathsKnown(t *testing.T) {
	t.Parallel()

	router := routes.NewRouter()
	router.HandleFallback("/{path...}", http.NotFound)

	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/missing", nil)

	router.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("fallback status = %d, want %d", response.Code, http.StatusNotFound)
	}

	if router.Exists(http.MethodGet, "/v1/missing") {
		t.Fatal("fallback route made unknown path known")
	}

	if router.AllowsBearer(http.MethodGet, "/v1/missing") {
		t.Fatal("fallback route made unknown path API-key-capable")
	}
}

func TestRouterFallbackReturnsMethodNotAllowedForKnownPath(t *testing.T) {
	t.Parallel()

	router := routes.NewRouter()
	router.HandleAPI("POST /v1/anchor-settings/pushover-test", func(http.ResponseWriter, *http.Request) error {
		t.Fatal("wrong-method request invoked portal handler")

		return nil
	})
	router.HandleFallback("/{path...}", http.NotFound)

	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/anchor-settings/pushover-test", nil)
	router.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}

	if got := response.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("Allow = %q, want POST", got)
	}
}

func TestRouterHandleBearerRequiresAccessBeforeRouteWrappers(t *testing.T) {
	t.Parallel()

	router := routes.NewRouter()
	handlerCalled := false
	rejectingWrapper := func(api.HandlerFunc) api.HandlerFunc {
		return func(http.ResponseWriter, *http.Request) error {
			return api.Forbidden("wrapped", "wrapper should not run before API access")
		}
	}
	router.HandleBearer(
		"GET /v1/automations",
		model.APIActionNotificationsCreate,
		func(w http.ResponseWriter, _ *http.Request) error {
			handlerCalled = true

			w.WriteHeader(http.StatusNoContent)

			return nil
		},
		rejectingWrapper,
	)

	ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Subject: "user-1",
		Kind:    model.CredentialKindAPIKey,
		Scopes:  model.APIKeyActions{model.APIActionAccountRead},
	})
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/automations", nil)
	response := httptest.NewRecorder()

	router.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}

	if !strings.Contains(response.Body.String(), `"code":"insufficient_scope"`) {
		t.Fatalf("body = %s, want insufficient_scope problem", response.Body.String())
	}

	if handlerCalled {
		t.Fatal("handler called for insufficient API-key action")
	}
}

func TestRouterHandleBearerAllowsAuthorizedAPIKeyThroughAuthWrapper(t *testing.T) {
	t.Parallel()

	router := routes.NewRouter()
	handlerCalled := false

	router.HandleBearer(
		"GET /v1/automations",
		model.APIActionNotificationsCreate,
		func(w http.ResponseWriter, _ *http.Request) error {
			handlerCalled = true

			w.WriteHeader(http.StatusNoContent)

			return nil
		},
		middleware.RequireAPIAuth,
	)

	ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Subject: "user-1",
		Kind:    model.CredentialKindAPIKey,
		Scopes:  model.APIKeyActions{model.APIActionNotificationsCreate},
	})
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/automations", nil)
	response := httptest.NewRecorder()

	router.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if !handlerCalled {
		t.Fatal("handler was not called")
	}
}

func TestRouterHandleBearerRequiresBrowserAuthWithoutOnboardingGate(t *testing.T) {
	t.Parallel()

	router := routes.NewRouter()
	handlerCalled := false

	router.HandleBearer(
		"GET /v1/automations",
		model.APIActionNotificationsCreate,
		func(w http.ResponseWriter, _ *http.Request) error {
			handlerCalled = true

			w.WriteHeader(http.StatusNoContent)

			return nil
		},
		middleware.RequireAPIAuth,
	)

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/automations", nil)
	response := httptest.NewRecorder()

	router.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}

	if !strings.Contains(response.Body.String(), `"code":"unauthorized"`) {
		t.Fatalf("body = %s, want unauthorized problem", response.Body.String())
	}

	if handlerCalled {
		t.Fatal("handler called for missing browser auth")
	}
}
