//nolint:paralleltest // Replaces the process-wide logger.
package service_test

import (
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/logger/logtest"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/service"
)

// Hypothesis: a change to an account's keys, or its deletion, leaves no line of
// its own, or the line holds the key.
func TestAccountChangesAreLogged(t *testing.T) {
	lines := logtest.Capture(t)
	keys := service.NewAPIKeyService(newMemoryAPIKeyRepo(), []byte("01234567890123456789012345678901"), apiKeyTestPrefix, time.Hour)

	created, err := keys.Create(t.Context(), service.APIKeyCreateInput{UserID: serviceTestUserID, Name: "Worker", Actions: []string{string(model.APIActionAnchorManage)}})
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
	accounts.users[serviceTestUserID] = &model.User{ID: serviceTestUserID, Email: "user@example.com"}

	users := service.NewUserService(accounts, newFakeProfileRepo(), &fakeEmailService{}, nil)
	if err := users.DeleteAccount(t.Context(), serviceTestUserID); err != nil {
		t.Fatalf("DeleteAccount() error = %v", err)
	}

	lines.Expect("account deleted", map[string]any{"level": "INFO", "user_id": serviceTestUserID, "email": nil})
}
