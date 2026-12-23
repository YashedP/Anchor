//nolint:paralleltest // Replaces the process-wide logger.
package service_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
)

// Hypothesis: a change to an account's keys, or its deletion, leaves no line of
// its own, or the line holds the key.
func TestAccountChangesAreLogged(t *testing.T) {
	lines := logtest.Capture(t)
	keys := service.NewAPIKeyService(newMemoryAPIKeyRepo(), []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)

	created, err := keys.Create(t.Context(), service.APIKeyCreateInput{UserID: serviceTestUserID, Name: "Worker", Actions: []string{string(model.APIActionGoalsWrite)}})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if _, err := keys.Update(t.Context(), service.APIKeyUpdateInput{ID: created.APIKey.ID, UserID: serviceTestUserID, Name: "Renamed"}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	if err := keys.Revoke(t.Context(), serviceTestUserID, created.APIKey.ID, ""); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}

	for _, message := range []string{"api key created", "api key updated", "api key revoked"} {
		lines.Expect(message, map[string]any{
			"level": "INFO", "user_id": serviceTestUserID, "target_api_key_id": created.APIKey.ID, "api_key_id": nil, "secret": nil, "name": nil,
		})
	}

	accounts := newFakeAccountIdentity()
	accounts.users[serviceTestUserID] = testUser(t, serviceTestUserID, "user@example.com", "password", true)
	accounts.accountDeletion = &repository.AccountDeletion{CleanupJobs: []*model.ObjectCleanupJob{{ID: "job-1"}}}

	users := service.NewUserService(accounts, newFakeProfileRepo(), &fakeUserObjectCleanup{}, &fakeEmailService{})
	if err := users.DeleteAccount(t.Context(), serviceTestUserID); err != nil {
		t.Fatalf("DeleteAccount() error = %v", err)
	}

	lines.Expect("account deleted", map[string]any{"level": "INFO", "user_id": serviceTestUserID, "objects_queued": 1.0, "email": nil})
}

// Hypothesis: a post that cannot be read disappears in silence, or is reported
// again by every request.
func TestUnreadablePostIsReportedOnce(t *testing.T) {
	content := t.TempDir()
	folder := filepath.Join(content, "blog")

	// A directory with a post's name cannot be read as one.
	if err := os.MkdirAll(filepath.Join(folder, "broken.md"), 0o750); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(folder, "good.md"), []byte("# Good"), 0o600); err != nil {
		t.Fatal(err)
	}

	lines := logtest.Capture(t)
	blog := service.NewBlogService(content)

	for range 3 {
		if posts, err := blog.Posts(context.Background(), service.BlogSortRecent); err != nil || len(posts) != 1 {
			t.Fatalf("Posts() = %v, %v", posts, err)
		}
	}

	lines.Expect("content not loaded", map[string]any{"level": "WARN", "content": "blog", "count": 1.0, "files": "broken.md"})
}
