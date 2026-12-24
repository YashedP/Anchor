package repository

import (
	"context"
	"log/slog"

	"github.com/YashedP/Anchor/internal/metrics"
	"github.com/YashedP/Anchor/internal/model"
)

// endedLinesPerChange is how many notifications one change of the owner's names in
// lines of their own. The change's decision has the count of all.
const endedLinesPerChange = 100

// NotificationsEnded counts the notifications that one change of the owner's ended
// together, and writes for each the line that one ended alone gets. fields are
// what else is known of them all, such as their rule.
func NotificationsEnded(
	ctx context.Context,
	userID string,
	notificationIDs []string,
	state model.NotificationState,
	reason metrics.EndReason,
	fields ...any,
) {
	metrics.NotificationsEnded(ctx, string(state), reason, len(notificationIDs))

	for _, id := range notificationIDs[:min(len(notificationIDs), endedLinesPerChange)] {
		slog.InfoContext(ctx, "Anchor notification ended",
			append([]any{"notification_id", id, "user_id", userID, "state", state, "reason", reason}, fields...)...)
	}
}
