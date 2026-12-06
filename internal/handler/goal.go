package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type GoalHandler struct {
	goalService goalService
}

type goalService interface {
	ByID(ctx context.Context, userID, goalID string) (*model.Goal, error)
	Goals(ctx context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error)
	GoalWithEntries(ctx context.Context, userID, goalID string) (*model.Goal, []*model.GoalEntry, error)
	Entries(ctx context.Context, userID, goalID string) ([]*model.GoalEntry, error)
	Create(ctx context.Context, userID, title, description string) (*model.Goal, error)
	UpdateMetadata(ctx context.Context, userID, goalID, title, description string) (*model.Goal, error)
	Delete(ctx context.Context, userID, goalID string) error
	CompleteEntry(ctx context.Context, userID, goalID string, step int) (*model.Goal, error)
	UpdateEntry(ctx context.Context, userID, goalID string, entry *model.GoalEntry) error
	UncompleteEntry(ctx context.Context, userID, goalID string, step int) error
}

var _ goalService = (*service.GoalService)(nil)

func NewGoalHandler(goalService goalService) *GoalHandler {
	return &GoalHandler{
		goalService: goalService,
	}
}

type apiGoalRequest struct {
	Title       string `json:"title"       validate:"required"`
	Description string `json:"description"`
}

type apiGoalEntryRequest struct {
	Note        string          `json:"note"         validate:"required"`
	CompletedAt *timestamp.Time `json:"completed_at"`
}

type apiGoalPathRequest struct {
	ID string `json:"id" validate:"required,uuid4"`
}

type apiGoalEntryPathRequest struct {
	ID   string `json:"id"   validate:"required,uuid4"`
	Step string `json:"step" validate:"required"`
}

func (r apiGoalEntryPathRequest) Validate() error {
	step, err := strconv.Atoi(r.Step)
	if err != nil || step < 1 || step > 100 {
		return api.ValidationField("step", "Step must be an integer between 1 and 100.") //nolint:wrapcheck
	}

	return nil
}

func (r apiGoalEntryPathRequest) StepValue() int {
	step, _ := strconv.Atoi(r.Step)

	return step
}

type listGoalsRequest struct {
	Limit  int    `query:"limit"  validate:"min=1,max=100"`
	Cursor int    `query:"cursor" validate:"min=0"`
	Sort   string `query:"sort"   validate:"oneof=recent progress title"`
}

type goalsListResponse struct {
	Items      []*model.Goal `json:"items"`
	Limit      int           `json:"limit"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

type goalDetailResponse struct {
	Goal    *model.Goal        `json:"goal"`
	Entries []*model.GoalEntry `json:"entries"`
}

// APIGoals lists the current user's goals.
//
//	@Summary		List goals
//	@Description	Returns the authenticated user's goals sorted by recent, progress, or title.
//	@Tags			goals
//	@Produce		json
//	@Param			limit	query	int		false	"Page size"		default(25)		minimum(1)	maximum(100)
//	@Param			cursor	query	int		false	"Offset cursor"	default(0)		minimum(0)
//	@Param			sort	query	string	false	"Sort order"	default(recent)	Enums(recent,progress,title)
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Success		200	{object}	goalsListResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/goals [get]
func (h *GoalHandler) APIGoals(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	request := listGoalsRequest{
		Limit: api.DefaultLimit,
		Sort:  repository.GoalSortRecent,
	}

	if err := api.ParseQuery(r, &request); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(request); err != nil {
		return err //nolint:wrapcheck
	}

	fetchLimit := request.Limit + 1

	goals, err := h.goalService.Goals(r.Context(), userID, request.Sort, fetchLimit, request.Cursor)
	if err != nil {
		return mapGoalAPIError(err)
	}

	nextCursor := ""
	if len(goals) > request.Limit {
		nextCursor = strconv.Itoa(request.Cursor + request.Limit)
		goals = goals[:request.Limit]
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, goalsListResponse{
		Items:      goals,
		Limit:      request.Limit,
		NextCursor: nextCursor,
	})

	return nil
}

// APIGoal returns one goal with all entries.
//
//	@Summary		Get goal
//	@Description	Returns a goal and its 100 entries.
//	@Tags			goals
//	@Produce		json
//	@Param			id	path	string	true	"Goal ID"
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Success		200	{object}	goalDetailResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/goals/{id} [get]
func (h *GoalHandler) APIGoal(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	path := apiGoalPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	goal, entries, err := h.goalService.GoalWithEntries(r.Context(), userID, path.ID)
	if err != nil {
		return mapGoalAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, goalDetailResponse{
		Goal:    goal,
		Entries: entries,
	})

	return nil
}

// APICreate creates a goal.
//
//	@Summary		Create goal
//	@Description	Creates a goal for the authenticated user.
//	@Tags			goals
//	@Produce		json
//	@Param			request	body	apiGoalRequest	true	"Goal request"
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Success		201	{object}	model.Goal
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		409	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/goals [post]
func (h *GoalHandler) APICreate(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	var body apiGoalRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	goal, err := h.goalService.Create(r.Context(), userID, body.Title, body.Description)
	if err != nil {
		return mapGoalAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusCreated, goal)

	return nil
}

// APIUpdate updates a goal.
//
//	@Summary		Update goal
//	@Description	Updates a goal title and description with an RFC 7396 merge patch while preserving current status.
//	@Tags			goals
//	@Accept			application/merge-patch+json
//	@Produce		json
//	@Param			id		path	string			true	"Goal ID"
//	@Param			request	body	apiGoalRequest	true	"Goal merge patch"
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Success		200	{object}	goalDetailResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/goals/{id} [patch]
func (h *GoalHandler) APIUpdate(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	path := apiGoalPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	goal, err := h.goalService.ByID(r.Context(), userID, path.ID)
	if err != nil {
		return mapGoalAPIError(err)
	}

	goal, body, err := api.MergePatch[*model.Goal, apiGoalRequest](r, goal)
	if err != nil {
		return err
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	goal, err = h.goalService.UpdateMetadata(r.Context(), userID, goal.ID, goal.Title, goal.Description)
	if err != nil {
		return mapGoalAPIError(err)
	}

	entries, err := h.goalService.Entries(r.Context(), userID, path.ID)
	if err != nil {
		return mapGoalAPIError(err)
	}

	writeGoalDetail(w, r, goal, entries)

	return nil
}

// APIDelete deletes a goal.
//
//	@Summary		Delete goal
//	@Description	Deletes a goal owned by the authenticated user.
//	@Tags			goals
//	@Param			id	path	string	true	"Goal ID"
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/goals/{id} [delete]
func (h *GoalHandler) APIDelete(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	path := apiGoalPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.goalService.Delete(r.Context(), userID, path.ID); err != nil {
		return mapGoalAPIError(err)
	}

	api.WriteNoContent(w)

	return nil
}

// APICompleteEntry completes the next goal entry.
//
//	@Summary		Complete goal entry
//	@Description	Completes a goal entry by step and returns the updated goal with entries.
//	@Tags			goals
//	@Produce		json
//	@Param			id		path	string	true	"Goal ID"
//	@Param			step	path	int		true	"Entry step"
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Success		200	{object}	goalDetailResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/goals/{id}/entries/{step}/complete [post]
func (h *GoalHandler) APICompleteEntry(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	path := apiGoalEntryPathRequest{
		ID:   r.PathValue("id"),
		Step: r.PathValue("step"),
	}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	goal, err := h.goalService.CompleteEntry(r.Context(), userID, path.ID, path.StepValue())
	if err != nil {
		return mapGoalAPIError(err)
	}

	entries, err := h.goalService.Entries(r.Context(), userID, path.ID)
	if err != nil {
		return mapGoalAPIError(err)
	}

	writeGoalDetail(w, r, goal, entries)

	return nil
}

// APIUpdateEntry updates a completed goal entry.
//
//	@Summary		Update goal entry
//	@Description	Updates note and completed_at for a completed goal entry with an RFC 7396 merge patch. Requires Content-Type: application/merge-patch+json.
//	@Tags			goals
//	@Accept			application/merge-patch+json
//	@Produce		json
//	@Param			id		path	string				true	"Goal ID"
//	@Param			step	path	int					true	"Entry step"
//	@Param			request	body	apiGoalEntryRequest	true	"Entry merge patch"
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Success		200	{object}	goalDetailResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/goals/{id}/entries/{step} [patch]
func (h *GoalHandler) APIUpdateEntry(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	path := apiGoalEntryPathRequest{
		ID:   r.PathValue("id"),
		Step: r.PathValue("step"),
	}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	step := path.StepValue()

	goal, entries, err := h.goalService.GoalWithEntries(r.Context(), userID, path.ID)
	if err != nil {
		return mapGoalAPIError(err)
	}

	var entry *model.GoalEntry

	entryIndex := -1

	for i, candidate := range entries {
		if candidate.Step == step {
			entry = candidate
			entryIndex = i

			break
		}
	}

	if entry == nil {
		return mapGoalAPIError(repository.ErrGoalEntryNotFound)
	}

	entry, body, err := api.MergePatch[*model.GoalEntry, apiGoalEntryRequest](r, entry)
	if err != nil {
		return err
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.goalService.UpdateEntry(r.Context(), userID, path.ID, entry); err != nil {
		return mapGoalAPIError(err)
	}

	entries[entryIndex] = entry
	writeGoalDetail(w, r, goal, entries)

	return nil
}

// APIUncompleteEntry marks the latest completed goal entry incomplete.
//
//	@Summary		Uncomplete goal entry
//	@Description	Uncompletes the current completed entry.
//	@Tags			goals
//	@Produce		json
//	@Param			id		path	string	true	"Goal ID"
//	@Param			step	path	int		true	"Entry step"
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Success		204
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/goals/{id}/entries/{step} [delete]
func (h *GoalHandler) APIUncompleteEntry(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	path := apiGoalEntryPathRequest{
		ID:   r.PathValue("id"),
		Step: r.PathValue("step"),
	}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.goalService.UncompleteEntry(r.Context(), userID, path.ID, path.StepValue()); err != nil {
		return mapGoalAPIError(err)
	}

	api.WriteNoContent(w)

	return nil
}

func writeGoalDetail(w http.ResponseWriter, r *http.Request, goal *model.Goal, entries []*model.GoalEntry) {
	api.WriteJSON(r.Context(), w, http.StatusOK, goalDetailResponse{
		Goal:    goal,
		Entries: entries,
	})
}

func mapGoalAPIError(err error) error {
	switch {
	case errors.Is(err, repository.ErrGoalNotFound):
		return api.Error(http.StatusNotFound, "goal_not_found", "Goal not found", "The requested goal was not found.") //nolint:wrapcheck
	case errors.Is(err, repository.ErrGoalEntryNotFound):
		return api.Error(http.StatusNotFound, "entry_not_found", "Entry not found", "The requested goal entry was not found.") //nolint:wrapcheck
	case errors.Is(err, service.ErrGoalLimitReached):
		return api.Error(http.StatusUnprocessableEntity, "goal_limit_reached", "Goal limit reached", "Your current plan has reached its active goal limit.") //nolint:wrapcheck
	case errors.Is(err, service.ErrGoalCreationConflict):
		return api.Error(http.StatusConflict, "goal_creation_conflict", "Goal creation conflict", "Your subscription changed while creating the goal. Retry the request.") //nolint:wrapcheck
	case errors.Is(err, service.ErrInvalidStep):
		return api.Error(http.StatusUnprocessableEntity, "invalid_step", "Invalid step", "Complete goal entries in order.") //nolint:wrapcheck
	case errors.Is(err, service.ErrGoalAlreadyCompleted):
		return api.Error(http.StatusUnprocessableEntity, "goal_already_completed", "Goal already completed", "This goal is already completed.") //nolint:wrapcheck
	case errors.Is(err, service.ErrEntryIncomplete):
		return api.Error(http.StatusUnprocessableEntity, "entry_incomplete", "Entry incomplete", "Only completed entries can be updated.") //nolint:wrapcheck
	case errors.Is(err, service.ErrUncompleteLatestOnly):
		return api.Error(http.StatusUnprocessableEntity, "invalid_step", "Invalid step", "Only the latest completed entry can be uncompleted.") //nolint:wrapcheck
	default:
		return err
	}
}
