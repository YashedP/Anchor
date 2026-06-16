package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
)

func TestGoalUpdatePreservesStatus(t *testing.T) {
	t.Parallel()

	goalRepo := &goalRepositoryFake{
		goal: &model.Goal{
			ID:          "goal-1",
			UserID:      "user-1",
			Title:       "Old title",
			Description: "Old description",
			Status:      model.GoalStatusCompleted,
			CurrentStep: 100,
		},
	}
	goalService := service.NewGoalService(goalRepo, &goalEntryRepositoryFake{}, nil)

	err := goalService.Update(context.Background(), "user-1", "goal-1", "New title", "New description")
	if err != nil {
		t.Fatalf("Update returned error: %v", err)
	}

	if goalRepo.updated == nil {
		t.Fatal("Update was not called")
	}

	if goalRepo.updated.Status != model.GoalStatusCompleted {
		t.Fatalf("updated status = %q, want %q", goalRepo.updated.Status, model.GoalStatusCompleted)
	}

	if goalRepo.updated.Title != "New title" {
		t.Fatalf("updated title = %q, want %q", goalRepo.updated.Title, "New title")
	}
}

func TestGoalUpdateEntryRejectsIncompleteEntry(t *testing.T) {
	t.Parallel()

	entryRepo := &goalEntryRepositoryFake{
		entry: &model.GoalEntry{
			GoalID:    "goal-1",
			Step:      3,
			Completed: false,
		},
	}
	goalService := service.NewGoalService(goalRepositoryWithGoal(), entryRepo, nil)

	err := goalService.UpdateEntry(context.Background(), "user-1", "goal-1", 3, service.GoalEntryUpdate{
		Note:    "Updated",
		NoteSet: true,
	})
	if !errors.Is(err, service.ErrEntryIncomplete) {
		t.Fatalf("UpdateEntry error = %v, want %v", err, service.ErrEntryIncomplete)
	}

	if entryRepo.updateCalls != 0 {
		t.Fatalf("UpdateEntry repository calls = %d, want 0", entryRepo.updateCalls)
	}
}

func TestGoalUpdateEntryAppliesPatchDefaults(t *testing.T) {
	t.Parallel()

	completedAt := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	entryRepo := &goalEntryRepositoryFake{
		entry: &model.GoalEntry{
			GoalID:      "goal-1",
			Step:        3,
			Completed:   true,
			Note:        "Existing note",
			CompletedAt: &completedAt,
		},
	}
	goalService := service.NewGoalService(goalRepositoryWithGoal(), entryRepo, nil)

	err := goalService.UpdateEntry(context.Background(), "user-1", "goal-1", 3, service.GoalEntryUpdate{
		Note:    "Updated note",
		NoteSet: true,
	})
	if err != nil {
		t.Fatalf("UpdateEntry returned error: %v", err)
	}

	if entryRepo.updatedNote != "Updated note" {
		t.Fatalf("updated note = %q, want %q", entryRepo.updatedNote, "Updated note")
	}

	if entryRepo.updatedCompletedAt != &completedAt {
		t.Fatalf("updated completed_at = %v, want original pointer %v", entryRepo.updatedCompletedAt, &completedAt)
	}
}

func TestGoalUpdateEntryCanClearCompletedAt(t *testing.T) {
	t.Parallel()

	completedAt := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	entryRepo := &goalEntryRepositoryFake{
		entry: &model.GoalEntry{
			GoalID:      "goal-1",
			Step:        3,
			Completed:   true,
			Note:        "Existing note",
			CompletedAt: &completedAt,
		},
	}
	goalService := service.NewGoalService(goalRepositoryWithGoal(), entryRepo, nil)

	err := goalService.UpdateEntry(context.Background(), "user-1", "goal-1", 3, service.GoalEntryUpdate{
		CompletedAtSet: true,
	})
	if err != nil {
		t.Fatalf("UpdateEntry returned error: %v", err)
	}

	if entryRepo.updatedNote != "Existing note" {
		t.Fatalf("updated note = %q, want %q", entryRepo.updatedNote, "Existing note")
	}

	if entryRepo.updatedCompletedAt != nil {
		t.Fatalf("updated completed_at = %v, want nil", entryRepo.updatedCompletedAt)
	}
}

func goalRepositoryWithGoal() *goalRepositoryFake {
	return &goalRepositoryFake{
		goal: &model.Goal{
			ID:     "goal-1",
			UserID: "user-1",
			Status: model.GoalStatusActive,
		},
	}
}

type goalRepositoryFake struct {
	goal    *model.Goal
	updated *model.Goal
}

func (f *goalRepositoryFake) Create(_ context.Context, _ *model.Goal) error {
	return nil
}

func (f *goalRepositoryFake) ByID(_ context.Context, _, _ string) (*model.Goal, error) {
	if f.goal == nil {
		return nil, repository.ErrGoalNotFound
	}

	return f.goal, nil
}

func (f *goalRepositoryFake) Goals(_ context.Context, _ string, _ string, _, _ int) ([]*model.Goal, error) {
	return nil, nil
}

func (f *goalRepositoryFake) CountUserGoals(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func (f *goalRepositoryFake) Update(_ context.Context, goal *model.Goal) error {
	f.updated = goal
	f.goal = goal

	return nil
}

func (f *goalRepositoryFake) Delete(_ context.Context, _, _ string) error {
	return nil
}

type goalEntryRepositoryFake struct {
	entry              *model.GoalEntry
	updatedNote        string
	updatedCompletedAt *time.Time
	updateCalls        int
}

func (f *goalEntryRepositoryFake) CreateEntries(_ context.Context, _ string, _ int) error {
	return nil
}

func (f *goalEntryRepositoryFake) Entries(_ context.Context, _ string) ([]*model.GoalEntry, error) {
	return nil, nil
}

func (f *goalEntryRepositoryFake) Entry(_ context.Context, _ string, _ int) (*model.GoalEntry, error) {
	if f.entry == nil {
		return nil, repository.ErrGoalEntryNotFound
	}

	return f.entry, nil
}

func (f *goalEntryRepositoryFake) CompleteEntry(_ context.Context, _ string, _ int) error {
	return nil
}

func (f *goalEntryRepositoryFake) UpdateEntry(_ context.Context, _ string, _ int, note string, completedAt *time.Time) error {
	f.updateCalls++
	f.updatedNote = note
	f.updatedCompletedAt = completedAt

	return nil
}

func (f *goalEntryRepositoryFake) UncompleteEntry(_ context.Context, _ string, _ int) error {
	return nil
}
