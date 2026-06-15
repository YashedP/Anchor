package routes

import (
	"fmt"
	"io"
	"net/http"
)

const (
	publicSwaggerSpecPath   = "docs/swagger.json"
	internalSwaggerSpecPath = "docs/internal_swagger.json"

	swaggerUIVersion = "5.32.6"
	swaggerUICSSSRI  = "sha384-9Q2fpS+xeS4ffJy6CagnwoUl+4ldAYhOs9pgZuEKxypVModhmZFzeMlvVsAjf7uT"
	swaggerUIJSSRI   = "sha384-EYdOaiRwn44zNjrw+Tfs06qYz9BGQVo2f4/pLY5i7VorbjnZNhdplAbTBk8FXHUJ"
)

const swaggerInitializer = `window.onload = () => {
  window.ui = SwaggerUIBundle({
    url: "/docs/doc.json",
    dom_id: "#swagger-ui",
    deepLinking: true
  });
};
`

func registerSwaggerRoutes(mux *http.ServeMux, isProduction bool) {
	registerSwaggerRoutesWithPaths(mux, isProduction, publicSwaggerSpecPath, internalSwaggerSpecPath)
}

func registerSwaggerRoutesWithPaths(mux *http.ServeMux, isProduction bool, publicSpecPath, internalSpecPath string) {
	specPath := internalSpecPath
	if isProduction {
		specPath = publicSpecPath
	}

	mux.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs/", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /docs/doc.json", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, specPath)
	})
	mux.HandleFunc("GET /docs/swagger-initializer.js", serveSwaggerInitializer)
	mux.HandleFunc("GET /docs/", serveSwaggerUI)
}

func serveSwaggerUI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/docs/" {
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
  <script src="/docs/swagger-initializer.js"></script>
</body>
</html>`, swaggerUIVersion, swaggerUICSSSRI, swaggerUIVersion, swaggerUIJSSRI)
	if err != nil {
		http.Error(w, "failed to render API documentation", http.StatusInternalServerError)
	}
}

func serveSwaggerInitializer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")

	if _, err := io.WriteString(w, swaggerInitializer); err != nil {
		http.Error(w, "failed to render API documentation", http.StatusInternalServerError)
	}
}
