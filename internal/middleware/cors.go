package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/telemetry"
)

const (
	corsAllowMethods = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	corsAllowHeaders = "Content-Type, X-CSRF-Token, X-Anchor-Response-Token, Authorization, Accept"
	// corsExposeHeaders lets the frontend read rate-limit back-off.
	corsExposeHeaders = "Retry-After"
	// publicCORSAllowMethods are the methods the public discovery documents serve.
	publicCORSAllowMethods = "GET, HEAD"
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
			if isWellKnownPath(r) {
				servePublicCORS(w, r, next)

				return
			}

			origin := r.Header.Get("Origin")
			if origin == "" {
				next.ServeHTTP(w, r)

				return
			}

			if _, ok := allowedOrigins[origin]; !ok {
				telemetry.RecordProblem(r.Context(), "cors_origin_not_allowed")
				decision.Record(r.Context(), decision.New(decision.Blocked, "origin_not_allowed", decision.ID("origin_host", originHost(origin))))
				http.Error(w, "CORS origin not allowed", http.StatusForbidden)

				return
			}

			// Origin-specific CORS headers must not be reused by shared caches for a different requesting origin.
			addVary(w.Header(), "Origin")

			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Expose-Headers", corsExposeHeaders)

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

// originHost is the host an Origin header names, or "" when it names none.
func originHost(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil {
		return ""
	}

	return parsed.Hostname()
}

// servePublicCORS serves the public /.well-known/ discovery documents to every
// origin. The headers are the same for every request, with or without Origin,
// so a shared cache may serve one response to anyone: Allow-Origin is "*",
// credentials are never allowed, Vary: Origin is not added, and an unlisted
// Origin is never refused.
func servePublicCORS(w http.ResponseWriter, r *http.Request, next http.Handler) {
	w.Header().Set("Access-Control-Allow-Origin", "*")

	if r.Method == http.MethodOptions && r.Header.Get("Origin") != "" && r.Header.Get("Access-Control-Request-Method") != "" {
		w.Header().Set("Access-Control-Allow-Methods", publicCORSAllowMethods)
		w.WriteHeader(http.StatusNoContent)

		return
	}

	next.ServeHTTP(w, r)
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
