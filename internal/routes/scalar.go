package routes

import (
	"fmt"
	"io"
	"net/http"
)

const (
	apiOpenAPISpecPath     = "docs/api_swagger.json"
	sessionOpenAPISpecPath = "docs/session_swagger.json"

	scalarVersion = "1.68.0"
	scalarJSSRI   = "sha384-PhSzhE9ihf7z/cKeRSKAeP+oJMMzotyFv0EjvNYgL798a2ODBQVuJLTP4Klle6IB"
)

func registerDocumentationRoutes(router *Router, isProduction bool) {
	registerDocumentationRoutesWithPaths(router, isProduction, apiOpenAPISpecPath, sessionOpenAPISpecPath)
}

func registerDocumentationRoutesWithPaths(router *Router, isProduction bool, apiSpecPath, sessionSpecPath string) {
	router.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs/api/", http.StatusMovedPermanently)
	})
	router.HandleFunc("GET /docs/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/docs/" {
			http.NotFound(w, r)

			return
		}

		http.Redirect(w, r, "/docs/api/", http.StatusMovedPermanently)
	})
	registerScalarSurface(router, "/docs/api/", apiSpecPath, false)

	if !isProduction {
		registerScalarSurface(router, "/docs/session/", sessionSpecPath, true)
	}
}

func registerScalarSurface(router *Router, basePath, specPath string, includeCredentials bool) {
	router.HandleFunc("GET "+basePath+"doc.json", func(w http.ResponseWriter, r *http.Request) {
		setDocumentationRevalidation(w)
		http.ServeFile(w, r, specPath)
	})
	router.HandleFunc("GET "+basePath+"scalar-initializer.js", func(w http.ResponseWriter, _ *http.Request) {
		serveScalarInitializer(w, basePath, includeCredentials)
	})
	router.HandleFunc("GET "+basePath, func(w http.ResponseWriter, r *http.Request) {
		serveScalarReference(w, r, basePath)
	})
}

func serveScalarReference(w http.ResponseWriter, r *http.Request, basePath string) {
	if r.URL.Path != basePath {
		http.NotFound(w, r)

		return
	}

	setDocumentationRevalidation(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	_, err := fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="preconnect" href="https://cdn.jsdelivr.net" crossorigin>
  <link rel="preload" href="https://cdn.jsdelivr.net/npm/@scalar/api-reference@%s/dist/browser/standalone.js" as="script" integrity="%s" crossorigin="anonymous">
  <title>API Documentation</title>
</head>
<body>
  <p id="docs-status" hidden>Unable to load API documentation. <a href="%sdoc.json">View the raw OpenAPI document</a>.</p>
  <div id="scalar-reference"></div>
  <script src="https://cdn.jsdelivr.net/npm/@scalar/api-reference@%s/dist/browser/standalone.js" integrity="%s" crossorigin="anonymous"></script>
  <script src="%sscalar-initializer.js"></script>
</body>
</html>`, scalarVersion, scalarJSSRI, basePath, scalarVersion, scalarJSSRI, basePath)
	if err != nil {
		http.Error(w, "failed to render API documentation", http.StatusInternalServerError)
	}
}

func serveScalarInitializer(w http.ResponseWriter, basePath string, includeCredentials bool) {
	setDocumentationRevalidation(w)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")

	credentials := "omit"
	preferredSecurityScheme := `
    authentication: {
      preferredSecurityScheme: "BearerAPIKey"
    },`

	if includeCredentials {
		credentials = "same-origin"
		preferredSecurityScheme = ""
	}

	initializer := fmt.Sprintf(`(() => {
  const status = document.getElementById("docs-status");
  const scalarRoot = document.getElementById("scalar-reference");
  let themeLabelObserver;

  try {
    if (!window.Scalar) {
      throw new Error("Scalar failed to load");
    }
    if (!scalarRoot) {
      throw new Error("Scalar mount point is missing");
    }

    const replaceScalarAttribution = () => {
      const attribution = scalarRoot.querySelector('a[href="https://www.scalar.com"][target="_blank"]');
      if (!attribution) {
        return false;
      }

      attribution.replaceWith(document.createTextNode("Theme"));

      return true;
    };

    themeLabelObserver = new MutationObserver(() => {
      if (replaceScalarAttribution()) {
        themeLabelObserver.disconnect();
      }
    });
    themeLabelObserver.observe(scalarRoot, { childList: true, subtree: true });

    window.Scalar.createApiReference("#scalar-reference", {
      url: "%sdoc.json",
      servers: [{ url: window.location.origin }],%s
      customFetch: (input, init = {}) => window.fetch(input, { ...init, credentials: "%s" }),
      persistAuth: false,
      telemetry: false,
      withDefaultFonts: false,
      hideClientButton: true,
      showDeveloperTools: "never",
      mcp: { disabled: true },
      agent: { disabled: true }
    });
    window.setTimeout(() => themeLabelObserver.disconnect(), 5000);
    status?.remove();
  } catch (error) {
    themeLabelObserver?.disconnect();
    if (status) {
      status.hidden = false;
    }
    console.error(error);
  }
})();
`, basePath, preferredSecurityScheme, credentials)
	if _, err := io.WriteString(w, initializer); err != nil {
		http.Error(w, "failed to render API documentation", http.StatusInternalServerError)
	}
}

func setDocumentationRevalidation(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-cache")
}
