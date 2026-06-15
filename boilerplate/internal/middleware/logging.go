package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// responseWriter wraps http.ResponseWriter to capture status code
type responseWriter struct {
	http.ResponseWriter

	statusCode int
	written    bool
}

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

// RequestLogging logs HTTP requests with method, path, status, and duration
func RequestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		rw := &responseWriter{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
			written:        false,
		}

		next.ServeHTTP(rw, r)

		duration := time.Since(start)
		//nolint:gosec // Request path and remote address are sanitized before structured logging.
		slog.Info("http request",
			"method", r.Method,
			"path", sanitizeRequestPath(r),
			"status", rw.statusCode,
			"duration_ms", duration.Milliseconds(),
			"remote_addr", getClientIP(r),
		)
	})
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
