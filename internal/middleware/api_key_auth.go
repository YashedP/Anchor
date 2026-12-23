package middleware

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/metrics"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/ratelimit"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

const bearerScheme = "Bearer"

// The API-key rate limiters' names on the line and span of a request they refuse.
const (
	limiterPerKey    = "api_key_per_key"
	limiterPerUser   = "api_key_per_user"
	limiterFailedIP  = "api_key_failed_ip"
	limiterFailedKey = "api_key_failed_key"
)

var (
	errDuplicateAuthorization = errors.New("duplicate authorization headers")
	errMalformedBearer        = errors.New("malformed bearer token")
)

type apiKeyAuthenticator interface {
	Authenticate(ctx context.Context, input service.APIKeyAuthenticationInput) (*model.APIKey, error)
}

type APIKeyRateLimiters struct {
	PerKey    ratelimit.Limiter
	PerUser   ratelimit.Limiter
	FailedIP  ratelimit.Limiter
	FailedKey ratelimit.Limiter
}

// BearerRoutePolicy reports which routes exist and which accept bearer credentials.
type BearerRoutePolicy interface {
	Exists(method, path string) bool
	AllowsBearer(method, path string) bool
}

var _ apiKeyAuthenticator = (*service.APIKeyService)(nil)

func APIKeyAuthMiddleware(
	apiKeyService apiKeyAuthenticator,
	apiKeyPrefix string,
	resolver clientIPResolver,
	limiters APIKeyRateLimiters,
	routePolicy BearerRoutePolicy,
) func(http.Handler) http.Handler {
	requireAPIKeyAuthDependencies(apiKeyService, apiKeyPrefix, resolver, limiters, routePolicy)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			request, responseWritten := authenticateAPIKeyRequest(
				w,
				r,
				apiKeyService,
				apiKeyPrefix,
				resolver,
				limiters,
				routePolicy,
			)
			if responseWritten {
				return
			}

			next.ServeHTTP(w, request)
		})
	}
}

func requireAPIKeyAuthDependencies(
	apiKeyService apiKeyAuthenticator,
	apiKeyPrefix string,
	resolver clientIPResolver,
	limiters APIKeyRateLimiters,
	routePolicy BearerRoutePolicy,
) {
	if apiKeyService == nil {
		panic("api key auth middleware requires api key service")
	}

	if strings.TrimSpace(apiKeyPrefix) == "" {
		panic("api key auth middleware requires api key prefix")
	}

	if resolver == nil {
		panic("api key auth middleware requires client IP resolver")
	}

	if routePolicy == nil {
		panic("api key auth middleware requires route policy")
	}

	if limiters.PerKey == nil || limiters.PerUser == nil || limiters.FailedIP == nil || limiters.FailedKey == nil {
		panic("api key auth middleware requires all API-key rate limiters")
	}
}

func authenticateAPIKeyRequest(
	w http.ResponseWriter,
	r *http.Request,
	apiKeyService apiKeyAuthenticator,
	apiKeyPrefix string,
	resolver clientIPResolver,
	limiters APIKeyRateLimiters,
	routePolicy BearerRoutePolicy,
) (*http.Request, bool) {
	// Public discovery documents ignore credentials: a client that sends an
	// Authorization header everywhere still receives them.
	if isWellKnownPath(r) {
		return r, false
	}

	rawBearer, hasBearer, bearerErr := bearerCredential(r)
	if !hasBearer {
		return r, false
	}

	if !routeExists(routePolicy, r.Method, r.URL.Path) {
		return r, false
	}

	if !routeAllowsBearer(routePolicy, r.Method, r.URL.Path) {
		writeBearerNotAllowed(w, r)

		return r, true
	}

	ip := resolver.Resolve(r)
	if bearerErr != nil {
		refuseAPIKey(r, decision.New(decision.CredentialRejected, "bearer_malformed"))

		if !recordFailedAuthAttempt(w, r, limiters.FailedIP, limiterFailedIP, "ip:"+ip) {
			return r, true
		}

		writeBearerUnauthorized(w, r, "The bearer token is malformed.")

		return r, true
	}

	return authenticateAPIKeyCredential(w, r, rawBearer, ip, apiKeyService, apiKeyPrefix, limiters)
}

func routeExists(policy BearerRoutePolicy, method, path string) bool {
	return policy.Exists(method, path)
}

func routeAllowsBearer(policy BearerRoutePolicy, method, path string) bool {
	return policy.AllowsBearer(method, path)
}

func authenticateAPIKeyCredential(
	w http.ResponseWriter,
	r *http.Request,
	rawBearer string,
	ip string,
	apiKeyService apiKeyAuthenticator,
	apiKeyPrefix string,
	limiters APIKeyRateLimiters,
) (*http.Request, bool) {
	keyID := service.APIKeyIDFromRaw(rawBearer, apiKeyPrefix)
	if keyID == "" {
		refuseAPIKey(r, decision.New(decision.CredentialRejected, "api_key_malformed"))

		if !recordFailedAuthAttempt(w, r, limiters.FailedIP, limiterFailedIP, "ip:"+ip) {
			return r, true
		}

		writeBearerUnauthorized(w, r, "The bearer token is invalid.")

		return r, true
	}

	key, err := apiKeyService.Authenticate(r.Context(), service.APIKeyAuthenticationInput{
		RawKey:    rawBearer,
		IPAddress: ip,
		UserAgent: r.UserAgent(),
	})
	if err != nil {
		handleAPIKeyAuthenticationError(w, r, err, ip, keyID, limiters)

		return r, true
	}

	principal := model.Principal{
		Subject:      key.UserID,
		Kind:         model.CredentialKindAPIKey,
		CredentialID: key.ID,
		Scopes:       key.Actions,
	}
	// Before the rate limits, so a refused request's trace names its caller too.
	tracePrincipal(r.Context(), principal)
	metrics.AuthAttempt(r.Context(), metrics.AuthAPIKey, metrics.AuthOK)

	if !enforceAuthenticatedRateLimit(w, r, limiters.PerKey, limiterPerKey, "key:"+key.ID) ||
		!enforceAuthenticatedRateLimit(w, r, limiters.PerUser, limiterPerUser, "user:"+key.UserID) {
		return r, true
	}

	return r.WithContext(ctxkeys.Set(r.Context(), ctxkeys.Principal, principal)), false
}

func handleAPIKeyAuthenticationError(w http.ResponseWriter, r *http.Request, err error, ip, keyID string, limiters APIKeyRateLimiters) {
	if isInvalidAPIKeyError(err) {
		refuseAPIKey(r, apiKeyRefusal(err, keyID, ip))

		if !recordFailedAuthAttempt(w, r, limiters.FailedIP, limiterFailedIP, "ip:"+ip) {
			return
		}

		if keyID != "" && !recordFailedAuthAttempt(w, r, limiters.FailedKey, limiterFailedKey, "key:"+keyID) {
			return
		}

		writeBearerUnauthorized(w, r, "The bearer token is invalid.")

		return
	}

	metrics.AuthAttempt(r.Context(), metrics.AuthAPIKey, metrics.AuthFailed)
	api.WriteError(w, r, fmt.Errorf("authenticate api key: %w", err))
}

func refuseAPIKey(r *http.Request, note decision.Note) {
	decision.Record(r.Context(), note)
	metrics.AuthAttempt(r.Context(), metrics.AuthAPIKey, metrics.AuthRefused)
}

// apiKeyRefusal says why a key was not accepted. The answer is invalid_token for
// every cause. keyID is the public part of the key, which finds its row. A key id
// nobody has and a wrong secret are one reason on purpose: a line that told them
// apart would confirm the ids someone guesses. Every cause has the same two facts,
// so that recording it costs the same.
func apiKeyRefusal(err error, keyID, address string) decision.Note {
	facts := []decision.Fact{decision.ID("key_id", keyID), decision.ID("address", address)}

	switch {
	case errors.Is(err, service.ErrAPIKeyMalformed):
		return decision.New(decision.CredentialRejected, "api_key_malformed", facts...)
	case errors.Is(err, service.ErrAPIKeyRevoked):
		return decision.New(decision.CredentialRejected, "api_key_revoked", facts...)
	case errors.Is(err, service.ErrAPIKeyExpired):
		return decision.New(decision.CredentialRejected, "api_key_expired", facts...)
	case errors.Is(err, service.ErrAPIKeySuspended):
		return decision.New(decision.CredentialRejected, "api_key_suspended", facts...)
	case errors.Is(err, service.ErrAPIKeyNotYetValid):
		return decision.New(decision.CredentialRejected, "api_key_not_yet_valid", facts...)
	case errors.Is(err, service.ErrAPIKeyIPNotAllowed):
		return decision.New(decision.CredentialRejected, "api_key_address_not_allowed", facts...)
	default:
		return decision.New(decision.CredentialRejected, "api_key_not_recognised", facts...)
	}
}

func bearerCredential(r *http.Request) (string, bool, error) {
	values := r.Header.Values("Authorization")
	if len(values) == 0 {
		return "", false, nil
	}

	var rawBearer string

	for _, rawValue := range values {
		value := strings.TrimSpace(rawValue)
		if value == "" {
			continue
		}

		parts := strings.Fields(value)
		if len(parts) == 0 || !strings.EqualFold(parts[0], bearerScheme) {
			continue
		}

		if rawBearer != "" {
			return "", true, errDuplicateAuthorization
		}

		if len(parts) != 2 || parts[1] == "" {
			return "", true, errMalformedBearer
		}

		rawBearer = parts[1]
	}

	if rawBearer == "" {
		return "", false, nil
	}

	return rawBearer, true, nil
}

func isInvalidAPIKeyError(err error) bool {
	return errors.Is(err, service.ErrAPIKeyInvalid) ||
		errors.Is(err, service.ErrAPIKeyMalformed) ||
		errors.Is(err, service.ErrAPIKeyRevoked) ||
		errors.Is(err, service.ErrAPIKeyExpired) ||
		errors.Is(err, service.ErrAPIKeySuspended) ||
		errors.Is(err, service.ErrAPIKeyNotYetValid) ||
		errors.Is(err, service.ErrAPIKeyIPNotAllowed)
}

func recordFailedAuthAttempt(w http.ResponseWriter, r *http.Request, limiter ratelimit.Limiter, name, key string) bool {
	result := limiter.Allow(r.Context(), key)
	if result.Allowed {
		return true
	}

	writeRateLimited(w, r, name, result)

	return false
}

func enforceAuthenticatedRateLimit(w http.ResponseWriter, r *http.Request, limiter ratelimit.Limiter, name, key string) bool {
	result := limiter.Allow(r.Context(), key)
	writeRateLimitHeaders(w, result)

	if result.Allowed {
		return true
	}

	writeRateLimited(w, r, name, result)

	return false
}

func writeRateLimited(w http.ResponseWriter, r *http.Request, limiter string, result ratelimit.Result) {
	telemetry.RecordLimiter(r.Context(), limiter)
	writeRateLimitHeaders(w, result)
	retryAfter := max(1, int(math.Ceil(result.ResetAfter.Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	recordRateLimited(r.Context(), limiter, retryAfter)
	api.WriteError(w, r, api.RateLimited("Too many API key requests. Try again later."))
}

func writeRateLimitHeaders(w http.ResponseWriter, result ratelimit.Result) {
	if result.Limit <= 0 {
		return
	}

	reset := max(1, int(math.Ceil(result.ResetAfter.Seconds())))
	w.Header().Set("Ratelimit-Limit", strconv.Itoa(result.Limit))
	w.Header().Set("Ratelimit-Remaining", strconv.Itoa(max(0, result.Remaining)))
	w.Header().Set("Ratelimit-Reset", strconv.Itoa(reset))
}

func writeBearerUnauthorized(w http.ResponseWriter, r *http.Request, detail string) {
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	api.WriteError(w, r, api.Error(http.StatusUnauthorized, "invalid_token", "Invalid token", detail))
}

func writeBearerNotAllowed(w http.ResponseWriter, r *http.Request) {
	api.WriteError(w, r, api.Error(
		http.StatusForbidden,
		"api_key_not_allowed",
		"API key not allowed",
		"API keys are not accepted for this endpoint.",
	))
}
