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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/logger/logtext"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

var ErrInvalidAutomationCursor = errors.New("invalid automation cursor")

const (
	automationCursorVersion = 1
	automationTierPaused    = 2
	cursorMoveNext          = "next"
	cursorMovePrevious      = "previous"
)

type AutomationListInput struct {
	Search              string
	State               model.AutomationState
	Status              model.AutomationStatus
	ResponseRequirement model.ResponseRequirement
	Urgency             model.Urgency
	ScheduleKind        model.ScheduleKind
	Sort                string
	Direction           string
	Limit               int
	Cursor              string
}

type AutomationListPage struct {
	Items          []*model.Automation
	Limit          int
	TotalCount     int
	PageStart      int
	NextCursor     string
	PreviousCursor string
}

type automationCursor struct {
	Version     int             `json:"v"`
	Move        string          `json:"move"`
	Fingerprint string          `json:"fingerprint"`
	PageStart   int             `json:"page_start"`
	Tier        int             `json:"tier,omitempty"`
	StateRank   int             `json:"state_rank,omitempty"`
	StatusRank  int             `json:"status_rank,omitempty"`
	NextDueAt   *timestamp.Time `json:"next_due_at,omitempty"`
	Name        string          `json:"name"`
	ID          string          `json:"id"`
}

func (s *AnchorService) Automations(
	ctx context.Context,
	userID string,
	input AutomationListInput,
) (*AutomationListPage, error) {
	fingerprint := automationListFingerprint(input)

	cursor, hasCursor, err := decodeAutomationCursor(input.Cursor, fingerprint)
	if err != nil {
		return nil, err
	}

	query := repository.AutomationListQuery{
		UserID:              userID,
		Search:              input.Search,
		State:               input.State,
		Status:              input.Status,
		ResponseRequirement: input.ResponseRequirement,
		Urgency:             input.Urgency,
		ScheduleKind:        input.ScheduleKind,
		Sort:                input.Sort,
		Direction:           input.Direction,
		Limit:               input.Limit,
	}

	pageStart := 0
	if hasCursor {
		pageStart = cursor.PageStart
		query.Backward = cursor.Move == cursorMovePrevious
		query.Boundary = &repository.AutomationListBoundary{
			Tier:       cursor.Tier,
			Name:       cursor.Name,
			ID:         cursor.ID,
			StateRank:  cursor.StateRank,
			StatusRank: cursor.StatusRank,
			NextDueAt:  cursor.NextDueAt,
		}
	}

	result, err := s.repo.Automations(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list automations: %w", err)
	}

	page := &AutomationListPage{
		Items:      result.Items,
		Limit:      input.Limit,
		TotalCount: result.Total,
		PageStart:  pageStart,
	}
	if len(result.Items) == 0 {
		return page, nil
	}

	if pageStart > 0 {
		previousStart := max(0, pageStart-input.Limit)

		page.PreviousCursor, err = encodeAutomationCursor(
			cursorMovePrevious,
			previousStart,
			result.Items[0],
			fingerprint,
		)
		if err != nil {
			return nil, err
		}
	}

	if pageStart+len(result.Items) < result.Total {
		page.NextCursor, err = encodeAutomationCursor(
			cursorMoveNext,
			pageStart+len(result.Items),
			result.Items[len(result.Items)-1],
			fingerprint,
		)
		if err != nil {
			return nil, err
		}
	}

	return page, nil
}

func automationListFingerprint(input AutomationListInput) string {
	value := strings.Join([]string{
		input.Search,
		string(input.State),
		string(input.Status),
		string(input.ResponseRequirement),
		string(input.Urgency),
		string(input.ScheduleKind),
		input.Sort,
		input.Direction,
		strconv.Itoa(input.Limit),
	}, "\x00")
	sum := sha256.Sum256([]byte(value))

	return hex.EncodeToString(sum[:16])
}

func decodeAutomationCursor(encoded, fingerprint string) (automationCursor, bool, error) {
	if encoded == "" {
		return automationCursor{}, false, nil
	}

	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return automationCursor{}, false, ErrInvalidAutomationCursor
	}

	var cursor automationCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return automationCursor{}, false, ErrInvalidAutomationCursor
	}

	if cursor.Version != automationCursorVersion ||
		(cursor.Move != cursorMoveNext && cursor.Move != cursorMovePrevious) ||
		cursor.Fingerprint != fingerprint ||
		cursor.PageStart < 0 ||
		cursor.Name == "" ||
		cursor.ID == "" {
		return automationCursor{}, false, ErrInvalidAutomationCursor
	}

	return cursor, true, nil
}

func encodeAutomationCursor(
	move string,
	pageStart int,
	automation *model.Automation,
	fingerprint string,
) (string, error) {
	cursor := automationCursor{
		Version:     automationCursorVersion,
		Move:        move,
		Fingerprint: fingerprint,
		PageStart:   pageStart,
		Tier:        automationListTier(automation),
		StateRank:   automationStateRank(automation),
		StatusRank:  automationStatusRank(automation),
		NextDueAt:   automation.NextDueAt,
		Name:        strings.ToLower(automation.Name),
		ID:          automation.ID,
	}

	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", fmt.Errorf("encode automation cursor: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func automationListTier(automation *model.Automation) int {
	switch {
	case automation.State == model.AutomationStateActive && automation.NextDueAt != nil:
		return 0
	case automation.State == model.AutomationStateActive:
		return 1
	default:
		return automationTierPaused
	}
}

func automationStateRank(automation *model.Automation) int {
	if automation.State == model.AutomationStateActive {
		return 0
	}

	return 1
}

func automationStatusRank(automation *model.Automation) int {
	switch automation.Status {
	case model.AutomationStatusActive:
		return 0
	case model.AutomationStatusEnded:
		return 1
	default:
		return automationTierPaused
	}
}

// bulkErrorUnexpected is the code of a bulk item that failed for no known reason.
const bulkErrorUnexpected = "automation_action_failed"

type BulkAutomationAction string

const (
	BulkAutomationPause  BulkAutomationAction = "pause"
	BulkAutomationResume BulkAutomationAction = "resume"
	BulkAutomationDelete BulkAutomationAction = "delete"
)

type BulkAutomationInput struct {
	Action        BulkAutomationAction
	AutomationIDs []string
}

func (s *AnchorService) BulkAutomationAction(
	ctx context.Context,
	userID string,
	input BulkAutomationInput,
) *model.BulkAutomationResponse {
	startedAt := time.Now()
	response := &model.BulkAutomationResponse{
		Results: make([]model.BulkAutomationResult, 0, len(input.AutomationIDs)),
	}

	logged := 0

	var refused bulkRefusals

	for _, automationID := range input.AutomationIDs {
		err := s.applyBulkAutomationAction(ctx, userID, automationID, input.Action)

		result := model.BulkAutomationResult{AutomationID: automationID, Status: "succeeded"}
		if err != nil {
			result.Status = "failed"
			result.ErrorCode, result.Message = bulkAutomationError(err)
			response.FailedCount++

			refused.add(result.ErrorCode, automationID)

			if logged < bulkFailureLines && bulkItemFailed(ctx, automationID, input.Action, result.ErrorCode, err) {
				logged++
			}
		} else {
			response.SucceededCount++
		}

		response.Results = append(response.Results, result)
	}

	refused.record(ctx, input.Action)
	slog.InfoContext(ctx, "Anchor automation bulk action completed",
		"action", input.Action,
		"requested_count", len(input.AutomationIDs),
		"succeeded_count", response.SucceededCount,
		"failed_count", response.FailedCount,
		"duration_ms", time.Since(startedAt).Milliseconds(),
	)

	return response
}

// bulkRefusals counts the items of one bulk action that failed, by the code its
// caller is given. There are six, so a request records at most six choices.
type bulkRefusals []bulkRefusal

type bulkRefusal struct {
	code, firstID string
	count         int
}

func (r *bulkRefusals) add(code, automationID string) {
	at := slices.IndexFunc(*r, func(known bulkRefusal) bool { return known.code == code })
	if at < 0 {
		*r = append(*r, bulkRefusal{code: code, firstID: automationID, count: 1})

		return
	}

	(*r)[at].count++
}

func (r *bulkRefusals) record(ctx context.Context, action BulkAutomationAction) {
	for _, refusal := range *r {
		decision.Record(ctx, decision.New(vocabulary.RequestRefused, "bulk_item_refused",
			decision.Int("count", refusal.count), decision.Name("error_code", refusal.code), decision.Name("action", string(action)),
			decision.ID("first_automation_id", knownID(refusal.firstID))))
	}
}

// knownID is an id a caller sent, or "invalid": it is their own text until a row
// was found.
func knownID(id string) string {
	if uuid.Validate(id) != nil {
		return "invalid"
	}

	return id
}

// bulkFailureLines is how many items of one bulk action get a line of their own.
// The summary counts them all.
const bulkFailureLines = 10

// bulkItemFailed logs an item that failed for a reason its caller is only told
// in general words, and reports whether it did. A refusal, such as an ended
// Automation, is in the answer.
func bulkItemFailed(ctx context.Context, automationID string, action BulkAutomationAction, code string, err error) bool {
	level := slog.LevelError

	switch {
	case interrupted(ctx):
		return false
	case errors.Is(err, ErrAutomationProviderCancel):
		level = slog.LevelWarn
	case code != bulkErrorUnexpected:
		return false
	}

	slog.Log(ctx, level, "Anchor automation bulk action failed for one",
		"automation_id", knownID(automationID), "action", action, "error_kind", workErrorKind(err), "error", logtext.Clean(err))

	return true
}

func (s *AnchorService) applyBulkAutomationAction(
	ctx context.Context,
	userID, automationID string,
	action BulkAutomationAction,
) error {
	if action == BulkAutomationDelete {
		return s.DeleteAutomation(ctx, userID, automationID)
	}

	automation, err := s.Automation(ctx, userID, automationID)
	if err != nil {
		return err
	}

	target := model.AutomationStateActive
	if action == BulkAutomationPause {
		target = model.AutomationStatePaused
	}

	if automation.State == target {
		return nil
	}

	automation.State = target
	_, err = s.UpdateAutomation(ctx, userID, automation)

	return err
}

func bulkAutomationError(err error) (string, string) {
	switch {
	case errors.Is(err, repository.ErrAutomationNotFound):
		return "not_found", "The Automation could not be found."
	case errors.Is(err, ErrInvalidAutomation):
		return "invalid_automation", "The Automation could not be updated."
	case errors.Is(err, ErrAutomationEnded):
		return "automation_ended", "Update the Automation schedule before changing its lifecycle state."
	case errors.Is(err, ErrDeliveryIntegrationRequired):
		return "delivery_integration_required", "Connect Pushover before resuming this Automation."
	case errors.Is(err, ErrAutomationProviderCancel):
		return "provider_cancellation_failed", "The Automation could not be deleted yet."
	default:
		return bulkErrorUnexpected, "The Automation action could not be completed."
	}
}
