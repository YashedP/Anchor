//nolint:ireturn // Generic typed keys intentionally return each key's concrete value type.
package ctxkeys

import (
	"context"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/model"
)

type Key[T any] string

const (
	RequestID Key[string] = "request_id"
	// Principal is the authenticated caller; the zero value is anonymous.
	Principal          Key[model.Principal] = "principal"
	RecentAuthVerified Key[bool]            = "recent_auth_verified"
	URLPath            Key[string]          = "url_path"
	Config             Key[*config.Config]  = "config"
	CSRFToken          Key[string]          = "csrf_token"
	Nonce              Key[string]          = "nonce"
)

func Set[T any](ctx context.Context, key Key[T], value T) context.Context {
	return context.WithValue(ctx, key, value)
}

func Get[T any](ctx context.Context, key Key[T]) T {
	value, _ := ctx.Value(key).(T)

	return value
}
