package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/YashedP/go-boilerplate/internal/clientip"
)

type clientIPResolver interface {
	Resolve(request *http.Request) string
}

var _ clientIPResolver = (*clientip.Resolver)(nil)

// responseWriter wraps http.ResponseWriter to capture status code
type responseWriter struct {
	http.ResponseWriter

	statusCode int
	written    bool
}

var _ http.ResponseWriter = (*responseWriter)(nil)

func (rw *responseWriter) WriteHeader(code int) {
	if !rw.written {
		rw.statusCode = code
		rw.written = true
		rw.ResponseWriter.WriteHeader(code)
	}
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	if !rw.written {
		rw.WriteHeader(http.StatusOK)
	}

	written, err := rw.ResponseWriter.Write(b)
	if err != nil {
		return written, fmt.Errorf("write response body: %w", err)
	}

	return written, nil
}

func (rw *responseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

// RequestLogging logs HTTP requests with method, path, status, and duration
func RequestLogging(resolver clientIPResolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()

			rw := &responseWriter{
				ResponseWriter: w,
				statusCode:     http.StatusOK,
				written:        false,
			}

			next.ServeHTTP(rw, r)

			if !shouldLogRequest(r, rw.statusCode) {
				return
			}

			duration := time.Since(start)
			slog.InfoContext(r.Context(), "http request",
				"method", r.Method,
				"path", sanitizeRequestPath(r),
				"status", rw.statusCode,
				"duration_ms", duration.Milliseconds(),
				"remote_addr", resolver.Resolve(r),
			)
		})
	}
}

func shouldLogRequest(request *http.Request, statusCode int) bool {
	return request.URL.Path != "/health" || statusCode >= http.StatusBadRequest
}

func sanitizeLogValue(value string) string {
	return strings.Map(func(char rune) rune {
		switch char {
		case '\n', '\r', '\t':
			return -1
		default:
			return char
		}
	}, value)
}

func sanitizeRequestPath(r *http.Request) string {
	if strings.Contains(r.Pattern, "{token}") {
		return sanitizeLogValue(patternPath(r.Pattern))
	}

	return sanitizeLogValue(r.URL.Path)
}

func patternPath(pattern string) string {
	_, path, found := strings.Cut(pattern, " ")
	if found {
		return path
	}

	return pattern
}
