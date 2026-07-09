package middleware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	sharedratelimit "github.com/YashedP/go-boilerplate/internal/ratelimit"
	"github.com/YashedP/go-boilerplate/internal/repository"
)

const (
	authRateLimitRequests         = 5
	authRateLimitWindow           = 15 * time.Minute
	authRateLimitMaxJSONBodyBytes = 1 << 20
	cleanupInterval               = 5 * time.Minute
	retentionWindows              = 2
)

const (
	authRateLimitPurposeLegacyAuth       = "auth"
	authRateLimitPurposePassword         = "password"
	authRateLimitPurposeRecentPassword   = "recent_password"
	authRateLimitPurposeMagicLink        = "magic_link"
	authRateLimitPurposeRecentMagicLink  = "recent_magic_link"
	authRateLimitPurposeForgotPassword   = "forgot_password"
	authRateLimitPurposeResetPassword    = "reset_password"
	authRateLimitPurposeLoginAttempt     = "login_attempt"
	authRateLimitPurposeOAuthStart       = "oauth_start"
	authRateLimitPurposeOAuthCallback    = "oauth_callback"
	authRateLimitPurposeRecentOAuthStart = "recent_oauth_start"
)

var (
	errMissingPasswordResetCookieReader = errors.New("missing password reset cookie reader")
	errJSONObjectKeyNotString           = errors.New("json object key is not a string")
	errUnexpectedTrailingJSONToken      = errors.New("unexpected trailing json token")
)

// RateLimiter tracks request counts per IP address
type RateLimiter struct {
	mu         sync.RWMutex
	requests   map[string][]time.Time
	limit      int           // Max requests allowed
	window     time.Duration // Time window for rate limiting
	now        func() time.Time
	persistent *sharedratelimit.PersistentLimiter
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
func (rl *RateLimiter) Allow(ctx context.Context, ip string) (bool, time.Duration) {
	if rl.persistent != nil {
		result := rl.persistent.Allow(ctx, ip)

		return result.Allowed, result.ResetAfter
	}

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

func (rl *RateLimiter) Reserve(ctx context.Context, keys ...string) (bool, time.Duration) {
	if rl.persistent != nil {
		result := rl.persistent.Reserve(ctx, keys...)

		return result.Allowed, result.ResetAfter
	}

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

func (rl *RateLimiter) Peek(ctx context.Context, ip string) (bool, time.Duration) {
	if rl.persistent != nil {
		result := rl.persistent.Peek(ctx, ip)

		return result.Allowed, result.ResetAfter
	}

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

func (rl *RateLimiter) Record(ctx context.Context, ip string) {
	if rl.persistent != nil {
		rl.persistent.Record(ctx, ip)

		return
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	validRequests := rl.validRequestsLocked(ip, now)
	validRequests = append(validRequests, now)
	rl.requests[ip] = validRequests
}

func (rl *RateLimiter) Reset(ctx context.Context, key string) {
	if rl.persistent != nil {
		rl.persistent.Reset(ctx, key)

		return
	}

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

func NewPersistentAuthRateLimiter(
	resolver clientIPResolver,
	passwordResetCookies passwordResetCookieReader,
	rateLimitRepository repository.RateLimitRepository,
) *AuthRateLimiter {
	newLimiter := func() *RateLimiter {
		return &RateLimiter{persistent: sharedratelimit.NewPersistentLimiter(rateLimitRepository, authRateLimitRequests, authRateLimitWindow)}
	}

	return &AuthRateLimiter{
		resolver:             resolver,
		passwordResetCookies: passwordResetCookies,
		passwordLogin:        newLimiter(),
		recentPassword:       newLimiter(),
		magicLink:            newLimiter(),
		recentMagicLink:      newLimiter(),
		forgotPassword:       newLimiter(),
		resetPassword:        newLimiter(),
		loginAttempt:         newLimiter(),
		oauthStart:           newLimiter(),
		oauthCallback:        newLimiter(),
		recentOAuthStart:     newLimiter(),
	}
}

func extractReplayableEmail(r *http.Request) (string, error) {
	body, err := readReplayableJSONBody(r)
	if err != nil {
		return "", err
	}

	r.Body = io.NopCloser(bytes.NewReader(body))

	email, err := scanTopLevelEmail(body)
	if err != nil {
		return "", err
	}

	email = strings.TrimSpace(strings.ToLower(email))
	if !validRateLimitEmail(email) {
		return "", invalidRateLimitEmail()
	}

	return email, nil
}

func readReplayableJSONBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, api.BadRequest("Invalid JSON") //nolint:wrapcheck
	}

	if contentType := r.Header.Get("Content-Type"); contentType != "" {
		mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
		if mediaType != api.JSONContentType {
			return nil, api.BadRequest("Invalid JSON") //nolint:wrapcheck
		}
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, authRateLimitMaxJSONBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read replayable json body: %w", err)
	}

	if len(body) > authRateLimitMaxJSONBodyBytes {
		return nil, api.BadRequest("Invalid JSON") //nolint:wrapcheck
	}

	return body, nil
}

func scanTopLevelEmail(body []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))

	token, err := decoder.Token()
	if err != nil {
		return "", api.BadRequest("Invalid JSON") //nolint:wrapcheck
	}

	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return "", api.BadRequest("Invalid JSON") //nolint:wrapcheck
	}

	var email string

	emailIsString := false
	emailSeen := false

	for decoder.More() {
		key, err := readJSONObjectKey(decoder)
		if err != nil {
			return "", api.BadRequest("Invalid JSON") //nolint:wrapcheck
		}

		if key != "email" {
			if err := skipJSONValue(decoder); err != nil {
				return "", api.BadRequest("Invalid JSON") //nolint:wrapcheck
			}

			continue
		}

		emailSeen = true

		value, ok, err := scanEmailValue(decoder)
		if err != nil {
			return "", api.BadRequest("Invalid JSON") //nolint:wrapcheck
		}

		if !ok {
			emailIsString = false

			continue
		}

		email = value
		emailIsString = true
	}

	if err := finishTopLevelObject(decoder); err != nil {
		return "", api.BadRequest("Invalid JSON") //nolint:wrapcheck
	}

	if !emailSeen || !emailIsString {
		return "", invalidRateLimitEmail()
	}

	return email, nil
}

func readJSONObjectKey(decoder *json.Decoder) (string, error) {
	keyToken, err := decoder.Token()
	if err != nil {
		return "", fmt.Errorf("read json object key: %w", err)
	}

	key, ok := keyToken.(string)
	if !ok {
		return "", errJSONObjectKeyNotString
	}

	return key, nil
}

func scanEmailValue(decoder *json.Decoder) (string, bool, error) {
	valueToken, err := decoder.Token()
	if err != nil {
		return "", false, fmt.Errorf("read email json value: %w", err)
	}

	value, ok := valueToken.(string)
	if ok {
		return value, true, nil
	}

	if delimiter, ok := valueToken.(json.Delim); ok && (delimiter == '{' || delimiter == '[') {
		if err := skipDelimitedJSONValue(decoder); err != nil {
			return "", false, err
		}
	}

	return "", false, nil
}

func finishTopLevelObject(decoder *json.Decoder) error {
	if _, err := decoder.Token(); err != nil {
		return fmt.Errorf("read closing json object: %w", err)
	}

	if token, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("read trailing json token: %w", err)
	} else if token != nil {
		return errUnexpectedTrailingJSONToken
	}

	return nil
}

func skipJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return fmt.Errorf("read json value: %w", err)
	}

	delimiter, ok := token.(json.Delim)
	if !ok || (delimiter != '{' && delimiter != '[') {
		return nil
	}

	return skipDelimitedJSONValue(decoder)
}

func skipDelimitedJSONValue(decoder *json.Decoder) error {
	depth := 1
	for depth > 0 {
		token, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("read nested json value: %w", err)
		}

		delimiter, ok := token.(json.Delim)
		if !ok {
			continue
		}

		switch delimiter {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
	}

	return nil
}

func validRateLimitEmail(email string) bool {
	if email == "" || len(email) > 254 {
		return false
	}

	if strings.Count(email, "@") != 1 {
		return false
	}

	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" || domain == "" {
		return false
	}

	return !strings.ContainsFunc(email, func(char rune) bool {
		return char <= ' ' || char == 0x7f
	})
}

func invalidRateLimitEmail() error {
	return api.Validation(map[string]string{"email": "Enter a valid email address."}) //nolint:wrapcheck
}

func validateRateLimitAttemptID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 4 {
		return api.Validation(map[string]string{"id": "Enter a valid identifier."}) //nolint:wrapcheck
	}

	return nil
}

func validateRateLimitOAuthProvider(provider string) error {
	if model.IsOAuthProvider(model.OAuthProvider(provider)) {
		return nil
	}

	return api.Validation(map[string]string{"provider": "Enter a valid provider."}) //nolint:wrapcheck
}

// RateLimitAuth creates middleware for legacy auth endpoints.
// Limits: 5 failed authentication attempts inside any rolling 15-minute window.
func RateLimitAuth(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return NewAuthRateLimiter(resolver).FailureMiddleware(authRateLimitPurposeLegacyAuth, NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func RateLimitRecentAuthPassword(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return NewAuthRateLimiter(resolver).RequestMiddleware(authRateLimitPurposeRecentPassword, NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func RateLimitRecentAuthMagicLink(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return NewAuthRateLimiter(resolver).RequestMiddleware(authRateLimitPurposeRecentMagicLink, NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func (l *AuthRateLimiter) CheckPasswordLogin(r *http.Request, email string) error {
	return l.checkFailure(r, l.passwordLogin, l.keys(r, authRateLimitPurposePassword, identityKey("email", email))...)
}

func (l *AuthRateLimiter) RecordPasswordLoginFailure(r *http.Request, email string) {
	l.recordFailure(r, l.passwordLogin, l.keys(r, authRateLimitPurposePassword, identityKey("email", email))...)
}

func (l *AuthRateLimiter) ResetPasswordLogin(r *http.Request, email string) {
	l.resetIdentity(r.Context(), l.passwordLogin, authRateLimitPurposePassword, identityKey("email", email))
}

func (l *AuthRateLimiter) CheckRecentAuthPassword(r *http.Request, userID string) error {
	return l.checkFailure(r, l.recentPassword, l.keys(r, authRateLimitPurposeRecentPassword, identityKey("user", userID))...)
}

func (l *AuthRateLimiter) RecordRecentAuthPasswordFailure(r *http.Request, userID string) {
	l.recordFailure(r, l.recentPassword, l.keys(r, authRateLimitPurposeRecentPassword, identityKey("user", userID))...)
}

func (l *AuthRateLimiter) ResetRecentAuthPassword(r *http.Request, userID string) {
	l.resetIdentity(r.Context(), l.recentPassword, authRateLimitPurposeRecentPassword, identityKey("user", userID))
}

func (l *AuthRateLimiter) CheckMagicLinkSend(r *http.Request, email string) error {
	return l.checkRequest(r, l.magicLink, l.keys(r, authRateLimitPurposeMagicLink, identityKey("email", email))...)
}

func (l *AuthRateLimiter) CheckRecentAuthMagicLinkSend(r *http.Request, userID string) error {
	return l.checkRequest(r, l.recentMagicLink, l.keys(r, authRateLimitPurposeRecentMagicLink, identityKey("user", userID))...)
}

func (l *AuthRateLimiter) CheckForgotPasswordSend(r *http.Request, email string) error {
	return l.checkRequest(r, l.forgotPassword, l.keys(r, authRateLimitPurposeForgotPassword, identityKey("email", email))...)
}

func (l *AuthRateLimiter) CheckResetPassword(r *http.Request, grantSecret string) error {
	return l.checkFailure(r, l.resetPassword, l.keys(r, authRateLimitPurposeResetPassword, identityKey("grant", grantSecret))...)
}

func (l *AuthRateLimiter) RecordResetPasswordFailure(r *http.Request, grantSecret string) {
	l.recordFailure(r, l.resetPassword, l.keys(r, authRateLimitPurposeResetPassword, identityKey("grant", grantSecret))...)
}

func (l *AuthRateLimiter) ResetResetPassword(r *http.Request, grantSecret string) {
	l.resetIdentity(r.Context(), l.resetPassword, authRateLimitPurposeResetPassword, identityKey("grant", grantSecret))
}

func (l *AuthRateLimiter) CheckLoginAttemptCompletion(r *http.Request, attemptID string) error {
	return l.checkFailure(r, l.loginAttempt, l.keys(r, authRateLimitPurposeLoginAttempt, identityKey("attempt", attemptID))...)
}

func (l *AuthRateLimiter) RecordLoginAttemptCompletionFailure(r *http.Request, attemptID string) {
	l.recordFailure(r, l.loginAttempt, l.keys(r, authRateLimitPurposeLoginAttempt, identityKey("attempt", attemptID))...)
}

func (l *AuthRateLimiter) ResetLoginAttemptCompletion(r *http.Request, attemptID string) {
	l.resetIdentity(r.Context(), l.loginAttempt, authRateLimitPurposeLoginAttempt, identityKey("attempt", attemptID))
}

func (l *AuthRateLimiter) CheckRecentAuthOAuthStart(r *http.Request, userID string) error {
	return l.checkRequest(r, l.recentOAuthStart, l.keys(r, authRateLimitPurposeRecentOAuthStart, identityKey("user", userID))...)
}

func (l *AuthRateLimiter) LimitPasswordLogin(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		email, err := extractReplayableEmail(r)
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
		case api.IsProblem(err, http.StatusUnauthorized, "invalid_credentials"):
			l.RecordPasswordLoginFailure(r, email)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitRecentAuthPassword(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
		if err := l.CheckRecentAuthPassword(r, userID); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		err := next(w, r)
		switch {
		case err == nil:
			l.ResetRecentAuthPassword(r, userID)
		case api.IsProblem(err, http.StatusUnauthorized, "invalid_credentials"):
			l.RecordRecentAuthPasswordFailure(r, userID)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitMagicLinkSend(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		email, err := extractReplayableEmail(r)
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
		email, err := extractReplayableEmail(r)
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

		if err := l.CheckResetPassword(r, grantSecret); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		err := next(w, r)
		switch {
		case err == nil:
			l.ResetResetPassword(r, grantSecret)
		case api.IsProblem(err, http.StatusUnauthorized, "unauthorized"):
			l.RecordResetPasswordFailure(r, grantSecret)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitLoginAttemptCompletion(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		attemptID := r.PathValue("id")
		if err := validateRateLimitAttemptID(attemptID); err != nil {
			return err
		}

		if err := l.CheckLoginAttemptCompletion(r, attemptID); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		err := next(w, r)
		switch {
		case err == nil:
			l.ResetLoginAttemptCompletion(r, attemptID)
		case api.IsProblem(err, http.StatusUnauthorized, "unauthorized"):
			l.RecordLoginAttemptCompletionFailure(r, attemptID)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitRecentAuthOAuthStart(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if err := validateRateLimitOAuthProvider(r.PathValue("provider")); err != nil {
			return err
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
	return l.RequestMiddleware(authRateLimitPurposeOAuthStart, l.oauthStart)(next)
}

func (l *AuthRateLimiter) OAuthCallbackMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return l.FailureMiddleware(authRateLimitPurposeOAuthCallback, l.oauthCallback)(next)
}

func (l *AuthRateLimiter) RequestMiddleware(purpose string, limiter *RateLimiter) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			key := l.ipKey(r, purpose)

			allowed, retryAfter := limiter.Allow(r.Context(), key)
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

			allowed, retryAfter := limiter.Peek(r.Context(), key)
			if !allowed {
				writeRateLimitExceeded(w, r, l.resolver.Resolve(r), retryAfter)

				return
			}

			recorder := &statusRecordingResponseWriter{ResponseWriter: w}
			next(recorder, r)

			if isFailedAuthOutcome(recorder.status, recorder.Header().Get("Location")) {
				limiter.Record(r.Context(), key)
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

func (l *AuthRateLimiter) checkRequest(r *http.Request, limiter *RateLimiter, keys ...string) error {
	allowed, retryAfter := limiter.Reserve(r.Context(), keys...)
	if !allowed {
		return rateLimitExceededError{retryAfter: retryAfter}
	}

	return nil
}

func (l *AuthRateLimiter) checkFailure(r *http.Request, limiter *RateLimiter, keys ...string) error {
	for _, key := range keys {
		allowed, retryAfter := limiter.Peek(r.Context(), key)
		if !allowed {
			return rateLimitExceededError{retryAfter: retryAfter}
		}
	}

	return nil
}

func (l *AuthRateLimiter) recordFailure(r *http.Request, limiter *RateLimiter, keys ...string) {
	for _, key := range keys {
		limiter.Record(r.Context(), key)
	}
}

func (l *AuthRateLimiter) resetIdentity(ctx context.Context, limiter *RateLimiter, purpose, identity string) {
	if identity == "" {
		return
	}

	limiter.Reset(ctx, purpose+":"+identity)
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
		api.WriteError(w, r, api.RateLimited("Too many authentication attempts. Try again later."))
	} else {
		http.Error(w, "Too many requests. Please try again later.", http.StatusTooManyRequests)
	}
}
