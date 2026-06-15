package middleware

import (
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

// Config middleware adds the sanitized app configuration to the request context.
// Sensitive values like database credentials and service secrets are excluded for security.
func Config(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := ctxkeys.Set(r.Context(), ctxkeys.Config, cfg.Sanitized())
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
