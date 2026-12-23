package payment

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/stripe/stripe-go/v85"

	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
)

// stripeLogger sends the Stripe package's own messages through slog. Without it
// they are plain text on stderr, with no service and no trace.
type stripeLogger struct{}

var _ stripe.ContextLeveledLoggerInterface = stripeLogger{}

// Errorf is a failure the package also returns, so the caller's line about it is
// the one that counts. This one is for debugging.
func (stripeLogger) Errorf(ctx context.Context, format string, values ...any) {
	slog.DebugContext(ctx, "stripe package error", "detail", stripeDetail(format, values))
}

// Warnf is something the package handled by itself, above all a retry.
func (stripeLogger) Warnf(ctx context.Context, format string, values ...any) {
	slog.WarnContext(ctx, "stripe package warning", "detail", stripeDetail(format, values))
}

// Infof and Debugf name every request, which its span already does.
func (stripeLogger) Infof(context.Context, string, ...any) {}

func (stripeLogger) Debugf(context.Context, string, ...any) {}

func stripeDetail(format string, values []any) string {
	return logtext.Text(fmt.Sprintf(format, values...))
}
