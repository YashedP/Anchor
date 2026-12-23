package middleware

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/telemetry"
)

// The limiters' names on the line and span of a request they refuse.
const (
	limiterReminderManagement = "reminder_management"
	limiterResponseLink       = "response_link"
	limiterReceiptCallback    = "receipt_callback"
	limiterOwnerAction        = "owner_action"
)

// AnchorRateLimiter provides separate abuse boundaries for public capabilities,
// unsigned provider callbacks, and owner changes to schedules and Reminders.
// Routes that send notifications have no limit here: applications often share
// one owner and IP address, and a burst must not block an emergency alert.
type AnchorRateLimiter struct {
	resolver clientIPResolver
	response *RateLimiter
	callback *RateLimiter
	owner    *RateLimiter
	reminder *RateLimiter
}

func NewAnchorRateLimiter(resolver clientIPResolver) *AnchorRateLimiter {
	return &AnchorRateLimiter{
		resolver: resolver,
		response: NewRateLimiter(20, 15*time.Minute),
		callback: NewRateLimiter(30, 15*time.Minute),
		owner:    NewRateLimiter(10, 15*time.Minute),
		reminder: NewRateLimiter(120, 15*time.Minute),
	}
}

func (l *AnchorRateLimiter) LimitReminderManagement(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		allowed, _ := l.reminder.Reserve("user:" + ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject)
		if !allowed {
			telemetry.RecordLimiter(r.Context(), limiterReminderManagement)

			return api.RateLimited("Too many Reminder changes. Try again later.")
		}

		return next(w, r)
	}
}

func (l *AnchorRateLimiter) LimitResponse(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		tokenHash := sha256.Sum256([]byte(r.Header.Get("X-Anchor-Response-Token")))
		allowed, _ := l.response.Reserve(
			"ip:"+l.resolver.Resolve(r),
			"notification:"+r.PathValue("notification_public_id"),
			"token_hash:"+hex.EncodeToString(tokenHash[:]),
		)
		if !allowed {
			telemetry.RecordLimiter(r.Context(), limiterResponseLink)

			return api.RateLimited("Too many response-link attempts. Try again later.")
		}

		return next(w, r)
	}
}

func (l *AnchorRateLimiter) LimitCallback(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		allowed, _ := l.callback.Reserve(
			"ip:"+l.resolver.Resolve(r),
			"delivery:"+r.PathValue("delivery_public_id"),
		)
		if !allowed {
			telemetry.RecordLimiter(r.Context(), limiterReceiptCallback)

			return api.RateLimited("Too many callback attempts. Try again later.")
		}

		return next(w, r)
	}
}

func (l *AnchorRateLimiter) LimitOwnerAction(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		allowed, _ := l.owner.Reserve(
			"ip:"+l.resolver.Resolve(r),
			"user:"+ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject,
			"path:"+r.URL.Path,
		)
		if !allowed {
			telemetry.RecordLimiter(r.Context(), limiterOwnerAction)

			return api.RateLimited("Too many notification actions. Try again later.")
		}

		return next(w, r)
	}
}
