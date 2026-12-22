//nolint:paralleltest // Uses real goose migrations (package-level state).
package routes_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/service"
)

const (
	notificationsPath = "/v1/notifications"
	notificationBurst = 50
)

func notificationBody(index int) string {
	return fmt.Sprintf(`{"idempotency_key":"burst-%d","title":"Alert","message":"Something happened.","initial_urgency":"emergency"}`, index)
}

func (f *authenticatedSecurityRouteFixture) connectPushover(t *testing.T) {
	t.Helper()

	token, userKey := strings.Repeat("a", 30), strings.Repeat("u", 30)
	if _, err := f.anchor.UpdateSettings(context.Background(), f.userID, service.SettingsUpdate{
		HomeTimezone:             "UTC",
		QuietStart:               "22:00",
		QuietEnd:                 "07:00",
		PushoverApplicationToken: &token,
		PushoverUserKey:          &userKey,
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}
}

func (f *authenticatedSecurityRouteFixture) createKey(t *testing.T, actions ...model.APIAction) string {
	t.Helper()

	names := make([]string, 0, len(actions))
	for _, action := range actions {
		names = append(names, string(action))
	}

	created, err := f.apiKeys.Create(context.Background(), service.APIKeyCreateInput{
		UserID: f.userID, Name: "application", Actions: names,
	})
	if err != nil {
		t.Fatalf("create API key: %v", err)
	}

	return created.Secret
}

func bearerRequest(path, rawKey, body string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", api.JSONContentType)
	request.Header.Set("Authorization", "Bearer "+rawKey)

	return request
}

func (f *authenticatedSecurityRouteFixture) assertBurst(t *testing.T, wantStatus int, request func(index int) *http.Request) {
	t.Helper()

	for index := range notificationBurst {
		if response := f.serve(request(index)); response.Code != wantStatus {
			t.Fatalf("request %d status = %d, want %d; body = %s", index+1, response.Code, wantStatus, response.Body.String())
		}
	}
}

func (f *authenticatedSecurityRouteFixture) assertNotificationCount(t *testing.T, want int) {
	t.Helper()

	var count int
	if err := f.database.GetContext(context.Background(), &count, `SELECT COUNT(*) FROM notifications`); err != nil {
		t.Fatalf("count notifications: %v", err)
	}

	if count != want {
		t.Fatalf("stored notifications = %d, want %d", count, want)
	}
}

// Hypothesis: a request limit still drops alerts when an application sends
// many notifications in a row.
func TestSetupRoutesNotificationCreationIsNotLimited(t *testing.T) {
	t.Run("API key", func(t *testing.T) {
		fixture := newAuthenticatedSecurityRouteFixture(t)
		fixture.connectPushover(t)
		key := fixture.createKey(t, model.APIActionNotificationsCreate)

		fixture.assertBurst(t, http.StatusCreated, func(index int) *http.Request {
			return bearerRequest(notificationsPath, key, notificationBody(index))
		})
		fixture.assertNotificationCount(t, notificationBurst)

		// Repeating the burst replays by idempotency key and stores nothing new.
		fixture.assertBurst(t, http.StatusOK, func(index int) *http.Request {
			return bearerRequest(notificationsPath, key, notificationBody(index))
		})
		fixture.assertNotificationCount(t, notificationBurst)
	})

	t.Run("session", func(t *testing.T) {
		fixture := newAuthenticatedSecurityRouteFixture(t)
		fixture.connectPushover(t)

		fixture.assertBurst(t, http.StatusCreated, func(index int) *http.Request {
			return fixture.authenticatedJSONRequest(http.MethodPost, notificationsPath, notificationBody(index))
		})
		fixture.assertNotificationCount(t, notificationBurst)
	})
}

// Hypothesis: the Pushover test or manual trigger keeps the removed limit.
func TestSetupRoutesNotificationTestRoutesAreNotLimited(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	fixture.connectPushover(t)
	key := fixture.createKey(t, model.APIActionAnchorManage)

	t.Run("Pushover test", func(t *testing.T) {
		fixture.assertBurst(t, http.StatusNoContent, func(int) *http.Request {
			return bearerRequest("/v1/anchor-settings/pushover-test", key, "")
		})
	})

	title, message := "Title", "Message"

	automation, err := fixture.anchor.CreateAutomation(context.Background(), fixture.userID, &model.Automation{
		Name: "Automation", State: model.AutomationStateActive,
		ResponseRequirement: model.ResponseInform,
		InitialUrgency:      model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine,
		OverlapEnabled: true, Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{Version: 1, Kind: "daily", Times: []string{"09:00"}, ActiveStart: "2026-01-01"},
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}

	t.Run("manual trigger", func(t *testing.T) {
		fixture.assertBurst(t, http.StatusCreated, func(int) *http.Request {
			return bearerRequest("/v1/automations/"+automation.ID+"/trigger", key, "")
		})
	})
}

// Hypothesis: removing the limiter from the route also drops its
// authentication or permission check.
func TestSetupRoutesNotificationCreationStillRequiresAccess(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	fixture.connectPushover(t)

	anonymous := fixture.authenticatedJSONRequest(http.MethodPost, notificationsPath, notificationBody(0))

	csrf, err := anonymous.Cookie(fixture.authCookies.CSRFCookieName())
	if err != nil {
		t.Fatalf("CSRF cookie: %v", err)
	}

	anonymous.Header.Del("Cookie")
	anonymous.AddCookie(csrf)
	assertRouteProblem(t, fixture.serve(anonymous), http.StatusUnauthorized, "unauthorized")

	unknown := bearerRequest(notificationsPath, "anchor_unknown", notificationBody(0))
	assertRouteProblem(t, fixture.serve(unknown), http.StatusUnauthorized, "invalid_token")

	readOnly := bearerRequest(notificationsPath, fixture.createKey(t, model.APIActionAnchorRead), notificationBody(0))
	assertRouteProblem(t, fixture.serve(readOnly), http.StatusForbidden, "insufficient_scope")

	fixture.assertNotificationCount(t, 0)
}
