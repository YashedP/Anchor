package middleware

import (
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

// WithURLPath adds the current URL's path to the context
func WithURLPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctxWithPath := ctxkeys.Set(r.Context(), ctxkeys.URLPath, r.URL.Path)
		next.ServeHTTP(w, r.WithContext(ctxWithPath))
	})
}
