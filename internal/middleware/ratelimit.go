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
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/metrics"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

const (
	authRateLimitRequests         = 5
	authRateLimitWindow           = 15 * time.Minute
	authRateLimitMaxJSONBodyBytes = 1 << 20
	// refreshRateLimitFailures is higher than the other auth limits because
	// every browser behind one NAT may present a stale refresh cookie once,
	// to refresh or to log out.
	refreshRateLimitFailures = 20
	cleanupInterval          = 5 * time.Minute
	retentionWindows         = 2
)

const (
	authRateLimitPurposePassword         = "password"
	authRateLimitPurposeRecentPassword   = "recent_password"
	authRateLimitPurposeEmailChallenge   = "email_challenge"
	authRateLimitPurposeRecentEmail      = "recent_email_challenge"
	authRateLimitPurposeForgotPassword   = "forgot_password"
	authRateLimitPurposeEmailChange      = "email_change"
	authRateLimitPurposeResetPassword    = "reset_password"
	authRateLimitPurposeEmailCode        = "email_code"
	authRateLimitPurposeOAuthStart       = "oauth_start"
	authRateLimitPurposeOAuthCallback    = "oauth_callback"
	authRateLimitPurposeRecentOAuthStart = "recent_oauth_start"
	authRateLimitPurposeRefresh          = "refresh"
	authRateLimitPurposeUnmatchedLogout  = "unmatched_logout"
)

var (
	errMissingPasswordResetCookieReader = errors.New("missing password reset cookie reader")
	errMissingRefreshCookieReader       = errors.New("missing refresh-token cookie reader")
	errJSONObjectKeyNotString           = errors.New("json object key is not a string")
	errUnexpectedTrailingJSONToken      = errors.New("unexpected trailing json token")
)

// RateLimiter tracks request counts per IP address
type RateLimiter struct {
	mu       sync.RWMutex
	requests map[string][]time.Time
	name     string        // What it limits, for logs and traces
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

// newNamedRateLimiter is NewRateLimiter for one of the fixed purposes, which
// names the limiter on the line and span of a request it refuses.
func newNamedRateLimiter(name string, limit int) *RateLimiter {
	rl := NewRateLimiter(limit, authRateLimitWindow)
	rl.name = name

	return rl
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

// Refund removes the most recent request counted for key, for a request that
// was counted up front and turned out not to count.
func (rl *RateLimiter) Refund(key string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	validRequests := rl.validRequestsLocked(key, rl.now())
	if len(validRequests) == 0 {
		return
	}

	rl.requests[key] = validRequests[:len(validRequests)-1]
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
	resolver    clientIPResolver
	authCookies authCookieReader

	passwordLogin    *RateLimiter
	recentPassword   *RateLimiter
	emailChallenge   *RateLimiter
	recentEmail      *RateLimiter
	forgotPassword   *RateLimiter
	emailChange      *RateLimiter
	resetPassword    *RateLimiter
	emailCode        *RateLimiter
	oauthStart       *RateLimiter
	oauthCallback    *RateLimiter
	recentOAuthStart *RateLimiter
	refresh          *RateLimiter
	unmatchedLogout  *RateLimiter
}

// authCookieReader reads the credential cookies whose failures are limited and
// clears the OAuth state cookie when a callback is limited before its handler.
type authCookieReader interface {
	PasswordResetSecret(r *http.Request) (string, bool)
	RefreshToken(r *http.Request) (string, bool)
	ClearOAuthState(w http.ResponseWriter)
}

func NewAuthRateLimiter(resolver clientIPResolver, authCookies ...authCookieReader) *AuthRateLimiter {
	var cookies authCookieReader
	if len(authCookies) > 0 {
		cookies = authCookies[0]
	}

	return &AuthRateLimiter{
		resolver:         resolver,
		authCookies:      cookies,
		passwordLogin:    newNamedRateLimiter(authRateLimitPurposePassword, authRateLimitRequests),
		recentPassword:   newNamedRateLimiter(authRateLimitPurposeRecentPassword, authRateLimitRequests),
		emailChallenge:   newNamedRateLimiter(authRateLimitPurposeEmailChallenge, authRateLimitRequests),
		recentEmail:      newNamedRateLimiter(authRateLimitPurposeRecentEmail, authRateLimitRequests),
		forgotPassword:   newNamedRateLimiter(authRateLimitPurposeForgotPassword, authRateLimitRequests),
		emailChange:      newNamedRateLimiter(authRateLimitPurposeEmailChange, authRateLimitRequests),
		resetPassword:    newNamedRateLimiter(authRateLimitPurposeResetPassword, authRateLimitRequests),
		emailCode:        newNamedRateLimiter(authRateLimitPurposeEmailCode, authRateLimitRequests),
		oauthStart:       newNamedRateLimiter(authRateLimitPurposeOAuthStart, authRateLimitRequests),
		oauthCallback:    newNamedRateLimiter(authRateLimitPurposeOAuthCallback, authRateLimitRequests),
		recentOAuthStart: newNamedRateLimiter(authRateLimitPurposeRecentOAuthStart, authRateLimitRequests),
		refresh:          newNamedRateLimiter(authRateLimitPurposeRefresh, refreshRateLimitFailures),
		unmatchedLogout:  newNamedRateLimiter(authRateLimitPurposeUnmatchedLogout, refreshRateLimitFailures),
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

		// encoding/json prefers exact field-name matches but also accepts
		// case-insensitive matches. Keep rate-limit identity selection aligned
		// with the handler decoder so both layers charge the same email bucket.
		if key != "email" && !strings.EqualFold(key, "email") {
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

func validateRateLimitChallengeID(id string) error {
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

func RateLimitRecentAuthPassword(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return NewAuthRateLimiter(resolver).RequestMiddleware(authRateLimitPurposeRecentPassword, NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func RateLimitRecentEmailAuth(resolver clientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
	return NewAuthRateLimiter(resolver).RequestMiddleware(authRateLimitPurposeRecentEmail, NewRateLimiter(authRateLimitRequests, authRateLimitWindow))
}

func (l *AuthRateLimiter) CheckPasswordLogin(r *http.Request, email string) error {
	return l.checkFailure(r, l.passwordLogin, l.keys(r, authRateLimitPurposePassword, identityKey("email", email))...)
}

func (l *AuthRateLimiter) RecordPasswordLoginFailure(r *http.Request, email string) {
	l.recordFailure(r, l.passwordLogin, l.keys(r, authRateLimitPurposePassword, identityKey("email", email))...)
}

func (l *AuthRateLimiter) ResetPasswordLogin(r *http.Request, email string) {
	l.resetIdentity(l.passwordLogin, authRateLimitPurposePassword, identityKey("email", email))
}

func (l *AuthRateLimiter) CheckRecentAuthPassword(r *http.Request, userID string) error {
	return l.checkFailure(r, l.recentPassword, l.keys(r, authRateLimitPurposeRecentPassword, identityKey("user", userID))...)
}

func (l *AuthRateLimiter) RecordRecentAuthPasswordFailure(r *http.Request, userID string) {
	l.recordFailure(r, l.recentPassword, l.keys(r, authRateLimitPurposeRecentPassword, identityKey("user", userID))...)
}

func (l *AuthRateLimiter) ResetRecentAuthPassword(r *http.Request, userID string) {
	l.resetIdentity(l.recentPassword, authRateLimitPurposeRecentPassword, identityKey("user", userID))
}

func (l *AuthRateLimiter) CheckEmailChallengeSend(r *http.Request, email string) error {
	return l.checkRequest(r, l.emailChallenge, l.keys(r, authRateLimitPurposeEmailChallenge, identityKey("email", email))...)
}

func (l *AuthRateLimiter) CheckRecentEmailChallengeSend(r *http.Request, userID string) error {
	return l.checkRequest(r, l.recentEmail, l.keys(r, authRateLimitPurposeRecentEmail, identityKey("user", userID))...)
}

func (l *AuthRateLimiter) CheckForgotPasswordSend(r *http.Request, email string) error {
	return l.checkRequest(r, l.forgotPassword, l.keys(r, authRateLimitPurposeForgotPassword, identityKey("email", email))...)
}

func (l *AuthRateLimiter) CheckEmailChangeSend(r *http.Request, email string) error {
	return l.checkRequest(r, l.emailChange, l.keys(r, authRateLimitPurposeEmailChange, identityKey("email", email))...)
}

func (l *AuthRateLimiter) CheckResetPassword(r *http.Request, grantSecret string) error {
	return l.checkFailure(r, l.resetPassword, l.keys(r, authRateLimitPurposeResetPassword, identityKey("grant", grantSecret))...)
}

func (l *AuthRateLimiter) RecordResetPasswordFailure(r *http.Request, grantSecret string) {
	l.recordFailure(r, l.resetPassword, l.keys(r, authRateLimitPurposeResetPassword, identityKey("grant", grantSecret))...)
}

func (l *AuthRateLimiter) ResetResetPassword(r *http.Request, grantSecret string) {
	l.resetIdentity(l.resetPassword, authRateLimitPurposeResetPassword, identityKey("grant", grantSecret))
}

func (l *AuthRateLimiter) CheckEmailCodeVerification(r *http.Request, challengeID string) error {
	return l.checkFailure(r, l.emailCode, l.keys(r, authRateLimitPurposeEmailCode, identityKey("challenge", challengeID))...)
}

func (l *AuthRateLimiter) RecordEmailCodeVerificationFailure(r *http.Request, challengeID string) {
	l.recordFailure(r, l.emailCode, l.keys(r, authRateLimitPurposeEmailCode, identityKey("challenge", challengeID))...)
}

func (l *AuthRateLimiter) ResetEmailCodeVerification(r *http.Request, challengeID string) {
	l.resetIdentity(l.emailCode, authRateLimitPurposeEmailCode, identityKey("challenge", challengeID))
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
		userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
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

func (l *AuthRateLimiter) LimitEmailChallengeSend(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		email, err := extractReplayableEmail(r)
		if err != nil {
			return err
		}

		if err := l.CheckEmailChallengeSend(r, email); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		return next(w, r)
	}
}

func (l *AuthRateLimiter) LimitRecentEmailChallengeSend(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
		if err := l.CheckRecentEmailChallengeSend(r, userID); err != nil {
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

func (l *AuthRateLimiter) LimitEmailChangeSend(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		email, err := extractReplayableEmail(r)
		if err != nil {
			return err
		}

		if err := l.CheckEmailChangeSend(r, email); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		return next(w, r)
	}
}

func (l *AuthRateLimiter) LimitResetPassword(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if l.authCookies == nil {
			return errMissingPasswordResetCookieReader
		}

		grantSecret, ok := l.authCookies.PasswordResetSecret(r)
		if !ok {
			decision.Record(r.Context(), decision.New(decision.CredentialRejected, "reset_grant_missing"))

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

func (l *AuthRateLimiter) LimitEmailCodeVerification(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		challengeID := r.PathValue("id")
		if err := validateRateLimitChallengeID(challengeID); err != nil {
			return err
		}

		if err := l.CheckEmailCodeVerification(r, challengeID); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		err := next(w, r)
		switch {
		case err == nil:
			l.ResetEmailCodeVerification(r, challengeID)
		case api.IsProblem(err, http.StatusUnauthorized, "invalid_email_code"):
			l.RecordEmailCodeVerificationFailure(r, challengeID)
		}

		return err
	}
}

func (l *AuthRateLimiter) LimitRecentAuthOAuthStart(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if err := validateRateLimitOAuthProvider(r.PathValue("provider")); err != nil {
			return err
		}

		userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
		if err := l.CheckRecentAuthOAuthStart(r, userID); err != nil {
			l.WriteExceeded(w, r, err)

			return nil
		}

		return next(w, r)
	}
}

// LimitRefresh throttles invalid refresh tokens per client IP without ever
// blocking a valid one. It acts only after the handler has rejected a token
// the request actually presented: that failure is counted, and once the IP is
// over the limit the rejection becomes 429 with Retry-After instead of 401.
// Successful refreshes and requests without a refresh cookie never count.
func (l *AuthRateLimiter) LimitRefresh(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if l.authCookies == nil {
			return errMissingRefreshCookieReader
		}

		err := next(w, r)
		if !api.IsProblem(err, http.StatusUnauthorized, "invalid_refresh_token") {
			return err
		}

		if _, presented := l.authCookies.RefreshToken(r); !presented {
			return err
		}

		if limitErr := l.checkRequest(r, l.refresh, l.ipKey(r, authRateLimitPurposeRefresh)); limitErr != nil {
			l.WriteExceeded(w, r, limitErr)

			return nil
		}

		return err
	}
}

// LimitUnmatchedLogout counts a logout whose refresh-token cookie matched no
// session against the client IP. Once the IP is over the limit it writes 429
// with Retry-After and returns true; the caller has already ended nothing and
// cleared the auth cookies. A logout that ends a session is never counted, so
// a genuine credential is never limited.
func (l *AuthRateLimiter) LimitUnmatchedLogout(w http.ResponseWriter, r *http.Request) bool {
	if err := l.checkRequest(r, l.unmatchedLogout, l.ipKey(r, authRateLimitPurposeUnmatchedLogout)); err != nil {
		return l.WriteExceeded(w, r, err)
	}

	return false
}

func (l *AuthRateLimiter) OAuthStartMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return l.RequestMiddleware(authRateLimitPurposeOAuthStart, l.oauthStart)(next)
}

// OAuthCallbackMiddleware limits failed callbacks per client IP. A limited
// callback never reaches its handler, so the single-use OAuth state cookie is
// cleared here: every callback outcome ends the flow.
func (l *AuthRateLimiter) OAuthCallbackMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return l.failureMiddleware(authRateLimitPurposeOAuthCallback, l.oauthCallback, func(w http.ResponseWriter) {
		if l.authCookies != nil {
			l.authCookies.ClearOAuthState(w)
		}
	})(next)
}

func (l *AuthRateLimiter) RequestMiddleware(purpose string, limiter *RateLimiter) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			key := l.ipKey(r, purpose)

			allowed, retryAfter := limiter.Allow(key)
			if !allowed {
				writeRateLimitExceeded(w, r, l.resolver.Resolve(r), rateLimitExceededError{limiter: purpose, retryAfter: retryAfter})

				return
			}

			next(w, r)
		}
	}
}

// FailureMiddleware limits failed outcomes per client IP. Each request counts
// against the limit before the handler runs and the count is refunded when
// the handler succeeds, so a concurrent burst of slow requests cannot all pass
// the check before any of their failures is recorded.
func (l *AuthRateLimiter) FailureMiddleware(purpose string, limiter *RateLimiter) func(http.HandlerFunc) http.HandlerFunc {
	return l.failureMiddleware(purpose, limiter, nil)
}

func (l *AuthRateLimiter) WriteExceeded(w http.ResponseWriter, r *http.Request, err error) bool {
	var limitErr rateLimitExceededError
	if !errors.As(err, &limitErr) {
		return false
	}

	writeRateLimitExceeded(w, r, l.resolver.Resolve(r), limitErr)

	return true
}

// failureMiddleware is FailureMiddleware with a hook that runs before the 429
// is written for a request over the limit.
func (l *AuthRateLimiter) failureMiddleware(
	purpose string,
	limiter *RateLimiter,
	beforeLimited func(http.ResponseWriter),
) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			key := l.ipKey(r, purpose)

			allowed, retryAfter := limiter.Allow(key)
			if !allowed {
				if beforeLimited != nil {
					beforeLimited(w)
				}

				writeRateLimitExceeded(w, r, l.resolver.Resolve(r), rateLimitExceededError{limiter: purpose, retryAfter: retryAfter})

				return
			}

			recorder := &statusRecordingResponseWriter{ResponseWriter: w}
			next(recorder, r)

			if !isFailedAuthOutcome(recorder.status, recorder.Header().Get("Location")) {
				limiter.Refund(key)
			}
		}
	}
}

func (l *AuthRateLimiter) checkRequest(_ *http.Request, limiter *RateLimiter, keys ...string) error {
	allowed, retryAfter := limiter.Reserve(keys...)
	if !allowed {
		return rateLimitExceededError{limiter: limiter.name, retryAfter: retryAfter}
	}

	return nil
}

func (l *AuthRateLimiter) checkFailure(_ *http.Request, limiter *RateLimiter, keys ...string) error {
	for _, key := range keys {
		allowed, retryAfter := limiter.Peek(key)
		if !allowed {
			return rateLimitExceededError{limiter: limiter.name, retryAfter: retryAfter}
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
	limiter    string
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

// recordRateLimited counts and notes a refusal. The limiter's name is on the
// request's own line, so the note writes none.
func recordRateLimited(ctx context.Context, limiter string, retrySeconds int) {
	if limiter == "" {
		limiter = "unnamed" // One made with NewRateLimiter alone.
	}

	metrics.RateLimitRefused(ctx, limiter)
	decision.Record(ctx, decision.New(decision.Blocked, "rate_limited",
		decision.Name("limiter", limiter), decision.Int("retry_after_s", retrySeconds)).LoggedElsewhere())
}

func writeRateLimitExceeded(w http.ResponseWriter, r *http.Request, ip string, exceeded rateLimitExceededError) {
	retrySeconds := max(1, int(math.Ceil(exceeded.retryAfter.Seconds())))

	telemetry.RecordLimiter(r.Context(), exceeded.limiter)
	slog.WarnContext(r.Context(), "rate limit exceeded",
		append(routeAttributes(r), "remote_addr", ip, "limiter", exceeded.limiter, "retry_after_s", retrySeconds)...)
	recordRateLimited(r.Context(), exceeded.limiter, retrySeconds)

	w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))

	if IsAPIRequest(r) {
		api.WriteError(w, r, api.RateLimited("Too many authentication attempts. Try again later."))
	} else {
		telemetry.RecordProblem(r.Context(), "rate_limited")
		http.Error(w, "Too many requests. Please try again later.", http.StatusTooManyRequests)
	}
}
