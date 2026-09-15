//nolint:testpackage // Tests exercise unexported documentation route registration helpers.
package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocumentationRoutesRedirectDocsToAPIDocs(t *testing.T) {
	t.Parallel()

	router := NewRouter()
	registerDocumentationRoutesWithPaths(router, true, writeOpenAPISpec(t, "api"), writeOpenAPISpec(t, "session"))

	for _, path := range []string{"/docs", "/docs/"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			response := httptest.NewRecorder()
			router.Handler().ServeHTTP(response, newDocumentationRequest(path))

			if response.Code != http.StatusMovedPermanently {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusMovedPermanently)
			}

			if location := response.Header().Get("Location"); location != "/docs/api/" {
				t.Fatalf("Location = %q, want %q", location, "/docs/api/")
			}
		})
	}
}

func TestDocumentationRoutesServeScalarAPISurface(t *testing.T) {
	t.Parallel()

	for _, isProduction := range []bool{true, false} {
		t.Run(productionLabel(isProduction), func(t *testing.T) {
			t.Parallel()

			router := NewRouter()
			registerDocumentationRoutesWithPaths(router, isProduction, writeOpenAPISpec(t, "api"), writeOpenAPISpec(t, "session"))

			ui := serveDocumentationRequest(router, "/docs/api/")
			assertDocumentationResponse(t, ui, http.StatusOK, "text/html", "/docs/api/scalar-initializer.js")

			for _, want := range []string{
				`rel="preconnect" href="https://cdn.jsdelivr.net"`,
				`rel="preload" href="https://cdn.jsdelivr.net/npm/@scalar/api-reference@1.68.0/dist/browser/standalone.js"`,
				`<p id="docs-status" hidden>Unable to load API documentation.`,
				scalarJSSRI,
				`/docs/api/doc.json`,
			} {
				if !strings.Contains(ui.Body.String(), want) {
					t.Fatalf("api UI does not contain %q: %s", want, ui.Body.String())
				}
			}

			initializer := serveDocumentationRequest(router, "/docs/api/scalar-initializer.js")
			assertDocumentationResponse(t, initializer, http.StatusOK, "text/javascript", `url: "/docs/api/doc.json"`)

			for _, want := range []string{
				`const scalarRoot = document.getElementById("scalar-reference")`,
				`new MutationObserver`,
				`a[href="https://www.scalar.com"][target="_blank"]`,
				`attribution.replaceWith(document.createTextNode("Theme"))`,
				`themeLabelObserver.disconnect()`,
				`status.hidden = false`,
				`servers: [{ url: window.location.origin }]`,
				`preferredSecurityScheme: "BearerAPIKey"`,
				`credentials: "omit"`,
				`persistAuth: false`,
				`telemetry: false`,
				`withDefaultFonts: false`,
				`hideClientButton: true`,
				`showDeveloperTools: "never"`,
				`mcp: { disabled: true }`,
				`agent: { disabled: true }`,
			} {
				if !strings.Contains(initializer.Body.String(), want) {
					t.Fatalf("api initializer does not contain %q: %s", want, initializer.Body.String())
				}
			}

			for _, unwanted := range []string{"customCss:", "hideDarkModeToggle"} {
				if strings.Contains(initializer.Body.String(), unwanted) {
					t.Fatalf("api initializer unexpectedly contains %q: %s", unwanted, initializer.Body.String())
				}
			}

			spec := serveDocumentationRequest(router, "/docs/api/doc.json")
			assertDocumentationResponse(t, spec, http.StatusOK, "application/json", `"title":"api"`)
		})
	}
}

func TestDocumentationRoutesServeSessionSurfaceOnlyInDevelopment(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name         string
		isProduction bool
		wantStatus   int
	}{
		{name: "production", isProduction: true, wantStatus: http.StatusNotFound},
		{name: "development", isProduction: false, wantStatus: http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			router := NewRouter()
			registerDocumentationRoutesWithPaths(router, tt.isProduction, writeOpenAPISpec(t, "api"), writeOpenAPISpec(t, "session"))

			for _, path := range []string{"/docs/session/", "/docs/session/scalar-initializer.js", "/docs/session/doc.json"} {
				response := serveDocumentationRequest(router, path)
				if response.Code != tt.wantStatus {
					t.Fatalf("%s status = %d, want %d", path, response.Code, tt.wantStatus)
				}
			}

			if tt.wantStatus == http.StatusOK {
				initializer := serveDocumentationRequest(router, "/docs/session/scalar-initializer.js")
				for _, want := range []string{
					`url: "/docs/session/doc.json"`,
					`credentials: "same-origin"`,
					`attribution.replaceWith(document.createTextNode("Theme"))`,
				} {
					if !strings.Contains(initializer.Body.String(), want) {
						t.Fatalf("session initializer does not contain %q: %s", want, initializer.Body.String())
					}
				}

				if strings.Contains(initializer.Body.String(), "preferredSecurityScheme") {
					t.Fatalf("session initializer unexpectedly prefers API-key auth: %s", initializer.Body.String())
				}
			}
		})
	}
}

func TestDocumentationRoutesRejectUnknownNestedPaths(t *testing.T) {
	t.Parallel()

	router := NewRouter()
	registerDocumentationRoutesWithPaths(router, false, writeOpenAPISpec(t, "api"), writeOpenAPISpec(t, "session"))

	for _, path := range []string{"/docs/unknown", "/docs/api/unknown", "/docs/session/unknown"} {
		response := serveDocumentationRequest(router, path)
		if response.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want %d", path, response.Code, http.StatusNotFound)
		}
	}
}

func assertDocumentationResponse(t *testing.T, response *httptest.ResponseRecorder, wantStatus int, contentType, body string) {
	t.Helper()

	if response.Code != wantStatus {
		t.Fatalf("status = %d, want %d", response.Code, wantStatus)
	}

	if got := response.Header().Get("Content-Type"); !strings.Contains(got, contentType) {
		t.Fatalf("Content-Type = %q, want it to contain %q", got, contentType)
	}

	if got := response.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}

	if !strings.Contains(response.Body.String(), body) {
		t.Fatalf("body does not contain %q: %s", body, response.Body.String())
	}
}

func serveDocumentationRequest(router *Router, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	router.Handler().ServeHTTP(response, newDocumentationRequest(path))

	return response
}

func writeOpenAPISpec(t *testing.T, title string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), title+".json")
	if err := os.WriteFile(path, []byte(`{"title":"`+title+`"}`), 0o600); err != nil {
		t.Fatalf("write spec: %v", err)
	}

	return path
}

func newDocumentationRequest(path string) *http.Request {
	return httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
}

func productionLabel(isProduction bool) string {
	if isProduction {
		return "production"
	}

	return "development"
}
