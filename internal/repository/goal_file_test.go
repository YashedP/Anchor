//nolint:paralleltest,wsl_v5 // Tests group repository transition and ownership invariants.
package repository_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestGoalRepositoryCreateWithinLimitIsAtomic(t *testing.T) {
	database := newRepositoryTestDB(t)
	database.SetMaxOpenConns(4)
	seedUser(t, database, "user-1")
	subscription := seedSubscription(t, database, "subscription-1", "user-1")
	seedGoal(t, database, "goal-existing-1", "user-1", "Existing 1", 0, model.GoalStatusActive)
	seedGoal(t, database, "goal-existing-2", "user-1", "Existing 2", 0, model.GoalStatusActive)
	repo := repository.NewGoalRepository(database, store.NewUserRepository(database))

	start := make(chan struct{})
	errorsByCreate := make(chan error, 2)
	goalIDs := []string{"goal-concurrent-a", "goal-concurrent-b"}
	var wait sync.WaitGroup
	for index := range 2 {
		wait.Go(func() {
			<-start
			now := timestamp.From(repositoryTestNow())
			goal := &model.Goal{
				ID: goalIDs[index], UserID: "user-1", Title: "Concurrent",
				Status: model.GoalStatusActive, CreatedAt: now, UpdatedAt: now,
			}
			errorsByCreate <- repo.CreateWithEntriesWithinLimit(context.Background(), goal, 1, goalCreationConstraint(subscription, 3))
		})
	}
	close(start)
	wait.Wait()
	close(errorsByCreate)

	var succeeded, limited int
	for err := range errorsByCreate {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, repository.ErrGoalLimitReached):
			limited++
		default:
			t.Fatalf("CreateWithEntriesWithinLimit() error = %v", err)
		}
	}
	if succeeded != 1 || limited != 1 {
		t.Fatalf("concurrent creates succeeded/limited = %d/%d, want 1/1", succeeded, limited)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM goals WHERE user_id = $1 AND status = $2`, "user-1", model.GoalStatusActive); count != 3 {
		t.Fatalf("active goal count = %d, want 3", count)
	}
}

func TestGoalRepositoryCreateWithinLimitIsAtomicPostgres(t *testing.T) {
	database := newPostgresRepositoryTestDB(t)
	primePostgresConnectionPool(t, database, 2)
	seedUser(t, database, "user-1")
	subscription := seedSubscription(t, database, "subscription-1", "user-1")
	seedGoal(t, database, "goal-existing-1", "user-1", "Existing 1", 0, model.GoalStatusActive)
	seedGoal(t, database, "goal-existing-2", "user-1", "Existing 2", 0, model.GoalStatusActive)
	repo := repository.NewGoalRepository(database, store.NewUserRepository(database))

	start := make(chan struct{})
	results := make(chan error, 2)
	goalIDs := []string{"goal-postgres-a", "goal-postgres-b"}
	var wait sync.WaitGroup
	for index := range goalIDs {
		wait.Go(func() {
			<-start
			now := timestamp.From(repositoryTestNow())
			goal := &model.Goal{ID: goalIDs[index], UserID: "user-1", Title: "Concurrent", Status: model.GoalStatusActive, CreatedAt: now, UpdatedAt: now}
			results <- repo.CreateWithEntriesWithinLimit(context.Background(), goal, 1, goalCreationConstraint(subscription, 3))
		})
	}
	close(start)
	wait.Wait()
	close(results)

	var succeeded, limited int
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, repository.ErrGoalLimitReached):
			limited++
		default:
			t.Fatalf("CreateWithEntriesWithinLimit() error = %v", err)
		}
	}
	if succeeded != 1 || limited != 1 {
		t.Fatalf("concurrent creates succeeded/limited = %d/%d, want 1/1", succeeded, limited)
	}
}

func TestGoalRepositoryRejectsStaleSubscriptionConstraint(t *testing.T) {
	runGoalRepositoryRejectsStaleSubscriptionConstraint(t, newRepositoryTestDB(t))
}

func TestGoalRepositoryRejectsStaleSubscriptionConstraintPostgres(t *testing.T) {
	runGoalRepositoryRejectsStaleSubscriptionConstraint(t, newPostgresRepositoryTestDB(t))
}

func TestGoalRepositoryMetadataUpdatePreservesProgress(t *testing.T) {
	runGoalRepositoryMetadataUpdatePreservesProgress(t, newRepositoryTestDB(t))
}

func TestGoalRepositoryMetadataUpdatePreservesProgressPostgres(t *testing.T) {
	runGoalRepositoryMetadataUpdatePreservesProgress(t, newPostgresRepositoryTestDB(t))
}

func runGoalRepositoryMetadataUpdatePreservesProgress(t *testing.T, database *sqlx.DB) {
	t.Helper()

	seedUser(t, database, "metadata-user")
	subscription := seedSubscription(t, database, "metadata-subscription", "metadata-user")
	repo := repository.NewGoalRepository(database, store.NewUserRepository(database))
	now := timestamp.From(repositoryTestNow())

	for _, test := range []struct {
		name       string
		goalID     string
		totalSteps int
		wantStatus model.GoalStatus
	}{
		{name: "active goal", goalID: "metadata-active", totalSteps: 3, wantStatus: model.GoalStatusActive},
		{name: "completed goal", goalID: "metadata-completed", totalSteps: 1, wantStatus: model.GoalStatusCompleted},
	} {
		t.Run(test.name, func(t *testing.T) {
			goal := &model.Goal{
				ID:          test.goalID,
				UserID:      "metadata-user",
				Title:       "Original",
				Description: "Original description",
				Status:      model.GoalStatusActive,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			if err := repo.CreateWithEntriesWithinLimit(
				context.Background(),
				goal,
				test.totalSteps,
				goalCreationConstraint(subscription, -1),
			); err != nil {
				t.Fatalf("CreateWithEntriesWithinLimit() error = %v", err)
			}

			stale, err := repo.ByID(context.Background(), goal.UserID, goal.ID)
			if err != nil {
				t.Fatalf("ByID() stale snapshot error = %v", err)
			}
			if _, err := repo.CompleteEntry(
				context.Background(),
				goal.UserID,
				goal.ID,
				1,
				test.totalSteps,
			); err != nil {
				t.Fatalf("CompleteEntry() error = %v", err)
			}

			updated, err := repo.UpdateMetadata(
				context.Background(),
				stale.UserID,
				stale.ID,
				"Updated metadata",
				"Updated description",
			)
			if err != nil {
				t.Fatalf("UpdateMetadata() error = %v", err)
			}
			if updated.Title != "Updated metadata" ||
				updated.Description != "Updated description" ||
				updated.CurrentStep != 1 ||
				updated.Status != test.wantStatus {
				t.Fatalf("UpdateMetadata() = %#v, want metadata changed with durable progress", updated)
			}

			durable, err := repo.ByID(context.Background(), goal.UserID, goal.ID)
			if err != nil {
				t.Fatalf("ByID() durable goal error = %v", err)
			}
			if durable.CurrentStep != 1 || durable.Status != test.wantStatus {
				t.Fatalf("durable goal = %#v, want completed entry progress preserved", durable)
			}
			if got := mustCount(
				t,
				database,
				`SELECT COUNT(*) FROM goal_entries WHERE goal_id = $1 AND step = 1 AND completed = true`,
				goal.ID,
			); got != 1 {
				t.Fatalf("completed entry count = %d, want 1", got)
			}
		})
	}
}

func runGoalRepositoryRejectsStaleSubscriptionConstraint(t *testing.T, database *sqlx.DB) {
	t.Helper()

	seedUser(t, database, "user-1")
	subscription := seedSubscription(t, database, "subscription-1", "user-1")
	mustExec(t, database, `UPDATE subscriptions SET plan_id = $1, status = $2 WHERE id = $3`, model.SubscriptionPlanEnterprise, model.SubscriptionStatusActive, subscription.ID)
	subscription.PlanID = model.SubscriptionPlanEnterprise
	constraint := goalCreationConstraint(subscription, -1)

	for step := 1; step <= 3; step++ {
		seedGoal(t, database, fmt.Sprintf("goal-existing-%d", step), "user-1", "Existing", 0, model.GoalStatusActive)
	}

	mustExec(t, database, `UPDATE subscriptions SET plan_id = $1, status = $2 WHERE id = $3`, model.SubscriptionPlanFree, model.SubscriptionStatusActive, subscription.ID)
	now := timestamp.From(repositoryTestNow())
	goal := &model.Goal{
		ID: "goal-stale-subscription", UserID: "user-1", Title: "Stale",
		Status: model.GoalStatusActive, CreatedAt: now, UpdatedAt: now,
	}

	err := repository.NewGoalRepository(database, store.NewUserRepository(database)).CreateWithEntriesWithinLimit(context.Background(), goal, 1, constraint)
	if !errors.Is(err, repository.ErrSubscriptionChanged) {
		t.Fatalf("CreateWithEntriesWithinLimit() error = %v, want ErrSubscriptionChanged", err)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM goals WHERE user_id = $1`, "user-1"); count != 3 {
		t.Fatalf("goal count = %d, want stale creation rejected at 3", count)
	}
}

func TestGoalRepositoryOwnershipSortingAndDeletion(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	subscription := seedSubscription(t, database, "subscription-1", "user-1")
	repo := repository.NewGoalRepository(database, store.NewUserRepository(database))
	entryRepo := repository.NewGoalEntryRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	invalidGoal := &model.Goal{ID: "goal-invalid", UserID: "user-1", Title: "Invalid", Status: model.GoalStatusActive, CreatedAt: nowTimestamp, UpdatedAt: nowTimestamp}
	if err := repo.CreateWithEntriesWithinLimit(context.Background(), invalidGoal, 0, goalCreationConstraint(subscription, -1)); !errors.Is(err, repository.ErrInvalidGoalEntryCount) {
		t.Fatalf("CreateWithEntriesWithinLimit() zero entries error = %v, want ErrInvalidGoalEntryCount", err)
	}
	if err := repo.CreateWithEntriesWithinLimit(context.Background(), invalidGoal, 101, goalCreationConstraint(subscription, -1)); !errors.Is(err, repository.ErrInvalidGoalEntryCount) {
		t.Fatalf("CreateWithEntriesWithinLimit() too many entries error = %v, want ErrInvalidGoalEntryCount", err)
	}

	created := &model.Goal{
		ID:          "goal-created",
		UserID:      "user-1",
		Title:       "Created Goal",
		Description: "Created through repository",
		Status:      model.GoalStatusActive,
		CreatedAt:   nowTimestamp,
		UpdatedAt:   nowTimestamp,
	}
	if err := repo.CreateWithEntriesWithinLimit(context.Background(), created, 3, goalCreationConstraint(subscription, -1)); err != nil {
		t.Fatalf("CreateWithEntriesWithinLimit() error = %v", err)
	}

	entries, err := entryRepo.Entries(context.Background(), "user-1", created.ID)
	if err != nil {
		t.Fatalf("Entries() error = %v", err)
	}
	if len(entries) != 3 || entries[0].Step != 1 || entries[2].Step != 3 {
		t.Fatalf("Entries() = %#v, want three ordered entries", entries)
	}

	wrongUserEntries, err := entryRepo.Entries(context.Background(), "user-2", created.ID)
	if err != nil {
		t.Fatalf("Entries() wrong user error = %v", err)
	}
	if len(wrongUserEntries) != 0 {
		t.Fatalf("Entries() wrong user count = %d, want 0", len(wrongUserEntries))
	}

	if _, err := repo.ByID(context.Background(), "user-2", created.ID); !errors.Is(err, repository.ErrGoalNotFound) {
		t.Fatalf("ByID() wrong user error = %v, want ErrGoalNotFound", err)
	}

	seedGoal(t, database, "goal-alpha", "user-1", "Alpha", 1, model.GoalStatusActive)
	seedGoal(t, database, "goal-bravo", "user-1", "bravo", 4, model.GoalStatusActive)
	seedGoal(t, database, "goal-completed", "user-1", "Completed", 10, model.GoalStatusCompleted)
	seedGoal(t, database, "goal-other-user", "user-2", "Other", 100, model.GoalStatusActive)

	if count := mustCount(t, database, `SELECT COUNT(*) FROM goals WHERE user_id = $1 AND status = $2`, "user-1", model.GoalStatusActive); count != 3 {
		t.Fatalf("active goal count = %d, want 3", count)
	}

	titleSorted, err := repo.Goals(context.Background(), "user-1", repository.GoalSortTitle, 10, 0)
	if err != nil {
		t.Fatalf("Goals(title) error = %v", err)
	}
	if got := goalIDs(titleSorted); len(got) != 4 || got[0] != "goal-alpha" || got[1] != "goal-bravo" {
		t.Fatalf("Goals(title) ids = %#v", got)
	}

	progressSorted, err := repo.Goals(context.Background(), "user-1", repository.GoalSortProgress, 2, 0)
	if err != nil {
		t.Fatalf("Goals(progress) error = %v", err)
	}
	if got := goalIDs(progressSorted); len(got) != 2 || got[0] != "goal-completed" || got[1] != "goal-bravo" {
		t.Fatalf("Goals(progress) ids = %#v", got)
	}

	user2Goals, err := repo.Goals(context.Background(), "user-2", repository.GoalSortProgress, 10, 0)
	if err != nil {
		t.Fatalf("Goals(user-2) error = %v", err)
	}
	if got := goalIDs(user2Goals); len(got) != 1 || got[0] != "goal-other-user" {
		t.Fatalf("Goals(user-2) ids = %#v", got)
	}

	updated, err := repo.UpdateMetadata(
		context.Background(),
		created.UserID,
		created.ID,
		"Updated Goal",
		created.Description,
	)
	if err != nil {
		t.Fatalf("UpdateMetadata() error = %v", err)
	}
	if updated.Title != "Updated Goal" {
		t.Fatalf("UpdateMetadata() title = %q, want Updated Goal", updated.Title)
	}

	if _, err := repo.UpdateMetadata(
		context.Background(),
		"user-2",
		created.ID,
		"Wrong Owner",
		created.Description,
	); !errors.Is(err, repository.ErrGoalNotFound) {
		t.Fatalf("UpdateMetadata() wrong user error = %v, want ErrGoalNotFound", err)
	}
	if _, err := repo.UpdateMetadata(
		context.Background(),
		"user-1",
		"missing-goal",
		"Missing",
		created.Description,
	); !errors.Is(err, repository.ErrGoalNotFound) {
		t.Fatalf("UpdateMetadata() missing goal error = %v, want ErrGoalNotFound", err)
	}
	if err := repo.Delete(context.Background(), "user-2", created.ID); !errors.Is(err, repository.ErrGoalNotFound) {
		t.Fatalf("Delete() wrong user error = %v, want ErrGoalNotFound", err)
	}
	if err := repo.Delete(context.Background(), "user-1", created.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM goal_entries WHERE goal_id = $1`, created.ID); got != 0 {
		t.Fatalf("deleted goal entries count = %d, want cascade delete", got)
	}
}

func TestGoalRepositoryEntryTransitions(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	subscription := seedSubscription(t, database, "subscription-1", "user-1")
	repo := repository.NewGoalRepository(database, store.NewUserRepository(database))
	entryRepo := repository.NewGoalEntryRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)

	goal := &model.Goal{
		ID:          "goal-transitions",
		UserID:      "user-1",
		Title:       "Transitions",
		Description: "Step transitions",
		Status:      model.GoalStatusActive,
		CreatedAt:   nowTimestamp,
		UpdatedAt:   nowTimestamp,
	}
	if err := repo.CreateWithEntriesWithinLimit(context.Background(), goal, 3, goalCreationConstraint(subscription, -1)); err != nil {
		t.Fatalf("CreateWithEntriesWithinLimit() error = %v", err)
	}

	if _, err := repo.CompleteEntry(context.Background(), "user-1", goal.ID, 2, 3); !errors.Is(err, repository.ErrGoalTransitionConflict) {
		t.Fatalf("CompleteEntry() skipped step error = %v, want ErrGoalTransitionConflict", err)
	}
	if _, err := repo.CompleteEntry(context.Background(), "user-2", goal.ID, 1, 3); !errors.Is(err, repository.ErrGoalNotFound) {
		t.Fatalf("CompleteEntry() wrong user error = %v, want ErrGoalNotFound", err)
	}

	afterStep1, err := repo.CompleteEntry(context.Background(), "user-1", goal.ID, 1, 3)
	if err != nil {
		t.Fatalf("CompleteEntry() step 1 error = %v", err)
	}
	if afterStep1.CurrentStep != 1 || afterStep1.Status != model.GoalStatusActive {
		t.Fatalf("after step 1 goal = %#v", afterStep1)
	}
	if _, err := repo.CompleteEntry(context.Background(), "user-1", goal.ID, 1, 3); !errors.Is(err, repository.ErrGoalTransitionConflict) {
		t.Fatalf("CompleteEntry() duplicate step error = %v, want ErrGoalTransitionConflict", err)
	}
	if err := entryRepo.UpdateEntry(context.Background(), "user-1", goal.ID, 2, "too early", timestamp.Ptr(now)); !errors.Is(err, repository.ErrGoalEntryNotFound) {
		t.Fatalf("UpdateEntry() incomplete entry error = %v, want ErrGoalEntryNotFound", err)
	}

	if _, err := repo.CompleteEntry(context.Background(), "user-1", goal.ID, 2, 3); err != nil {
		t.Fatalf("CompleteEntry() step 2 error = %v", err)
	}
	noteAt := now.Add(10 * time.Minute)
	if err := entryRepo.UpdateEntry(context.Background(), "user-1", goal.ID, 2, "step 2 note", timestamp.Ptr(noteAt)); err != nil {
		t.Fatalf("UpdateEntry() step 2 error = %v", err)
	}
	if err := entryRepo.UpdateEntry(context.Background(), "user-2", goal.ID, 2, "wrong user", timestamp.Ptr(noteAt)); !errors.Is(err, repository.ErrGoalEntryNotFound) {
		t.Fatalf("UpdateEntry() wrong user error = %v, want ErrGoalEntryNotFound", err)
	}
	if got := goalEntryNote(t, database, goal.ID, 2); got != "step 2 note" {
		t.Fatalf("entry note = %q, want step 2 note", got)
	}

	completed, err := repo.CompleteEntry(context.Background(), "user-1", goal.ID, 3, 3)
	if err != nil {
		t.Fatalf("CompleteEntry() step 3 error = %v", err)
	}
	if completed.Status != model.GoalStatusCompleted || completed.CurrentStep != 3 {
		t.Fatalf("completed goal = %#v", completed)
	}
	if _, err := repo.CompleteEntry(context.Background(), "user-1", goal.ID, 4, 3); !errors.Is(err, repository.ErrGoalAlreadyCompleted) {
		t.Fatalf("CompleteEntry() completed goal error = %v, want ErrGoalAlreadyCompleted", err)
	}
	if _, err := repo.UncompleteEntry(context.Background(), "user-1", goal.ID, 2); !errors.Is(err, repository.ErrGoalTransitionConflict) {
		t.Fatalf("UncompleteEntry() skipped rewind error = %v, want ErrGoalTransitionConflict", err)
	}

	rewound, err := repo.UncompleteEntry(context.Background(), "user-1", goal.ID, 3)
	if err != nil {
		t.Fatalf("UncompleteEntry() step 3 error = %v", err)
	}
	if rewound.Status != model.GoalStatusActive || rewound.CurrentStep != 2 {
		t.Fatalf("rewound goal = %#v", rewound)
	}
	if completed := goalEntryCompleted(t, database, goal.ID, 3); completed {
		t.Fatal("entry 3 completed = true, want false after uncomplete")
	}
	if _, err := repo.UncompleteEntry(context.Background(), "user-2", goal.ID, 2); !errors.Is(err, repository.ErrGoalNotFound) {
		t.Fatalf("UncompleteEntry() wrong user error = %v, want ErrGoalNotFound", err)
	}
}

func TestFileRepositoryOwnershipAndAvatarReplacement(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "user-1")
	seedUser(t, database, "user-2")
	repo := repository.NewFileRepository(database, store.NewUserRepository(database))
	now := repositoryTestNow()

	oldAvatar := seedFile(t, database, "file-old-avatar", "user-1", "user-1", model.FileTypeAvatar, now)
	latestAvatar := seedFile(t, database, "file-latest-avatar", "user-1", "user-1", "document", now.Add(time.Minute))
	otherUserAvatar := seedFile(t, database, "file-other-avatar", "user-2", "user-2", model.FileTypeAvatar, now.Add(2*time.Minute))

	loaded, err := repo.ByID(context.Background(), "user-1", oldAvatar.ID)
	if err != nil {
		t.Fatalf("ByID() error = %v", err)
	}
	if loaded.ID != oldAvatar.ID {
		t.Fatalf("ByID() id = %q, want %q", loaded.ID, oldAvatar.ID)
	}
	if _, err := repo.ByID(context.Background(), "user-2", oldAvatar.ID); !errors.Is(err, repository.ErrFileNotFound) {
		t.Fatalf("ByID() wrong user error = %v, want ErrFileNotFound", err)
	}

	files, err := repo.AllUserFiles(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("AllUserFiles() error = %v", err)
	}
	if got := fileIDs(files); len(got) != 2 || got[0] != latestAvatar.ID || got[1] != oldAvatar.ID {
		t.Fatalf("AllUserFiles() ids = %#v", got)
	}

	byType, err := repo.FileByType(context.Background(), "user-1", "user", "user-1", model.FileTypeAvatar)
	if err != nil {
		t.Fatalf("FileByType() error = %v", err)
	}
	if byType.ID != oldAvatar.ID {
		t.Fatalf("FileByType() id = %q, want %q", byType.ID, oldAvatar.ID)
	}
	if _, err := repo.FileByType(context.Background(), "user-2", "user", "user-1", model.FileTypeAvatar); !errors.Is(err, repository.ErrFileNotFound) {
		t.Fatalf("FileByType() wrong user error = %v, want ErrFileNotFound", err)
	}

	if err := repo.Delete(context.Background(), "user-2", oldAvatar.ID); !errors.Is(err, repository.ErrFileNotFound) {
		t.Fatalf("Delete() wrong user error = %v, want ErrFileNotFound", err)
	}
	if err := repo.Delete(context.Background(), "user-1", latestAvatar.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := repo.ByID(context.Background(), "user-1", latestAvatar.ID); !errors.Is(err, repository.ErrFileNotFound) {
		t.Fatalf("ByID() after delete error = %v, want ErrFileNotFound", err)
	}

	replacement := &model.File{
		ID:           "file-replacement-avatar",
		UserID:       "user-1",
		OwnerType:    "user",
		OwnerID:      "user-1",
		Type:         model.FileTypeAvatar,
		Filename:     "replacement.png",
		OriginalName: "replacement-original.png",
		MimeType:     "image/png",
		Size:         100,
		StoragePath:  "avatars/replacement.png",
		CreatedAt:    timestamp.From(now.Add(3 * time.Minute)),
	}
	previous, err := repo.ReplaceAvatar(context.Background(), replacement)
	if err != nil {
		t.Fatalf("ReplaceAvatar() error = %v", err)
	}
	if previous == nil || previous.ID != oldAvatar.ID {
		t.Fatalf("ReplaceAvatar() previous = %#v, want %q", previous, oldAvatar.ID)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM files WHERE user_id = $1 AND owner_type = $2 AND owner_id = $3 AND type = $4`, "user-1", "user", "user-1", model.FileTypeAvatar); got != 1 {
		t.Fatalf("user-1 avatar count = %d, want 1", got)
	}
	replaced, err := repo.FileByType(context.Background(), "user-1", "user", "user-1", model.FileTypeAvatar)
	if err != nil {
		t.Fatalf("FileByType() replacement error = %v", err)
	}
	if replaced.ID != replacement.ID {
		t.Fatalf("replacement avatar id = %q, want %q", replaced.ID, replacement.ID)
	}
	if _, err := repo.ByID(context.Background(), "user-2", otherUserAvatar.ID); err != nil {
		t.Fatalf("ByID() other user avatar error = %v", err)
	}
}

func goalIDs(goals []*model.Goal) []string {
	ids := make([]string, 0, len(goals))
	for _, goal := range goals {
		ids = append(ids, goal.ID)
	}

	return ids
}

func goalCreationConstraint(subscription *model.Subscription, limit int) repository.GoalCreationConstraint {
	return repository.GoalCreationConstraint{
		SubscriptionID: subscription.ID,
		PlanID:         subscription.PlanID,
		Status:         subscription.Status,
		Limit:          limit,
	}
}

func fileIDs(files []*model.File) []string {
	ids := make([]string, 0, len(files))
	for _, file := range files {
		ids = append(ids, file.ID)
	}

	return ids
}

func goalEntryNote(t *testing.T, database repositoryGetter, goalID string, step int) string {
	t.Helper()

	var note string
	if err := database.GetContext(context.Background(), &note, `SELECT note FROM goal_entries WHERE goal_id = $1 AND step = $2`, goalID, step); err != nil {
		t.Fatalf("load goal entry note: %v", err)
	}

	return note
}

func goalEntryCompleted(t *testing.T, database repositoryGetter, goalID string, step int) bool {
	t.Helper()

	var completed bool
	if err := database.GetContext(context.Background(), &completed, `SELECT completed FROM goal_entries WHERE goal_id = $1 AND step = $2`, goalID, step); err != nil {
		t.Fatalf("load goal entry completed: %v", err)
	}

	return completed
}
