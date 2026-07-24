package middleware

import (
	"net/http"
	"strings"

	"github.com/YashedP/Anchor/internal/config"
)

const (
	corsAllowMethods = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	corsAllowHeaders = "Content-Type, X-CSRF-Token, X-Anchor-Response-Token, Authorization, Accept"
)

func CORS(cfg *config.Config) func(http.Handler) http.Handler {
	allowedOrigins := map[string]struct{}{}

	if cfg != nil {
		for _, origin := range cfg.CORSAllowedOrigins {
			allowedOrigins[origin] = struct{}{}
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin == "" {
				next.ServeHTTP(w, r)

				return
			}

			if _, ok := allowedOrigins[origin]; !ok {
				http.Error(w, "CORS origin not allowed", http.StatusForbidden)

				return
			}

			// Origin-specific CORS headers must not be reused by shared caches for a different requesting origin.
			addVary(w.Header(), "Origin")

			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")

			if r.Method == http.MethodOptions {
				w.Header().Set("Access-Control-Allow-Methods", corsAllowMethods)
				w.Header().Set("Access-Control-Allow-Headers", corsAllowHeaders)
				w.WriteHeader(http.StatusNoContent)

				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func addVary(header http.Header, value string) {
	existing := header.Values("Vary")

	for _, item := range existing {
		for part := range strings.SplitSeq(item, ",") {
			if strings.EqualFold(strings.TrimSpace(part), value) {
				return
			}
		}
	}

	header.Add("Vary", value)
}
