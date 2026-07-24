package routes

import (
	"fmt"
	"io"
	"net/http"
)

const (
	apiSwaggerSpecPath     = "docs/api_swagger.json"
	sessionSwaggerSpecPath = "docs/session_swagger.json"

	swaggerUIVersion = "5.32.6"
	swaggerUICSSSRI  = "sha384-9Q2fpS+xeS4ffJy6CagnwoUl+4ldAYhOs9pgZuEKxypVModhmZFzeMlvVsAjf7uT"
	swaggerUIJSSRI   = "sha384-EYdOaiRwn44zNjrw+Tfs06qYz9BGQVo2f4/pLY5i7VorbjnZNhdplAbTBk8FXHUJ"
)

func registerSwaggerRoutes(router *Router, isProduction bool) {
	registerSwaggerRoutesWithPaths(router, isProduction, apiSwaggerSpecPath, sessionSwaggerSpecPath)
}

func registerSwaggerRoutesWithPaths(router *Router, isProduction bool, apiSpecPath, sessionSpecPath string) {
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
	registerSwaggerSurface(router, "/docs/api/", apiSpecPath)

	if !isProduction {
		registerSwaggerSurface(router, "/docs/session/", sessionSpecPath)
	}
}

func registerSwaggerSurface(router *Router, basePath, specPath string) {
	router.HandleFunc("GET "+basePath+"doc.json", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, specPath)
	})
	router.HandleFunc("GET "+basePath+"swagger-initializer.js", func(w http.ResponseWriter, _ *http.Request) {
		serveSwaggerInitializer(w, basePath)
	})
	router.HandleFunc("GET "+basePath, func(w http.ResponseWriter, r *http.Request) {
		serveSwaggerUI(w, r, basePath)
	})
}

func serveSwaggerUI(w http.ResponseWriter, r *http.Request, basePath string) {
	if r.URL.Path != basePath {
		http.NotFound(w, r)

		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	_, err := fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>API Documentation</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@%s/swagger-ui.css" integrity="%s" crossorigin="anonymous">
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@%s/swagger-ui-bundle.js" integrity="%s" crossorigin="anonymous"></script>
  <script src="%sswagger-initializer.js"></script>
</body>
</html>`, swaggerUIVersion, swaggerUICSSSRI, swaggerUIVersion, swaggerUIJSSRI, basePath)
	if err != nil {
		http.Error(w, "failed to render API documentation", http.StatusInternalServerError)
	}
}

func serveSwaggerInitializer(w http.ResponseWriter, basePath string) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")

	initializer := fmt.Sprintf(`window.onload = () => {
  window.ui = SwaggerUIBundle({
    url: "%sdoc.json",
    dom_id: "#swagger-ui",
    deepLinking: true
  });
};
`, basePath)
	if _, err := io.WriteString(w, initializer); err != nil {
		http.Error(w, "failed to render API documentation", http.StatusInternalServerError)
	}
}
