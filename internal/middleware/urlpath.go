package middleware

import (
	"net/http"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

// WithURLPath adds the current URL's path to the context
func WithURLPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctxWithPath := ctxkeys.Set(r.Context(), ctxkeys.URLPath, r.URL.Path)
		next.ServeHTTP(w, r.WithContext(ctxWithPath))
	})
}

// isWellKnownPath reports a request for a public, cacheable discovery document
// under /.well-known/. Those responses never set cookies and ignore request
// credentials, so a shared cache can serve them to anyone.
func isWellKnownPath(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, wellKnownPathPrefix)
}
