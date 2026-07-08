package middleware

import (
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
)

const (
	authRateLimitRequests = 5
	authRateLimitWindow   = 15 * time.Minute
	cleanupInterval       = 5 * time.Minute
	retentionWindows      = 2
)

// RateLimiter tracks request counts per IP address
type RateLimiter struct {
	mu       sync.RWMutex
	requests map[string][]time.Time
	limit    int           // Max requests allowed
	window   time.Duration // Time window for rate limiting
	now      func() time.Time
}

// NewRateLimiter creates a new rate limiter
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	rl := &RateLimiter{
		requests: make(map[string][]time.Time),
		limit:    limit,
		window:   window,
		now:      time.Now,
	}

	// Start cleanup goroutine to prevent memory leak
	go rl.cleanupLoop()

	return rl
}

// Allow checks if request from IP should be allowed
func (rl *RateLimiter) Allow(ip string) (bool, time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()

	// Get requests for this IP
	validRequests := rl.validRequestsLocked(ip, now)

	// Check if limit exceeded
	if len(validRequests) >= rl.limit {
		rl.requests[ip] = validRequests

		retryAfter := max(0, validRequests[0].Add(rl.window).Sub(now))

		return false, retryAfter
	}

	// Add current request
	validRequests = append(validRequests, now)
	rl.requests[ip] = validRequests

	return true, 0
}

func (rl *RateLimiter) Peek(ip string) (bool, time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	validRequests := rl.validRequestsLocked(ip, now)

	if len(validRequests) >= rl.limit {
		rl.requests[ip] = validRequests

		retryAfter := max(0, validRequests[0].Add(rl.window).Sub(now))

		return false, retryAfter
	}

	rl.requests[ip] = validRequests

	return true, 0
}

func (rl *RateLimiter) Record(ip string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	validRequests := rl.validRequestsLocked(ip, now)
	validRequests = append(validRequests, now)
	rl.requests[ip] = validRequests
}

func (rl *RateLimiter) validRequestsLocked(ip string, now time.Time) []time.Time {
	cutoff := now.Add(-rl.window)
	requests := rl.requests[ip]
	validRequests := []time.Time{}

	for _, reqTime := range requests {
		if reqTime.After(cutoff) {
			validRequests = append(validRequests, reqTime)
		}
	}

	return validRequests
}

// cleanupLoop periodically removes old entries to prevent memory leak
func (rl *RateLimiter) cleanupLoop() {
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()

	for range ticker.C {
		rl.cleanup()
	}
}

// cleanup removes IPs with no recent requests
func (rl *RateLimiter) cleanup() {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-rl.window * retentionWindows)

	for ip, requests := range rl.requests {
		// Check if all requests are old
		allOld := true

		for _, reqTime := range requests {
			if reqTime.After(cutoff) {
				allOld = false

				break
			}
		}

		// Remove IP if all requests are old
		if allOld {
			delete(rl.requests, ip)
		}
	}
}

// RateLimitAuth creates middleware for auth endpoints
// Limits: 5 failed authentication attempts inside any rolling 15-minute window
func RateLimitAuth(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return newFailureAuthRateLimiter(resolver, NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func RateLimitRecentAuthPassword(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return newAuthRateLimiter(resolver, NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func RateLimitRecentAuthMagicLink(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return newAuthRateLimiter(resolver, NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func newAuthRateLimiter(resolver clientIPResolver, limiter *RateLimiter) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ip := resolver.Resolve(r)

			// Check rate limit
			allowed, retryAfter := limiter.Allow(ip)
			if !allowed {
				writeRateLimitExceeded(w, r, ip, retryAfter)

				return
			}

			next(w, r)
		}
	}
}

func newFailureAuthRateLimiter(resolver clientIPResolver, limiter *RateLimiter) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ip := resolver.Resolve(r)

			allowed, retryAfter := limiter.Peek(ip)
			if !allowed {
				writeRateLimitExceeded(w, r, ip, retryAfter)

				return
			}

			recorder := &statusRecordingResponseWriter{ResponseWriter: w}
			next(recorder, r)

			if isFailedAuthOutcome(recorder.status, recorder.Header().Get("Location")) {
				limiter.Record(ip)
			}
		}
	}
}

type statusRecordingResponseWriter struct {
	http.ResponseWriter

	status int
}

func (w *statusRecordingResponseWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecordingResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	return w.ResponseWriter.Write(body) //nolint:wrapcheck
}

func isFailedAuthOutcome(status int, location string) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return true
	case http.StatusSeeOther, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return redirectContainsAuthError(location)
	default:
		return false
	}
}

func redirectContainsAuthError(location string) bool {
	if location == "" {
		return false
	}

	parsed, err := url.Parse(location)
	if err != nil {
		return false
	}

	values := parsed.Query()

	return values.Has("auth_error") || values.Has("recent_auth_error")
}

func writeRateLimitExceeded(w http.ResponseWriter, r *http.Request, ip string, retryAfter time.Duration) {
	slog.WarnContext(r.Context(), "rate limit exceeded",
		"ip", ip,
		"path", sanitizeRequestPath(r),
	)

	retrySeconds := max(1, int(math.Ceil(retryAfter.Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))

	if IsAPIRequest(r) {
		api.WriteError(w, r, api.Error(
			http.StatusTooManyRequests,
			"rate_limited",
			"Too many requests",
			"Too many authentication attempts. Try again later.",
		))
	} else {
		http.Error(w, "Too many requests. Please try again later.", http.StatusTooManyRequests)
	}
}
