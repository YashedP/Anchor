package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

var ErrInvalidNotificationCursor = errors.New("invalid notification cursor")

const notificationCursorVersion = 1

type NotificationListInput struct {
	Search              string
	StatusGroup         string
	State               model.NotificationState
	Origin              model.NotificationOrigin
	ResponseRequirement model.ResponseRequirement
	Urgency             model.Urgency
	AutomationID        string
	ReminderID          string
	DueFrom             string
	DueTo               string
	ResolvedFrom        string
	ResolvedTo          string
	Sort                string
	Direction           string
	Limit               int
	Cursor              string
}

type NotificationListPage struct {
	Items          []*model.Notification
	Limit          int
	TotalCount     int
	PageStart      int
	NextCursor     string
	PreviousCursor string
}

type notificationCursor struct {
	Version     int            `json:"v"`
	Move        string         `json:"move"`
	Fingerprint string         `json:"fingerprint"`
	PageStart   int            `json:"page_start"`
	PrimaryAt   timestamp.Time `json:"primary_at"`
	DueAt       timestamp.Time `json:"due_at"`
	Title       string         `json:"title"`
	State       string         `json:"state"`
	ID          string         `json:"id"`
}

func (s *AnchorService) Notifications(
	ctx context.Context,
	userID string,
	input NotificationListInput,
) (*NotificationListPage, error) {
	startedAt := time.Now()
	fingerprint := notificationListFingerprint(input)

	cursor, hasCursor, err := decodeNotificationCursor(input.Cursor, fingerprint)
	if err != nil {
		return nil, err
	}

	query := repository.NotificationListQuery{
		UserID:              userID,
		Search:              input.Search,
		StatusGroup:         input.StatusGroup,
		State:               input.State,
		Origin:              input.Origin,
		ResponseRequirement: input.ResponseRequirement,
		Urgency:             input.Urgency,
		AutomationID:        input.AutomationID,
		ReminderID:          input.ReminderID,
		Sort:                input.Sort,
		Direction:           input.Direction,
		Limit:               input.Limit,
	}

	if input.DueFrom != "" || input.DueTo != "" || input.ResolvedFrom != "" || input.ResolvedTo != "" {
		settings, settingsErr := s.repo.Settings(ctx, userID)
		if settingsErr != nil {
			return nil, fmt.Errorf("load settings for notification dates: %w", settingsErr)
		}

		location, locationErr := time.LoadLocation(settings.HomeTimezone)
		if locationErr != nil {
			return nil, fmt.Errorf("load notification list timezone: %w", locationErr)
		}

		query.DueFrom, query.DueTo, err = notificationDateRange(input.DueFrom, input.DueTo, location)
		if err != nil {
			return nil, err
		}

		query.ResolvedFrom, query.ResolvedTo, err = notificationDateRange(input.ResolvedFrom, input.ResolvedTo, location)
		if err != nil {
			return nil, err
		}
	}

	pageStart := 0
	if hasCursor {
		pageStart = cursor.PageStart
		query.Backward = cursor.Move == cursorMovePrevious
		query.Boundary = &repository.NotificationListBoundary{
			PrimaryAt: cursor.PrimaryAt,
			DueAt:     cursor.DueAt,
			Title:     cursor.Title,
			State:     cursor.State,
			ID:        cursor.ID,
		}
	}

	result, err := s.repo.Notifications(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}

	page := &NotificationListPage{
		Items:      result.Items,
		Limit:      input.Limit,
		TotalCount: result.Total,
		PageStart:  pageStart,
	}
	if len(result.Items) == 0 {
		logNotificationList(ctx, input.StatusGroup, 0, startedAt)

		return page, nil
	}

	if pageStart > 0 {
		page.PreviousCursor, err = encodeNotificationCursor(
			cursorMovePrevious,
			max(0, pageStart-input.Limit),
			result.Items[0],
			input.Sort,
			fingerprint,
		)
		if err != nil {
			return nil, err
		}
	}

	if pageStart+len(result.Items) < result.Total {
		page.NextCursor, err = encodeNotificationCursor(
			cursorMoveNext,
			pageStart+len(result.Items),
			result.Items[len(result.Items)-1],
			input.Sort,
			fingerprint,
		)
		if err != nil {
			return nil, err
		}
	}

	logNotificationList(ctx, input.StatusGroup, len(result.Items), startedAt)

	return page, nil
}

func logNotificationList(ctx context.Context, statusGroup string, resultCount int, startedAt time.Time) {
	noteWork(ctx, attribute.Int("anchor.result_count", resultCount))
	// The request line already says that and how fast the list was read.
	slog.DebugContext(ctx, "Anchor notifications listed",
		"status_group", statusGroup,
		"result_count", resultCount,
		"duration_ms", time.Since(startedAt).Milliseconds(),
	)
}

func notificationDateRange(from, to string, location *time.Location) (*timestamp.Time, *timestamp.Time, error) {
	var fromAt, toAt *timestamp.Time

	if from != "" {
		parsed, err := time.ParseInLocation(time.DateOnly, from, location)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: invalid start date", ErrInvalidNotification)
		}

		fromAt = timestamp.Ptr(parsed)
	}

	if to != "" {
		parsed, err := time.ParseInLocation(time.DateOnly, to, location)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: invalid end date", ErrInvalidNotification)
		}

		toAt = timestamp.Ptr(parsed.AddDate(0, 0, 1))
	}

	return fromAt, toAt, nil
}

func notificationListFingerprint(input NotificationListInput) string {
	value := strings.Join([]string{
		input.Search,
		input.StatusGroup,
		string(input.State),
		string(input.Origin),
		string(input.ResponseRequirement),
		string(input.Urgency),
		input.AutomationID,
		input.ReminderID,
		input.DueFrom,
		input.DueTo,
		input.ResolvedFrom,
		input.ResolvedTo,
		input.Sort,
		input.Direction,
		strconv.Itoa(input.Limit),
	}, "\x00")
	sum := sha256.Sum256([]byte(value))

	return hex.EncodeToString(sum[:16])
}

func decodeNotificationCursor(encoded, fingerprint string) (notificationCursor, bool, error) {
	if encoded == "" {
		return notificationCursor{}, false, nil
	}

	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return notificationCursor{}, false, ErrInvalidNotificationCursor
	}

	var cursor notificationCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return notificationCursor{}, false, ErrInvalidNotificationCursor
	}

	if cursor.Version != notificationCursorVersion ||
		(cursor.Move != cursorMoveNext && cursor.Move != cursorMovePrevious) ||
		cursor.Fingerprint != fingerprint ||
		cursor.PageStart < 0 ||
		cursor.Title == "" ||
		cursor.State == "" ||
		cursor.ID == "" ||
		cursor.PrimaryAt.IsZero() ||
		cursor.DueAt.IsZero() {
		return notificationCursor{}, false, ErrInvalidNotificationCursor
	}

	return cursor, true, nil
}

func encodeNotificationCursor(
	move string,
	pageStart int,
	notification *model.Notification,
	sortBy string,
	fingerprint string,
) (string, error) {
	cursor := notificationCursor{
		Version:     notificationCursorVersion,
		Move:        move,
		Fingerprint: fingerprint,
		PageStart:   pageStart,
		PrimaryAt:   notificationListPrimaryAt(notification, sortBy),
		DueAt:       notification.DueAt,
		Title:       strings.ToLower(notification.Title),
		State:       string(notification.State),
		ID:          notification.ID,
	}

	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", fmt.Errorf("encode notification cursor: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func notificationListPrimaryAt(notification *model.Notification, sortBy string) timestamp.Time {
	switch sortBy {
	case "next_action":
		if notification.SnoozedUntil != nil {
			return *notification.SnoozedUntil
		}

		if notification.NextPromptAt != nil {
			return *notification.NextPromptAt
		}

		return notification.DueAt
	case sortDueAt:
		return notification.DueAt
	default:
		return notification.StateChangedAt
	}
}
