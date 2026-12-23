package logger

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

type contextHandler struct {
	slog.Handler
}

var _ slog.Handler = contextHandler{}

func (h contextHandler) Handle(ctx context.Context, record slog.Record) error {
	requestID := ctxkeys.Get(ctx, ctxkeys.RequestID)
	principal := ctxkeys.Get(ctx, ctxkeys.Principal)
	userID := principal.Subject
	sessionID := principal.SessionID
	apiKeyID := principal.CredentialID

	if requestID == "" && userID == "" && sessionID == "" && apiKeyID == "" {
		return h.handle(ctx, record)
	}

	var attrs []slog.Attr

	present := recordAttributeKeys(record)

	if requestID != "" && !present["request_id"] {
		attrs = append(attrs, slog.String("request_id", requestID))
	}

	if userID != "" && !present["user_id"] {
		attrs = append(attrs, slog.String("user_id", userID))
	}

	if sessionID != "" && !present["session_id"] {
		attrs = append(attrs, slog.String("session_id", sessionID))
	}

	if apiKeyID != "" && !present["api_key_id"] {
		attrs = append(attrs, slog.String("api_key_id", apiKeyID))
	}

	if len(attrs) > 0 {
		record = record.Clone()
		record.AddAttrs(attrs...)
	}

	return h.handle(ctx, record)
}

func recordAttributeKeys(record slog.Record) map[string]bool {
	keys := make(map[string]bool, record.NumAttrs())
	record.Attrs(func(attr slog.Attr) bool {
		keys[attr.Key] = true

		return true
	})

	return keys
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{Handler: h.Handler.WithGroup(name)}
}

func (h contextHandler) handle(ctx context.Context, record slog.Record) error {
	if err := h.Handler.Handle(ctx, record); err != nil {
		return fmt.Errorf("handle contextual log record: %w", err)
	}

	return nil
}
