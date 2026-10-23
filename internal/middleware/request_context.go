package middleware

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/telemetry"
)

const requestIDHeader = "X-Request-ID"

// RequestContext assigns server-owned correlation data to each request.
func RequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := uuid.NewString()
		w.Header().Set(requestIDHeader, requestID)

		ctx := ctxkeys.Set(r.Context(), ctxkeys.RequestID, requestID)
		ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Transport: telemetry.Transport{}})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
