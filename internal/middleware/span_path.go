package middleware

import (
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/Anchor/internal/api"
)

// HideSpanPath records the route pattern instead of the raw path on the
// request's span. Use it as the last, outermost, wrapper of a route whose path
// holds a credential under a name other than {token}, which
// telemetry.RouteMiddleware already covers.
func HideSpanPath(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("url.path", patternPath(r.Pattern)))

		return next(w, r)
	}
}
