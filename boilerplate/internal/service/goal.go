package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
)

var (
	ErrGoalLimitReached     = errors.New("free plan goal limit reached")
	ErrInvalidStep          = errors.New("invalid step: must complete previous steps first")
	ErrGoalAlreadyCompleted = errors.New("goal already completed")
	ErrEntryIncomplete      = errors.New("cannot update incomplete entry")
	ErrUncompleteLatestOnly = errors.New("can only uncomplete the last completed step")
)

const (
	goalTotalSteps  = 100
	initialGoalStep = 0
	unlimitedGoals  = -1
)

type subscriptionReader interface {
	Subscription(ctx context.Context, userID string) (*model.Subscription, error)
}

type GoalService struct {
	repo                repository.GoalRepository
	entryRepo           repository.GoalEntryRepository
	subscriptionService subscriptionReader
}

func NewGoalService(
	repo repository.GoalRepository,
	entryRepo repository.GoalEntryRepository,
	subscriptionService subscriptionReader,
) *GoalService {
	return &GoalService{
		repo:                repo,
		entryRepo:           entryRepo,
		subscriptionService: subscriptionService,
	}
}

func (s *GoalService) Create(ctx context.Context, userID, title, description string) (*model.Goal, error) {
	subscription, err := s.subscriptionService.Subscription(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load subscription: %w", err)
	}

	// Check goal limit based on plan
	limit := subscription.GetGoalLimit()
	if limit != unlimitedGoals {
		count, err := s.repo.CountUserGoals(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("count active goals: %w", err)
		}

		if count >= limit {
			return nil, ErrGoalLimitReached
		}
	}

	now := time.Now()
	goal := &model.Goal{
		ID:          uuid.New().String(),
		UserID:      userID,
		Title:       title,
		Description: description,
		Status:      model.GoalStatusActive,
		CurrentStep: initialGoalStep,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	err = s.repo.Create(ctx, goal)
	if err != nil {
		return nil, fmt.Errorf("failed to create goal: %w", err)
	}

	// Create entries for every step in the goal.
	err = s.entryRepo.CreateEntries(ctx, goal.ID, goalTotalSteps)
	if err != nil {
		// Rollback: delete the goal if entries creation fails
		delErr := s.repo.Delete(ctx, userID, goal.ID)
		if delErr != nil {
			slog.ErrorContext(ctx, "failed to delete goal during rollback", "error", delErr, "goal_id", goal.ID)
		}

		return nil, fmt.Errorf("failed to create goal entries: %w", err)
	}

	return goal, nil
}

func (s *GoalService) Goals(ctx context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error) {
	goals, err := s.repo.Goals(ctx, userID, sortBy, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}

	return goals, nil
}

func (s *GoalService) GoalWithEntries(ctx context.Context, userID, goalID string) (*model.Goal, []*model.GoalEntry, error) {
	// TODO: We can remove these verify checks by just having a where clause of the user id in the SQL command in the repository layer so we do not need this at all. Go through the codebase as well so that we do not need anythhing like this
	// Verify ownership
	goal, err := s.repo.ByID(ctx, userID, goalID)
	if err != nil {
		return nil, nil, fmt.Errorf("get goal: %w", err)
	}

	entries, err := s.entryRepo.Entries(ctx, goalID)
	if err != nil {
		return nil, nil, fmt.Errorf("list goal entries: %w", err)
	}

	return goal, entries, nil
}

func (s *GoalService) Update(ctx context.Context, userID, goalID, title, description string) error {
	// TODO: We can remove these verify checks by just having a where clause of the user id in the SQL command in the repository layer so we do not need this at all. Go through the codebase as well so that we do not need anythhing like this
	// Verify ownership
	goal, err := s.repo.ByID(ctx, userID, goalID)
	if err != nil {
		return fmt.Errorf("get goal before update: %w", err)
	}

	goal.Title = title
	goal.Description = description
	goal.UpdatedAt = time.Now()

	if err := s.repo.Update(ctx, goal); err != nil {
		return fmt.Errorf("update goal: %w", err)
	}

	return nil
}

func (s *GoalService) CompleteEntry(ctx context.Context, userID, goalID string, step int) error {
	// TODO: We can remove these verify checks by just having a where clause of the user id in the SQL command in the repository layer so we do not need this at all. Go through the codebase as well so that we do not need anythhing like this
	// Verify ownership
	goal, err := s.repo.ByID(ctx, userID, goalID)
	if err != nil {
		return fmt.Errorf("get goal before completing entry: %w", err)
	}

	if goal.Status == model.GoalStatusCompleted {
		return ErrGoalAlreadyCompleted
	}

	if step != goal.CurrentStep+1 {
		return ErrInvalidStep
	}

	err = s.entryRepo.CompleteEntry(ctx, goalID, step)
	if err != nil {
		return fmt.Errorf("complete goal entry: %w", err)
	}

	goal.CurrentStep = step

	if step == goalTotalSteps {
		goal.Status = model.GoalStatusCompleted
	}

	goal.UpdatedAt = time.Now()

	if err := s.repo.Update(ctx, goal); err != nil {
		return fmt.Errorf("update goal after completing entry: %w", err)
	}

	return nil
}

func (s *GoalService) Delete(ctx context.Context, userID, goalID string) error {
	// TODO: We can remove these verify checks by just having a where clause of the user id in the SQL command in the repository layer so we do not need this at all. Go through the codebase as well so that we do not need anythhing like this
	// Verify ownership
	_, err := s.repo.ByID(ctx, userID, goalID)
	if err != nil {
		return fmt.Errorf("get goal before delete: %w", err)
	}

	if err := s.repo.Delete(ctx, userID, goalID); err != nil {
		return fmt.Errorf("delete goal: %w", err)
	}

	return nil
}

func (s *GoalService) UpdateEntry(ctx context.Context, goalID string, entry *model.GoalEntry) error {
	if !entry.Completed {
		return ErrEntryIncomplete
	}

	if err := s.entryRepo.UpdateEntry(ctx, goalID, entry.Step, entry.Note, entry.CompletedAt); err != nil {
		return fmt.Errorf("update goal entry: %w", err)
	}

	return nil
}

func (s *GoalService) UncompleteEntry(ctx context.Context, userID, goalID string, step int) error {
	// TODO: We can remove these verify checks by just having a where clause of the user id in the SQL command in the repository layer so we do not need this at all. Go through the codebase as well so that we do not need anythhing like this
	// Verify ownership
	goal, err := s.repo.ByID(ctx, userID, goalID)
	if err != nil {
		return fmt.Errorf("get goal before uncompleting entry: %w", err)
	}

	if step != goal.CurrentStep {
		return ErrUncompleteLatestOnly
	}

	err = s.entryRepo.UncompleteEntry(ctx, goalID, step)
	if err != nil {
		return fmt.Errorf("uncomplete goal entry: %w", err)
	}

	goal.CurrentStep = step - 1

	if goal.Status == model.GoalStatusCompleted {
		goal.Status = model.GoalStatusActive
	}

	goal.UpdatedAt = time.Now()

	if err := s.repo.Update(ctx, goal); err != nil {
		return fmt.Errorf("update goal after uncompleting entry: %w", err)
	}

	return nil
}
