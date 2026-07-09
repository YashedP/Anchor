package middleware

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/validation"
)

const (
	authRateLimitRequests = 5
	authRateLimitWindow   = 15 * time.Minute
	cleanupInterval       = 5 * time.Minute
	retentionWindows      = 2
)

var errMissingPasswordResetCookieReader = errors.New("missing password reset cookie reader")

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

func (rl *RateLimiter) Reserve(keys ...string) (bool, time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	uniqueKeys := uniqueRateLimitKeys(keys)
	validByKey := make(map[string][]time.Time, len(uniqueKeys))

	for _, key := range uniqueKeys {
		validRequests := rl.validRequestsLocked(key, now)
		validByKey[key] = validRequests

		if len(validRequests) >= rl.limit {
			rl.requests[key] = validRequests

			retryAfter := max(0, validRequests[0].Add(rl.window).Sub(now))

			return false, retryAfter
		}
	}

	for _, key := range uniqueKeys {
		validByKey[key] = append(validByKey[key], now)
		rl.requests[key] = validByKey[key]
	}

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

func (rl *RateLimiter) Reset(key string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	delete(rl.requests, key)
}

func uniqueRateLimitKeys(keys []string) []string {
	uniqueKeys := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))

	for _, key := range keys {
		if key == "" {
			continue
		}

		if _, ok := seen[key]; ok {
			continue
		}

		seen[key] = struct{}{}
		uniqueKeys = append(uniqueKeys, key)
	}

	return uniqueKeys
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

type AuthRateLimiter struct {
	resolver             clientIPResolver
	passwordResetCookies passwordResetCookieReader

	passwordLogin    *RateLimiter
	recentPassword   *RateLimiter
	magicLink        *RateLimiter
	recentMagicLink  *RateLimiter
	forgotPassword   *RateLimiter
	resetPassword    *RateLimiter
	loginAttempt     *RateLimiter
	oauthStart       *RateLimiter
	oauthCallback    *RateLimiter
	recentOAuthStart *RateLimiter
}

type passwordResetCookieReader interface {
	PasswordResetSecret(r *http.Request) (string, bool)
}

func NewAuthRateLimiter(resolver clientIPResolver, passwordResetCookies ...passwordResetCookieReader) *AuthRateLimiter {
	var resetCookies passwordResetCookieReader
	if len(passwordResetCookies) > 0 {
		resetCookies = passwordResetCookies[0]
	}

	return &AuthRateLimiter{
		resolver:             resolver,
		passwordResetCookies: resetCookies,
		passwordLogin:        NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		recentPassword:       NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		magicLink:            NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		recentMagicLink:      NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		forgotPassword:       NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		resetPassword:        NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		loginAttempt:         NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		oauthStart:           NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		oauthCallback:        NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
		recentOAuthStart:     NewRateLimiter(authRateLimitRequests, authRateLimitWindow),
	}
}

type rateLimitEmailRequest struct {
	Email string `json:"email" validate:"required,email,max=254"`
}

type rateLimitPasswordLoginRequest struct {
	Email    string `json:"email"    validate:"required,email,max=254"`
	Password string `json:"password" validate:"required"`
}

type rateLimitRecentAuthPasswordRequest struct {
	Password string `json:"password" validate:"required"`
}

type rateLimitResetPasswordRequest struct {
	NewPassword     string `json:"new_password"     validate:"required,min=12,max=72"`
	ConfirmPassword string `json:"confirm_password" validate:"required,eqfield=NewPassword"`
}

func (r rateLimitResetPasswordRequest) Validate() error {
	if r.NewPassword != r.ConfirmPassword {
		return validation.Field("confirm_password", "Passwords must match.") //nolint:wrapcheck
	}

	return nil
}

type rateLimitLoginAttemptPathRequest struct {
	ID string `json:"id" validate:"required,uuid4"`
}

type rateLimitOAuthProviderPathRequest struct {
	Provider string `json:"provider" validate:"required,oneof=google github"`
}

func decodeReplayableJSON(r *http.Request, dst any) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("read replayable json body: %w", err)
	}

	r.Body = io.NopCloser(bytes.NewReader(body))
	decodeRequest := r.Clone(r.Context())
	decodeRequest.Body = io.NopCloser(bytes.NewReader(body))

	return api.DecodeJSON(decodeRequest, dst) //nolint:wrapcheck
}

func decodeRateLimitEmail(r *http.Request) (string, error) {
	var body rateLimitEmailRequest
	if err := decodeReplayableJSON(r, &body); err != nil {
		return "", err
	}

	body.Email = strings.TrimSpace(strings.ToLower(body.Email))
	if err := api.Validate(body); err != nil {
		return "", err //nolint:wrapcheck
	}

	return body.Email, nil
}

func decodeRateLimitPasswordEmail(r *http.Request) (string, error) {
	var body rateLimitPasswordLoginRequest
	if err := decodeReplayableJSON(r, &body); err != nil {
		return "", err
	}

	body.Email = strings.TrimSpace(strings.ToLower(body.Email))
	if err := api.Validate(body); err != nil {
		return "", err //nolint:wrapcheck
	}

	return body.Email, nil
}

func validateReplayableJSON(r *http.Request, dst any) error {
	if err := decodeReplayableJSON(r, dst); err != nil {
		return err
	}

	if err := api.Validate(dst); err != nil {
		return err //nolint:wrapcheck
	}

	return nil
}

// RateLimitAuth creates middleware for legacy auth endpoints.
// Limits: 5 failed authentication attempts inside any rolling 15-minute window.
func RateLimitAuth(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return NewAuthRateLimiter(resolver).FailureMiddleware("auth", NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func RateLimitRecentAuthPassword(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return NewAuthRateLimiter(resolver).RequestMiddleware("recent_password", NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func RateLimitRecentAuthMagicLink(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return NewAuthRateLimiter(resolver).RequestMiddleware("recent_magic_link", NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func (l *AuthRateLimiter) CheckPasswordLogin(r *http.Request, email string) error {
	return l.checkFailure(r, l.passwordLogin, l.keys(r, "password", identityKey("email", email))...)
}

func (l *AuthRateLimiter) RecordPasswordLoginFailure(r *http.Request, email string) {
	l.recordFailure(r, l.passwordLogin, l.keys(r, "password", identityKey("email", email))...)
}

func (l *AuthRateLimiter) ResetPasswordLogin(r *http.Request, email string) {
	l.resetIdentity(l.passwordLogin, "password", identityKey("email", email))
}

func (l *AuthRateLimiter) CheckRecentAuthPassword(r *http.Request, userID string) error {
	return l.checkFailure(r, l.recentPassword, l.keys(r, "recent_password", identityKey("user", userID))...)
}

func (l *AuthRateLimiter) RecordRecentAuthPasswordFailure(r *http.Request, userID string) {
	l.recordFailure(r, l.recentPassword, l.keys(r, "recent_password", identityKey("user", userID))...)
}

func (l *AuthRateLimiter) ResetRecentAuthPassword(r *http.Request, userID string) {
	l.resetIdentity(l.recentPassword, "recent_password", identityKey("user", userID))
}

func (l *AuthRateLimiter) CheckMagicLinkSend(r *http.Request, email string) error {
	return l.checkRequest(r, l.magicLink, l.keys(r, "magic_link", identityKey("email", email))...)
}

func (l *AuthRateLimiter) CheckRecentAuthMagicLinkSend(r *http.Request, userID string) error {
	return l.checkRequest(r, l.recentMagicLink, l.keys(r, "recent_magic_link", identityKey("user", userID))...)
}

func (l *AuthRateLimiter) CheckForgotPasswordSend(r *http.Request, email string) error {
	return l.checkRequest(r, l.forgotPassword, l.keys(r, "forgot_password", identityKey("email", email))...)
}

func (l *AuthRateLimiter) CheckResetPassword(r *http.Request, grantSecret string) error {
	return l.checkFailure(r, l.resetPassword, l.keys(r, "reset_password", identityKey("grant", grantSecret))...)
}

func (l *AuthRateLimiter) RecordResetPasswordFailure(r *http.Request, grantSecret string) {
	l.recordFailure(r, l.resetPassword, l.keys(r, "reset_password", identityKey("grant", grantSecret))...)
}

func (l *AuthRateLimiter) ResetResetPassword(r *http.Request, grantSecret string) {
	l.resetIdentity(l.resetPassword, "reset_password", identityKey("grant", grantSecret))
}

func (l *AuthRateLimiter) CheckLoginAttemptCompletion(r *http.Request, attemptID string) error {
	return l.checkFailure(r, l.loginAttempt, l.keys(r, "login_attempt", identityKey("attempt", attemptID))...)
}

func (l *AuthRateLimiter) RecordLoginAttemptCompletionFailure(r *http.Request, attemptID string) {
	l.recordFailure(r, l.loginAttempt, l.keys(r, "login_attempt", identityKey("attempt", attemptID))...)
}

func (l *AuthRateLimiter) ResetLoginAttemptCompletion(r *http.Request, attemptID string) {
	l.resetIdentity(l.loginAttempt, "login_attempt", identityKey("attempt", attemptID))
}

func (l *AuthRateLimiter) CheckRecentAuthOAuthStart(r *http.Request, userID string) error {
	return l.checkRequest(r, l.recentOAuthStart, l.keys(r, "recent_oauth_start", identityKey("user", userID))...)
}

func (l *AuthRateLimiter) LimitPasswordLogin(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		email, err := decodeRateLimitPasswordEmail(r)
		if err != nil {
			return err
		}

		if err := l.CheckPasswordLogin(r, email); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		err = next(w, r)
		switch {
		case err == nil:
			l.ResetPasswordLogin(r, email)
		case isUnauthorizedAPIProblem(err, "invalid_credentials"):
			l.RecordPasswordLoginFailure(r, email)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitRecentAuthPassword(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		var body rateLimitRecentAuthPasswordRequest
		if err := validateReplayableJSON(r, &body); err != nil {
			return err
		}

		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
		if err := l.CheckRecentAuthPassword(r, userID); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		err := next(w, r)
		switch {
		case err == nil:
			l.ResetRecentAuthPassword(r, userID)
		case isUnauthorizedAPIProblem(err, "invalid_credentials"):
			l.RecordRecentAuthPasswordFailure(r, userID)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitMagicLinkSend(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		email, err := decodeRateLimitEmail(r)
		if err != nil {
			return err
		}

		if err := l.CheckMagicLinkSend(r, email); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		return next(w, r)
	}
}

func (l *AuthRateLimiter) LimitRecentAuthMagicLinkSend(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
		if err := l.CheckRecentAuthMagicLinkSend(r, userID); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		return next(w, r)
	}
}

func (l *AuthRateLimiter) LimitForgotPasswordSend(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		email, err := decodeRateLimitEmail(r)
		if err != nil {
			return err
		}

		if err := l.CheckForgotPasswordSend(r, email); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		return next(w, r)
	}
}

func (l *AuthRateLimiter) LimitResetPassword(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if l.passwordResetCookies == nil {
			return errMissingPasswordResetCookieReader
		}

		grantSecret, ok := l.passwordResetCookies.PasswordResetSecret(r)
		if !ok {
			return api.Unauthorized()
		}

		var body rateLimitResetPasswordRequest
		if err := validateReplayableJSON(r, &body); err != nil {
			return err
		}

		if err := l.CheckResetPassword(r, grantSecret); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		err := next(w, r)
		switch {
		case err == nil:
			l.ResetResetPassword(r, grantSecret)
		case isUnauthorizedAPIProblem(err, "unauthorized"):
			l.RecordResetPasswordFailure(r, grantSecret)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitLoginAttemptCompletion(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		path := rateLimitLoginAttemptPathRequest{ID: r.PathValue("id")}
		if err := api.Validate(path); err != nil {
			return err //nolint:wrapcheck
		}

		attemptID := path.ID
		if err := l.CheckLoginAttemptCompletion(r, attemptID); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		err := next(w, r)
		switch {
		case err == nil:
			l.ResetLoginAttemptCompletion(r, attemptID)
		case isUnauthorizedAPIProblem(err, "unauthorized"):
			l.RecordLoginAttemptCompletionFailure(r, attemptID)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitRecentAuthOAuthStart(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		path := rateLimitOAuthProviderPathRequest{Provider: r.PathValue("provider")}
		if err := api.Validate(path); err != nil {
			return err //nolint:wrapcheck
		}

		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
		if err := l.CheckRecentAuthOAuthStart(r, userID); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		return next(w, r)
	}
}

func (l *AuthRateLimiter) OAuthStartMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return l.RequestMiddleware("oauth_start", l.oauthStart)(next)
}

func (l *AuthRateLimiter) OAuthCallbackMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return l.FailureMiddleware("oauth_callback", l.oauthCallback)(next)
}

func (l *AuthRateLimiter) RequestMiddleware(purpose string, limiter *RateLimiter) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			key := l.ipKey(r, purpose)

			allowed, retryAfter := limiter.Allow(key)
			if !allowed {
				writeRateLimitExceeded(w, r, l.resolver.Resolve(r), retryAfter)

				return
			}

			next(w, r)
		}
	}
}

func (l *AuthRateLimiter) FailureMiddleware(purpose string, limiter *RateLimiter) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			key := l.ipKey(r, purpose)

			allowed, retryAfter := limiter.Peek(key)
			if !allowed {
				writeRateLimitExceeded(w, r, l.resolver.Resolve(r), retryAfter)

				return
			}

			recorder := &statusRecordingResponseWriter{ResponseWriter: w}
			next(recorder, r)

			if isFailedAuthOutcome(recorder.status, recorder.Header().Get("Location")) {
				limiter.Record(key)
			}
		}
	}
}

func (l *AuthRateLimiter) WriteExceeded(w http.ResponseWriter, r *http.Request, err error) bool {
	var limitErr rateLimitExceededError
	if !errors.As(err, &limitErr) {
		return false
	}

	writeRateLimitExceeded(w, r, l.resolver.Resolve(r), limitErr.retryAfter)

	return true
}

func isUnauthorizedAPIProblem(err error, code string) bool {
	var problemErr *api.ProblemError
	if !errors.As(err, &problemErr) {
		return false
	}

	problem := problemErr.Problem()

	return problem.Status == http.StatusUnauthorized && problem.Code == code
}

func (l *AuthRateLimiter) checkRequest(_ *http.Request, limiter *RateLimiter, keys ...string) error {
	allowed, retryAfter := limiter.Reserve(keys...)
	if !allowed {
		return rateLimitExceededError{retryAfter: retryAfter}
	}

	return nil
}

func (l *AuthRateLimiter) checkFailure(_ *http.Request, limiter *RateLimiter, keys ...string) error {
	for _, key := range keys {
		allowed, retryAfter := limiter.Peek(key)
		if !allowed {
			return rateLimitExceededError{retryAfter: retryAfter}
		}
	}

	return nil
}

func (l *AuthRateLimiter) recordFailure(_ *http.Request, limiter *RateLimiter, keys ...string) {
	for _, key := range keys {
		limiter.Record(key)
	}
}

func (l *AuthRateLimiter) resetIdentity(limiter *RateLimiter, purpose, identity string) {
	if identity == "" {
		return
	}

	limiter.Reset(purpose + ":" + identity)
}

func (l *AuthRateLimiter) keys(r *http.Request, purpose, identity string) []string {
	keys := []string{l.ipKey(r, purpose)}
	if identity != "" {
		keys = append(keys, purpose+":"+identity)
	}

	return keys
}

func (l *AuthRateLimiter) ipKey(r *http.Request, purpose string) string {
	return purpose + ":ip:" + l.resolver.Resolve(r)
}

func identityKey(kind, value string) string {
	if value == "" {
		return ""
	}

	sum := sha256.Sum256([]byte(kind + ":" + value))

	return kind + ":" + hex.EncodeToString(sum[:])
}

type rateLimitExceededError struct {
	retryAfter time.Duration
}

func (e rateLimitExceededError) Error() string {
	return "rate limit exceeded"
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
