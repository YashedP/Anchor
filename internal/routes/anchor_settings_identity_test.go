//nolint:paralleltest // Uses real goose migrations (package-level state).
package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

// Hypothesis: an everyday preference still asks the person to confirm who they
// are, or a change to the Pushover credentials no longer does.
func TestSetupRoutesAnchorSettingsAskForIdentityOnlyForCredentials(t *testing.T) {
	const (
		path        = "/v1/anchor-settings"
		preferences = `"home_timezone":"Europe/Paris","quiet_enabled":true,"quiet_start":"22:00","quiet_end":"07:00"`
	)

	credential := strings.Repeat("a", 30)
	tests := []struct {
		name          string
		body          string
		wantWhenStale int
	}{
		{name: "preferences", body: `{` + preferences + `}`, wantWhenStale: http.StatusOK},
		{name: "delivery defaults", body: `{` + preferences + `,"default_maximum_prompts":20}`, wantWhenStale: http.StatusOK},
		{name: "pause", body: `{` + preferences + `,"global_pause_until":"2099-01-01T00:00:00Z"}`, wantWhenStale: http.StatusOK},
		{name: "clear not asked for", body: `{` + preferences + `,"clear_pushover_credentials":false}`, wantWhenStale: http.StatusOK},
		{name: "save credentials", body: `{` + preferences + `,"pushover_application_token":"` + credential + `","pushover_user_key":"` + credential + `"}`, wantWhenStale: http.StatusForbidden},
		{name: "clear credentials", body: `{` + preferences + `,"clear_pushover_credentials":true}`, wantWhenStale: http.StatusForbidden},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAuthenticatedSecurityRouteFixture(t)
			fixture.connectPushover(t)

			if _, err := fixture.sessionRepo.UpdateRecentAuthVerifiedAt(
				context.Background(), fixture.sessionStart.Session.ID, fixture.userID, timestamp.Now().Add(-time.Hour),
			); err != nil {
				t.Fatalf("UpdateRecentAuthVerifiedAt() error = %v", err)
			}

			response := fixture.serve(fixture.authenticatedJSONRequest(http.MethodPatch, path, test.body))
			if response.Code != test.wantWhenStale {
				t.Fatalf("stale session status = %d, want %d; body = %s", response.Code, test.wantWhenStale, response.Body.String())
			}

			if test.wantWhenStale == http.StatusForbidden {
				assertRouteProblem(t, response, http.StatusForbidden, "recent_auth_required")

				settings, err := fixture.anchor.Settings(context.Background(), fixture.userID)
				if err != nil {
					t.Fatalf("Settings() error = %v", err)
				}

				if !settings.HasPushoverCredentials || settings.HomeTimezone == "Europe/Paris" {
					t.Fatalf("a refused change was saved: %#v", settings)
				}
			}

			// A key is a machine: nobody is there to ask.
			request := httptest.NewRequestWithContext(context.Background(), http.MethodPatch, path, strings.NewReader(test.body))
			request.Header.Set("Content-Type", api.JSONContentType)
			request.Header.Set("Authorization", "Bearer "+fixture.createKey(t, model.APIActionAnchorManage))

			if response := fixture.serve(request); response.Code != http.StatusOK {
				t.Fatalf("API key status = %d, want 200; body = %s", response.Code, response.Body.String())
			}

			if _, err := fixture.sessionRepo.UpdateRecentAuthVerifiedAt(
				context.Background(), fixture.sessionStart.Session.ID, fixture.userID, timestamp.Now(),
			); err != nil {
				t.Fatalf("UpdateRecentAuthVerifiedAt() error = %v", err)
			}

			if response := fixture.serve(fixture.authenticatedJSONRequest(http.MethodPatch, path, test.body)); response.Code != http.StatusOK {
				t.Fatalf("confirmed session status = %d, want 200; body = %s", response.Code, response.Body.String())
			}
		})
	}
}
