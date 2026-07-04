//nolint:ireturn // Generic typed keys intentionally return each key's concrete value type.
package ctxkeys

import (
	"context"

	"github.com/YashedP/go-boilerplate/internal/config"
)

type Key[T any] string

const (
	RequestID Key[string] = "request_id"
	// SessionID identifies the server-side database session created during login.
	SessionID          Key[string]         = "session_id"
	UserID             Key[string]         = "user_id"
	RequiresOnboarding Key[bool]           = "requires_onboarding"
	RecentAuthVerified Key[bool]           = "recent_auth_verified"
	URLPath            Key[string]         = "url_path"
	Config             Key[*config.Config] = "config"
	CSRFToken          Key[string]         = "csrf_token"
	Nonce              Key[string]         = "nonce"
)

func Set[T any](ctx context.Context, key Key[T], value T) context.Context {
	return context.WithValue(ctx, key, value)
}

func Get[T any](ctx context.Context, key Key[T]) T {
	value, _ := ctx.Value(key).(T)

	return value
}
