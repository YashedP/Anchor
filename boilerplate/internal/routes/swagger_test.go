//nolint:testpackage // Tests exercise unexported Swagger route registration helpers.
package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSwaggerRoutesRedirectDocsToAPIDocs(t *testing.T) {
	t.Parallel()

	router := NewRouter()
	registerSwaggerRoutesWithPaths(router, true, writeSwaggerSpec(t, "api"), writeSwaggerSpec(t, "session"))

	for _, path := range []string{"/docs", "/docs/"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			response := httptest.NewRecorder()
			request := newSwaggerRequest(path)

			router.Handler().ServeHTTP(response, request)

			if response.Code != http.StatusMovedPermanently {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusMovedPermanently)
			}

			if location := response.Header().Get("Location"); location != "/docs/api/" {
				t.Fatalf("Location = %q, want %q", location, "/docs/api/")
			}
		})
	}
}

func TestSwaggerRoutesServeAPISurfaceInProductionAndDevelopment(t *testing.T) {
	t.Parallel()

	for _, isProduction := range []bool{true, false} {
		t.Run(productionLabel(isProduction), func(t *testing.T) {
			t.Parallel()

			router := NewRouter()
			registerSwaggerRoutesWithPaths(router, isProduction, writeSwaggerSpec(t, "api"), writeSwaggerSpec(t, "session"))

			ui := httptest.NewRecorder()
			router.Handler().ServeHTTP(ui, newSwaggerRequest("/docs/api/"))

			if ui.Code != http.StatusOK {
				t.Fatalf("api UI status = %d, want %d", ui.Code, http.StatusOK)
			}

			if !strings.Contains(ui.Body.String(), "/docs/api/swagger-initializer.js") {
				t.Fatalf("api UI does not reference api initializer: %s", ui.Body.String())
			}

			initializer := httptest.NewRecorder()
			router.Handler().ServeHTTP(initializer, newSwaggerRequest("/docs/api/swagger-initializer.js"))

			if initializer.Code != http.StatusOK {
				t.Fatalf("api initializer status = %d, want %d", initializer.Code, http.StatusOK)
			}

			if !strings.Contains(initializer.Body.String(), `url: "/docs/api/doc.json"`) {
				t.Fatalf("api initializer body = %q, want api doc URL", initializer.Body.String())
			}

			spec := httptest.NewRecorder()
			router.Handler().ServeHTTP(spec, newSwaggerRequest("/docs/api/doc.json"))

			if spec.Code != http.StatusOK {
				t.Fatalf("api spec status = %d, want %d", spec.Code, http.StatusOK)
			}

			if !strings.Contains(spec.Body.String(), `"title":"api"`) {
				t.Fatalf("api spec body = %q, want api spec", spec.Body.String())
			}
		})
	}
}

func TestSwaggerRoutesServeSessionSurfaceOnlyInDevelopment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		isProduction bool
		wantStatus   int
	}{
		{name: "production", isProduction: true, wantStatus: http.StatusNotFound},
		{name: "development", isProduction: false, wantStatus: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			router := NewRouter()
			registerSwaggerRoutesWithPaths(router, tt.isProduction, writeSwaggerSpec(t, "api"), writeSwaggerSpec(t, "session"))

			ui := httptest.NewRecorder()
			router.Handler().ServeHTTP(ui, newSwaggerRequest("/docs/session/"))

			if ui.Code != tt.wantStatus {
				t.Fatalf("session UI status = %d, want %d", ui.Code, tt.wantStatus)
			}

			spec := httptest.NewRecorder()
			router.Handler().ServeHTTP(spec, newSwaggerRequest("/docs/session/doc.json"))

			if spec.Code != tt.wantStatus {
				t.Fatalf("session spec status = %d, want %d", spec.Code, tt.wantStatus)
			}

			if tt.wantStatus == http.StatusOK && !strings.Contains(spec.Body.String(), `"title":"session"`) {
				t.Fatalf("session spec body = %q, want session spec", spec.Body.String())
			}
		})
	}
}

func TestSessionOpenAPIDocumentsLoginAttemptCompletionRateLimit(t *testing.T) {
	t.Parallel()

	spec, err := os.ReadFile(filepath.Join("..", "..", "docs", "session_swagger.json"))
	if err != nil {
		t.Fatalf("read session OpenAPI: %v", err)
	}

	var document struct {
		Paths map[string]map[string]struct {
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(spec, &document); err != nil {
		t.Fatalf("decode session OpenAPI: %v", err)
	}

	operation, ok := document.Paths["/api/v1/auth/login-attempts/{id}/complete"]["post"]
	if !ok {
		t.Fatal("missing POST /api/v1/auth/login-attempts/{id}/complete from session OpenAPI")
	}

	if _, ok := operation.Responses["429"]; !ok {
		t.Fatal("login-attempt completion responses missing 429")
	}
}

func writeSwaggerSpec(t *testing.T, title string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), title+".json")
	if err := os.WriteFile(path, []byte(`{"title":"`+title+`"}`), 0o600); err != nil {
		t.Fatalf("write spec: %v", err)
	}

	return path
}

func newSwaggerRequest(path string) *http.Request {
	return httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
}

func productionLabel(isProduction bool) string {
	if isProduction {
		return "production"
	}

	return "development"
}
