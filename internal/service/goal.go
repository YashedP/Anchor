package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrGoalLimitReached     = errors.New("free plan goal limit reached")
	ErrGoalCreationConflict = errors.New("subscription changed while creating goal")
	ErrInvalidStep          = errors.New("invalid step: must complete previous steps first")
	ErrGoalAlreadyCompleted = errors.New("goal already completed")
	ErrEntryIncomplete      = errors.New("cannot update incomplete entry")
	ErrUncompleteLatestOnly = errors.New("can only uncomplete the last completed step")
)

const (
	goalTotalSteps  = 100
	initialGoalStep = 0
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

func (s *GoalService) ByID(ctx context.Context, userID, goalID string) (*model.Goal, error) {
	goal, err := s.repo.ByID(ctx, userID, goalID)
	if err != nil {
		return nil, fmt.Errorf("get goal: %w", err)
	}

	return goal, nil
}

func (s *GoalService) Create(ctx context.Context, userID, title, description string) (*model.Goal, error) {
	subscription, err := s.subscriptionService.Subscription(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load subscription: %w", err)
	}

	now := timestamp.Now()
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

	constraint := repository.GoalCreationConstraint{
		SubscriptionID: subscription.ID,
		PlanID:         subscription.PlanID,
		Status:         subscription.Status,
		Limit:          subscription.GetGoalLimit(),
	}

	err = s.repo.CreateWithEntriesWithinLimit(ctx, goal, goalTotalSteps, constraint)
	switch {
	case err == nil:
		return goal, nil
	case errors.Is(err, repository.ErrSubscriptionChanged):
		return nil, ErrGoalCreationConflict
	case errors.Is(err, repository.ErrGoalLimitReached):
		return nil, ErrGoalLimitReached
	default:
		return nil, fmt.Errorf("failed to create goal and entries: %w", err)
	}
}

func (s *GoalService) Goals(ctx context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error) {
	goals, err := s.repo.Goals(ctx, userID, sortBy, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}

	return goals, nil
}

func (s *GoalService) GoalWithEntries(ctx context.Context, userID, goalID string) (*model.Goal, []*model.GoalEntry, error) {
	goal, err := s.repo.ByID(ctx, userID, goalID)
	if err != nil {
		return nil, nil, fmt.Errorf("get goal: %w", err)
	}

	entries, err := s.entryRepo.Entries(ctx, userID, goalID)
	if err != nil {
		return nil, nil, fmt.Errorf("list goal entries: %w", err)
	}

	return goal, entries, nil
}

func (s *GoalService) Entries(ctx context.Context, userID, goalID string) ([]*model.GoalEntry, error) {
	entries, err := s.entryRepo.Entries(ctx, userID, goalID)
	if err != nil {
		return nil, fmt.Errorf("list goal entries: %w", err)
	}

	return entries, nil
}

func (s *GoalService) UpdateMetadata(
	ctx context.Context,
	userID, goalID, title, description string,
) (*model.Goal, error) {
	goal, err := s.repo.UpdateMetadata(ctx, userID, goalID, title, description)
	if err != nil {
		return nil, fmt.Errorf("update goal metadata: %w", err)
	}

	return goal, nil
}

func (s *GoalService) CompleteEntry(ctx context.Context, userID, goalID string, step int) (*model.Goal, error) {
	goal, err := s.repo.CompleteEntry(ctx, userID, goalID, step, goalTotalSteps)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrGoalAlreadyCompleted):
			return nil, ErrGoalAlreadyCompleted
		case errors.Is(err, repository.ErrGoalTransitionConflict):
			return nil, ErrInvalidStep
		}

		return nil, fmt.Errorf("complete goal entry: %w", err)
	}

	return goal, nil
}

func (s *GoalService) Delete(ctx context.Context, userID, goalID string) error {
	if err := s.repo.Delete(ctx, userID, goalID); err != nil {
		return fmt.Errorf("delete goal: %w", err)
	}

	return nil
}

func (s *GoalService) UpdateEntry(ctx context.Context, userID, goalID string, entry *model.GoalEntry) error {
	if !entry.Completed {
		return ErrEntryIncomplete
	}

	if err := s.entryRepo.UpdateEntry(ctx, userID, goalID, entry.Step, entry.Note, entry.CompletedAt); err != nil {
		return fmt.Errorf("update goal entry: %w", err)
	}

	return nil
}

func (s *GoalService) UncompleteEntry(ctx context.Context, userID, goalID string, step int) error {
	_, err := s.repo.UncompleteEntry(ctx, userID, goalID, step)
	if err != nil {
		if errors.Is(err, repository.ErrGoalTransitionConflict) {
			return ErrUncompleteLatestOnly
		}

		return fmt.Errorf("uncomplete goal entry: %w", err)
	}

	return nil
}
