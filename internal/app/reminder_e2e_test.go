//nolint:paralleltest,wsl_v5 // Routed workflows favor sequential request and response assertions.
package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/routes"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

type routedReminderClock struct {
	now time.Time
}

const routedReminderRemoteAddress = "127.0.0.1:43210"

func (c *routedReminderClock) Now() time.Time { return c.now }

type routedReminderProvider struct {
	requests []pushover.SendRequest
}

func (p *routedReminderProvider) Send(_ context.Context, request pushover.SendRequest) (pushover.SendResult, error) {
	p.requests = append(p.requests, request)

	return pushover.SendResult{RequestID: "routed-reminder-request", HTTPStatus: http.StatusOK}, nil
}

func (p *routedReminderProvider) Receipt(context.Context, string, string) (pushover.ReceiptResult, error) {
	return pushover.ReceiptResult{}, nil
}

func (p *routedReminderProvider) Cancel(context.Context, string, string) error { return nil }

//nolint:gocyclo,gocognit,maintidx // Keeping the routed, restarted workflow sequential makes its durable state transitions explicit.
func TestRoutedReminderWorkflowSurvivesRestartAndCompletes(t *testing.T) {
	const reminderName = "Restart check"

	databasePath := filepath.Join(t.TempDir(), "anchor-reminder-e2e.db")
	cfg := testConfig("sqlite", databasePath)
	cfg.APIKeyPerKeyRateLimitRequests = 100
	cfg.APIKeyPerUserRateLimitRequests = 100
	cfg.APIKeyFailedIPRateLimitRequests = 100
	cfg.APIKeyFailedKeyRateLimitRequests = 100

	application, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	closed := false

	t.Cleanup(func() {
		if !closed {
			_ = application.Close()
		}
	})

	now := time.Now().UTC().Truncate(time.Second)
	if _, err := application.DB.ExecContext(context.Background(),
		`INSERT INTO users (id,email,password_hash,created_at) VALUES ($1,$2,$3,$4)`,
		"routed-reminder-owner", "routed-reminder@example.test", "password-hash", timestamp.From(now)); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	token, userKey := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := application.AnchorService.UpdateSettings(context.Background(), "routed-reminder-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	readKey, err := application.APIKeyService.Create(context.Background(), service.APIKeyCreateInput{
		UserID: "routed-reminder-owner", Name: "read only", Actions: []string{string(model.APIActionAnchorRead)},
	})
	if err != nil {
		t.Fatalf("Create(read API key) error = %v", err)
	}

	manageKey, err := application.APIKeyService.Create(context.Background(), service.APIKeyCreateInput{
		UserID: "routed-reminder-owner", Name: "reminder manager",
		Actions: []string{string(model.APIActionAnchorRead), string(model.APIActionAnchorManage)},
	})
	if err != nil {
		t.Fatalf("Create(manage API key) error = %v", err)
	}

	httpHandler := routes.SetupRoutes(application)

	unauthorized := routedRequest(t, httpHandler, http.MethodGet, "/v1/reminders", "", "", "")
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list status = %d, want %d; body = %s", unauthorized.Code, http.StatusUnauthorized, unauthorized.Body.String())
	}

	dueAt := timestamp.From(now.Add(5 * time.Minute))
	createBody := `{"idempotency_key":"routed-restart","kind":"one_time","name":"  Restart check  ","due_at":"` +
		dueAt.String() + `"}`

	forbidden := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", readKey.Secret, "application/json", createBody)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("read-only create status = %d, want %d; body = %s", forbidden.Code, http.StatusForbidden, forbidden.Body.String())
	}

	createdResponse := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", manageKey.Secret, "application/json", createBody)
	if createdResponse.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want %d; body = %s", createdResponse.Code, http.StatusCreated, createdResponse.Body.String())
	}

	var reminder model.Reminder
	decodeRoutedJSON(t, createdResponse.Body, &reminder)

	if reminder.Name != reminderName || reminder.Message == nil || *reminder.Message != reminderName {
		t.Fatalf("normalized Reminder = %#v", reminder)
	}
	if reminder.Policy == nil || !reminder.Policy.SnoozeEnabled {
		t.Fatalf("default Reminder policy = %#v, want snooze enabled", reminder.Policy)
	}

	notifyOnceBody := `{"idempotency_key":"routed-notify-once","kind":"one_time","name":"Status update","due_at":"` +
		dueAt.Add(time.Minute).String() + `","policy":{"response_requirement":"inform","snooze_enabled":true}}`
	notifyOnceResponse := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", manageKey.Secret, "application/json", notifyOnceBody)
	if notifyOnceResponse.Code != http.StatusCreated {
		t.Fatalf("Notify once create status = %d, want %d; body = %s",
			notifyOnceResponse.Code, http.StatusCreated, notifyOnceResponse.Body.String())
	}
	var notifyOnceReminder model.Reminder
	decodeRoutedJSON(t, notifyOnceResponse.Body, &notifyOnceReminder)
	if notifyOnceReminder.Policy == nil || notifyOnceReminder.Policy.SnoozeEnabled {
		t.Fatalf("Notify once policy = %#v, want snooze disabled", notifyOnceReminder.Policy)
	}

	replay := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", manageKey.Secret, "application/json", createBody)
	if replay.Code != http.StatusOK {
		t.Fatalf("idempotent replay status = %d, want %d; body = %s", replay.Code, http.StatusOK, replay.Body.String())
	}

	changedReplay := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", manageKey.Secret, "application/json",
		`{"idempotency_key":"routed-restart","kind":"one_time","name":"Changed","due_at":"`+dueAt.String()+`"}`)
	if changedReplay.Code != http.StatusConflict {
		t.Fatalf("changed replay status = %d, want %d; body = %s", changedReplay.Code, http.StatusConflict, changedReplay.Body.String())
	}

	invalidBirthday := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", manageKey.Secret, "application/json",
		`{"idempotency_key":"invalid-birthday","kind":"birthday","name":"Ada","message":"forbidden","birthday":{"month":12,"day":10}}`)
	if invalidBirthday.Code != http.StatusUnprocessableEntity {
		t.Fatalf("birthday forbidden-field status = %d, want %d; body = %s", invalidBirthday.Code, http.StatusUnprocessableEntity, invalidBirthday.Body.String())
	}

	forbiddenPatch := routedRequest(t, httpHandler, http.MethodPatch, "/v1/reminders/"+reminder.ID,
		manageKey.Secret, "application/merge-patch+json", `{"kind":"birthday"}`)
	if forbiddenPatch.Code != http.StatusBadRequest {
		t.Fatalf("immutable kind patch status = %d, want %d; body = %s", forbiddenPatch.Code, http.StatusBadRequest, forbiddenPatch.Body.String())
	}

	policy := routedRequest(t, httpHandler, http.MethodPatch, "/v1/birthday-policy", manageKey.Secret, "application/merge-patch+json",
		`{"steps":[{"day_offset":-1,"local_time":"22:00","urgency":"routine"},{"day_offset":0,"local_time":"10:00","urgency":"important"}],"emergency_escalation_enabled":false,"completion_grace_seconds":120}`)
	if policy.Code != http.StatusOK {
		t.Fatalf("birthday policy update status = %d, want %d; body = %s", policy.Code, http.StatusOK, policy.Body.String())
	}

	if err := application.Close(); err != nil {
		t.Fatalf("Close(before restart) error = %v", err)
	}

	closed = true

	application, err = app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New(after restart) error = %v", err)
	}

	closed = false
	httpHandler = routes.SetupRoutes(application)

	clock := &routedReminderClock{now: dueAt.Add(time.Second).Time}
	provider := &routedReminderProvider{}
	application.AnchorService.SetPushoverProvider(provider)
	repo := repository.NewAnchorRepository(application.DB)
	responseTokens := service.NewResponseTokenService(repo, application.AnchorService, clock)

	workers := service.NewWorkers(repo, application.AnchorService, responseTokens, provider, clock,
		cfg.FrontendURL, cfg.AppURL)
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(after restart) error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(after restart) error = %v", err)
	}

	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(after restart) error = %v", err)
	}

	if len(provider.requests) != 1 || provider.requests[0].Title != reminderName {
		t.Fatalf("fake provider requests = %#v", provider.requests)
	}

	notificationsResponse := routedRequest(t, httpHandler, http.MethodGet,
		"/v1/notifications?origin=reminder&reminder_id="+reminder.ID, manageKey.Secret, "", "")
	if notificationsResponse.Code != http.StatusOK {
		t.Fatalf("notification list status = %d, want %d; body = %s", notificationsResponse.Code, http.StatusOK, notificationsResponse.Body.String())
	}

	var notifications struct {
		Items []*model.Notification `json:"items"`
	}
	decodeRoutedJSON(t, notificationsResponse.Body, &notifications)

	if len(notifications.Items) != 1 || notifications.Items[0].ReminderID == nil || *notifications.Items[0].ReminderID != reminder.ID {
		t.Fatalf("Reminder notification list = %#v", notifications.Items)
	}

	responseLink, err := url.Parse(provider.requests[0].URL)
	if err != nil {
		t.Fatalf("parse response URL: %v", err)
	}
	responseToken := strings.TrimPrefix(responseLink.Fragment, "token=")
	if responseToken == "" || responseToken == responseLink.Fragment {
		t.Fatalf("response URL fragment = %q, want token", responseLink.Fragment)
	}

	snoozedUntil := timestamp.From(clock.now.Add(7 * 24 * time.Hour))

	snoozedResponse := routedCapabilityRequest(t, httpHandler, http.MethodPost,
		"/v1/notification-responses/"+notifications.Items[0].PublicID+"/snooze", responseToken,
		`{"snoozed_until":"`+snoozedUntil.String()+`"}`)
	if snoozedResponse.Code != http.StatusOK {
		t.Fatalf("snooze status = %d, want %d; body = %s", snoozedResponse.Code, http.StatusOK, snoozedResponse.Body.String())
	}

	var snoozed model.Notification
	decodeRoutedJSON(t, snoozedResponse.Body, &snoozed)

	if snoozed.State != model.NotificationSnoozed {
		t.Fatalf("snoozed notification state = %s, want %s", snoozed.State, model.NotificationSnoozed)
	}

	clock.now = snoozedUntil.Time

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(snooze replay) error = %v", err)
	}

	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(snooze replay) error = %v", err)
	}

	if len(provider.requests) != 2 {
		t.Fatalf("fake provider request count after snooze = %d, want 2", len(provider.requests))
	}

	completedResponse := routedRequest(t, httpHandler, http.MethodPost,
		"/v1/notifications/"+notifications.Items[0].ID+"/complete", manageKey.Secret, "", "")
	if completedResponse.Code != http.StatusOK {
		t.Fatalf("complete status = %d, want %d; body = %s", completedResponse.Code, http.StatusOK, completedResponse.Body.String())
	}

	var completed model.Notification
	decodeRoutedJSON(t, completedResponse.Body, &completed)

	if completed.State != model.NotificationCompleted {
		t.Fatalf("completed notification state = %s, want %s", completed.State, model.NotificationCompleted)
	}

	clock.now = clock.now.Add(time.Minute)
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(Notify once) error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(Notify once) error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(Notify once) error = %v", err)
	}

	notifyOnceNotifications := routedRequest(t, httpHandler, http.MethodGet,
		"/v1/notifications?origin=reminder&reminder_id="+notifyOnceReminder.ID, manageKey.Secret, "", "")
	if notifyOnceNotifications.Code != http.StatusOK {
		t.Fatalf("Notify once notification list status = %d, want %d; body = %s",
			notifyOnceNotifications.Code, http.StatusOK, notifyOnceNotifications.Body.String())
	}
	var informNotifications struct {
		Items []*model.Notification `json:"items"`
	}
	decodeRoutedJSON(t, notifyOnceNotifications.Body, &informNotifications)
	if len(informNotifications.Items) != 1 || informNotifications.Items[0].State != model.NotificationSent {
		t.Fatalf("Notify once notifications = %#v, want one sent notification", informNotifications.Items)
	}
	rejectedSnooze := routedRequest(t, httpHandler, http.MethodPost,
		"/v1/notifications/"+informNotifications.Items[0].ID+"/snooze", manageKey.Secret, "application/json",
		`{"snoozed_until":"`+timestamp.From(clock.now.Add(time.Hour)).String()+`"}`)
	if rejectedSnooze.Code != http.StatusConflict {
		t.Fatalf("Notify once snooze status = %d, want %d; body = %s",
			rejectedSnooze.Code, http.StatusConflict, rejectedSnooze.Body.String())
	}

	deletedResponse := routedRequest(t, httpHandler, http.MethodDelete, "/v1/reminders/"+reminder.ID, manageKey.Secret, "", "")
	if deletedResponse.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want %d; body = %s", deletedResponse.Code, http.StatusNoContent, deletedResponse.Body.String())
	}

	missingReminder := routedRequest(t, httpHandler, http.MethodGet, "/v1/reminders/"+reminder.ID, manageKey.Secret, "", "")
	if missingReminder.Code != http.StatusNotFound {
		t.Fatalf("deleted Reminder status = %d, want %d; body = %s", missingReminder.Code, http.StatusNotFound, missingReminder.Body.String())
	}

	historyResponse := routedRequest(t, httpHandler, http.MethodGet,
		"/v1/notifications/"+notifications.Items[0].ID, manageKey.Secret, "", "")
	if historyResponse.Code != http.StatusOK {
		t.Fatalf("detached history status = %d, want %d; body = %s", historyResponse.Code, http.StatusOK, historyResponse.Body.String())
	}

	var history model.Notification
	decodeRoutedJSON(t, historyResponse.Body, &history)

	if history.ReminderID != nil || history.State != model.NotificationCompleted || history.Title != reminderName ||
		len(history.DeliveryAttempts) != 2 {
		t.Fatalf("detached Reminder history = %#v", history)
	}

	var automationCount int
	if err := application.DB.GetContext(context.Background(), &automationCount, "SELECT COUNT(*) FROM automations"); err != nil {
		t.Fatalf("count Automations: %v", err)
	}

	if automationCount != 0 {
		t.Fatalf("Automation count = %d, want 0", automationCount)
	}
}

func TestRoutedReminderSessionRequiresCSRFAndRejectsUnknownFields(t *testing.T) {
	cfg := testConfig("sqlite", filepath.Join(t.TempDir(), "anchor-reminder-session.db"))

	application, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	t.Cleanup(func() { _ = application.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	if _, err := application.DB.ExecContext(context.Background(),
		`INSERT INTO users (id,email,password_hash,created_at) VALUES ($1,$2,$3,$4)`,
		"session-reminder-owner", "session-reminder@example.test", "password-hash", timestamp.From(now)); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	token, userKey := "cccccccccccccccccccccccccccccc", "dddddddddddddddddddddddddddddd"
	if _, err := application.AnchorService.UpdateSettings(context.Background(), "session-reminder-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	session, err := application.IdentityService.CreateSession(context.Background(), "session-reminder-owner", identity.SessionRequestInfo{
		UserAgent: "reminder-e2e", IPAddress: "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	httpHandler := routes.SetupRoutes(application)
	dueAt := timestamp.From(now.Truncate(time.Minute).Add(10 * time.Minute))
	localDueAt := dueAt.Format("2006-01-02T15:04")
	body := `{"idempotency_key":"session-csrf","kind":"one_time","name":"Session reminder","local_due_at":"` + localDueAt + `"}`

	withoutCSRF := routedSessionRequest(t, application, httpHandler, body, session.AccessToken.Value, "", false)
	if withoutCSRF.Code != http.StatusForbidden {
		t.Fatalf("session create without CSRF status = %d, want %d; body = %s", withoutCSRF.Code, http.StatusForbidden, withoutCSRF.Body.String())
	}

	csrfToken := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))

	unknownField := routedSessionRequest(t, application, httpHandler,
		`{"idempotency_key":"unknown-field","kind":"one_time","name":"Unknown","local_due_at":"`+localDueAt+`","unexpected":true}`,
		session.AccessToken.Value, csrfToken, true)
	if unknownField.Code != http.StatusBadRequest {
		t.Fatalf("unknown-field status = %d, want %d; body = %s", unknownField.Code, http.StatusBadRequest, unknownField.Body.String())
	}

	created := routedSessionRequest(t, application, httpHandler, body, session.AccessToken.Value, csrfToken, true)
	if created.Code != http.StatusCreated {
		t.Fatalf("session create with CSRF status = %d, want %d; body = %s", created.Code, http.StatusCreated, created.Body.String())
	}

	var reminder model.Reminder
	decodeRoutedJSON(t, created.Body, &reminder)

	if reminder.DueAt == nil || !reminder.DueAt.Equal(dueAt.Time) || reminder.NextDueAt == nil || !reminder.NextDueAt.Equal(dueAt.Time) {
		t.Fatalf("session local Reminder due times = %v/%v, want %s", reminder.DueAt, reminder.NextDueAt, dueAt)
	}
	if reminder.Policy == nil || !reminder.Policy.SnoozeEnabled {
		t.Fatalf("session Reminder policy = %#v, want snooze enabled", reminder.Policy)
	}

	expirationDate := now.AddDate(0, 0, 2).Format(time.DateOnly)
	expirationBody := `{"idempotency_key":"session-expiration","kind":"expiration","name":"Passport","expiration":{"date":"` +
		expirationDate + `","steps":[{"day_offset":-1,"local_time":"10:00","urgency":"routine"}]}}`
	expirationResponse := routedSessionRequest(t, application, httpHandler, expirationBody, session.AccessToken.Value, csrfToken, true)
	if expirationResponse.Code != http.StatusCreated {
		t.Fatalf("session expiration create status = %d, want %d; body = %s",
			expirationResponse.Code, http.StatusCreated, expirationResponse.Body.String())
	}
	var expiration model.Reminder
	decodeRoutedJSON(t, expirationResponse.Body, &expiration)
	if expiration.Kind != model.ReminderKindExpiration || expiration.Expiration == nil ||
		expiration.Expiration.CompletionGraceSeconds == 0 {
		t.Fatalf("session expiration Reminder = %#v", expiration)
	}
}

func TestRoutedReminderAPIKeyCreatesAndUpdatesLocalDueAt(t *testing.T) {
	cfg := testConfig("sqlite", filepath.Join(t.TempDir(), "anchor-reminder-local.db"))
	cfg.APIKeyPerKeyRateLimitRequests = 100
	cfg.APIKeyPerUserRateLimitRequests = 100
	cfg.APIKeyFailedIPRateLimitRequests = 100
	cfg.APIKeyFailedKeyRateLimitRequests = 100

	application, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	t.Cleanup(func() { _ = application.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	if _, err := application.DB.ExecContext(context.Background(),
		`INSERT INTO users (id,email,password_hash,created_at) VALUES ($1,$2,$3,$4)`,
		"local-api-owner", "local-api@example.test", "password-hash", timestamp.From(now)); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	token, userKey := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeee", "ffffffffffffffffffffffffffffff"
	if _, err := application.AnchorService.UpdateSettings(context.Background(), "local-api-owner", service.SettingsUpdate{
		HomeTimezone: "America/New_York", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	apiKey, err := application.APIKeyService.Create(context.Background(), service.APIKeyCreateInput{
		UserID: "local-api-owner", Name: "local reminder manager",
		Actions: []string{string(model.APIActionAnchorRead), string(model.APIActionAnchorManage)},
	})
	if err != nil {
		t.Fatalf("Create(API key) error = %v", err)
	}

	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}

	localDate := now.In(location).AddDate(0, 0, 2)
	firstDue := time.Date(localDate.Year(), localDate.Month(), localDate.Day(), 12, 0, 0, 0, location)
	firstLocal := firstDue.Format("2006-01-02T15:04")
	httpHandler := routes.SetupRoutes(application)

	createdResponse := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", apiKey.Secret, "application/json",
		`{"idempotency_key":"local-api","kind":"one_time","name":"Local API reminder","local_due_at":"`+firstLocal+`"}`)
	if createdResponse.Code != http.StatusCreated {
		t.Fatalf("local create status = %d, want %d; body = %s", createdResponse.Code, http.StatusCreated, createdResponse.Body.String())
	}

	var reminder model.Reminder
	decodeRoutedJSON(t, createdResponse.Body, &reminder)

	if reminder.DueAt == nil || !reminder.DueAt.Equal(firstDue.UTC()) || reminder.NextDueAt == nil || !reminder.NextDueAt.Equal(firstDue.UTC()) {
		t.Fatalf("local create due times = %v/%v, want %s", reminder.DueAt, reminder.NextDueAt, firstDue.UTC())
	}

	secondDue := firstDue.AddDate(0, 0, 1).Add(time.Hour)
	secondLocal := secondDue.Format("2006-01-02T15:04")

	updatedResponse := routedRequest(t, httpHandler, http.MethodPatch, "/v1/reminders/"+reminder.ID,
		apiKey.Secret, "application/merge-patch+json", `{"local_due_at":"`+secondLocal+`"}`)
	if updatedResponse.Code != http.StatusOK {
		t.Fatalf("local update status = %d, want %d; body = %s", updatedResponse.Code, http.StatusOK, updatedResponse.Body.String())
	}

	var updated model.Reminder
	decodeRoutedJSON(t, updatedResponse.Body, &updated)

	if updated.DueAt == nil || !updated.DueAt.Equal(secondDue.UTC()) || updated.NextDueAt == nil || !updated.NextDueAt.Equal(secondDue.UTC()) {
		t.Fatalf("local update due times = %v/%v, want %s", updated.DueAt, updated.NextDueAt, secondDue.UTC())
	}

	absoluteDue := secondDue.AddDate(0, 0, 1).UTC()

	absoluteResponse := routedRequest(t, httpHandler, http.MethodPatch, "/v1/reminders/"+reminder.ID,
		apiKey.Secret, "application/merge-patch+json", `{"due_at":"`+absoluteDue.Format(time.RFC3339)+`"}`)
	if absoluteResponse.Code != http.StatusOK {
		t.Fatalf("absolute update status = %d, want %d; body = %s", absoluteResponse.Code, http.StatusOK, absoluteResponse.Body.String())
	}

	decodeRoutedJSON(t, absoluteResponse.Body, &updated)

	if updated.DueAt == nil || !updated.DueAt.Equal(absoluteDue) || updated.NextDueAt == nil || !updated.NextDueAt.Equal(absoluteDue) {
		t.Fatalf("absolute update due times = %v/%v, want %s", updated.DueAt, updated.NextDueAt, absoluteDue)
	}

	invalidPatches := []string{
		`{"local_due_at":null}`,
		`{"local_due_at":"2026-11-02T09:00:00"}`,
		`{"due_at":"` + secondDue.Add(time.Hour).UTC().Format(time.RFC3339) + `","local_due_at":"` + secondLocal + `"}`,
	}
	for _, body := range invalidPatches {
		response := routedRequest(t, httpHandler, http.MethodPatch, "/v1/reminders/"+reminder.ID,
			apiKey.Secret, "application/merge-patch+json", body)
		if response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid local patch status = %d, want %d; body = %s", response.Code, http.StatusUnprocessableEntity, response.Body.String())
		}
	}

	assertRoutedExpirationDatePrecision(t, httpHandler, apiKey.Secret, localDate, location)
}

func assertRoutedExpirationDatePrecision(
	t *testing.T,
	httpHandler http.Handler,
	apiKeySecret string,
	localDate time.Time,
	location *time.Location,
) {
	t.Helper()

	expirationDate := localDate.AddDate(0, 0, 10)
	expirationDateValue := expirationDate.Format(time.DateOnly)
	expirationDue := time.Date(expirationDate.Year(), expirationDate.Month(), expirationDate.Day()-1, 10, 0, 0, 0, location)
	expirationResponse := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", apiKeySecret, "application/json",
		`{"idempotency_key":"api-expiration","kind":"expiration","name":"Passport","expiration":{"date":"`+
			expirationDateValue+`","steps":[{"day_offset":-1,"local_time":"10:00","urgency":"routine"},{"day_offset":0,"local_time":"10:00","urgency":"important"}]}}`)
	if expirationResponse.Code != http.StatusCreated {
		t.Fatalf("expiration create status = %d, want %d; body = %s", expirationResponse.Code, http.StatusCreated, expirationResponse.Body.String())
	}
	var expiration model.Reminder
	decodeRoutedJSON(t, expirationResponse.Body, &expiration)
	if expiration.Expiration == nil || expiration.NextDueAt == nil || !expiration.NextDueAt.Equal(expirationDue.UTC()) {
		t.Fatalf("expiration response = %#v, want due %s", expiration, expirationDue.UTC())
	}
	if expiration.Expiration.DatePrecision != model.ExpirationDatePrecisionDay {
		t.Fatalf("default expiration precision = %q, want day", expiration.Expiration.DatePrecision)
	}
	dayReplay := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", apiKeySecret, "application/json",
		`{"idempotency_key":"api-expiration","kind":"expiration","name":"Passport","expiration":{"date":"`+
			expirationDateValue+`","date_precision":"day","steps":[{"day_offset":-1,"local_time":"10:00","urgency":"routine"},{"day_offset":0,"local_time":"10:00","urgency":"important"}]}}`)
	if dayReplay.Code != http.StatusOK {
		t.Fatalf("explicit-day idempotent replay status = %d, want %d; body = %s",
			dayReplay.Code, http.StatusOK, dayReplay.Body.String())
	}

	monthExpiration := localDate.AddDate(0, 2, 0)
	monthExpirationValue := monthExpiration.Format("2006-01")
	monthEnd := time.Date(monthExpiration.Year(), monthExpiration.Month()+1, 0, 0, 0, 0, 0, location)
	monthDue := time.Date(monthEnd.Year(), monthEnd.Month(), monthEnd.Day()-1, 10, 0, 0, 0, location)
	monthResponse := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", apiKeySecret, "application/json",
		`{"idempotency_key":"api-month-expiration","kind":"expiration","name":"Visa ending in 1234","expiration":{"date":"`+
			monthExpirationValue+`","date_precision":"month","steps":[{"day_offset":-1,"local_time":"10:00","urgency":"routine"}]}}`)
	if monthResponse.Code != http.StatusCreated {
		t.Fatalf("month expiration create status = %d, want %d; body = %s",
			monthResponse.Code, http.StatusCreated, monthResponse.Body.String())
	}
	var monthReminder model.Reminder
	decodeRoutedJSON(t, monthResponse.Body, &monthReminder)
	if monthReminder.Expiration == nil || monthReminder.NextDueAt == nil || !monthReminder.NextDueAt.Equal(monthDue.UTC()) ||
		monthReminder.Expiration.Date != monthExpirationValue ||
		monthReminder.Expiration.DatePrecision != model.ExpirationDatePrecisionMonth {
		t.Fatalf("month expiration response = %#v, want due %s", monthReminder, monthDue.UTC())
	}

	updatedMonth := monthExpiration.AddDate(0, 1, 0).Format("2006-01")
	monthPatch := routedRequest(t, httpHandler, http.MethodPatch, "/v1/reminders/"+monthReminder.ID,
		apiKeySecret, "application/merge-patch+json", `{"expiration":{"date":"`+updatedMonth+`"}}`)
	if monthPatch.Code != http.StatusOK {
		t.Fatalf("month expiration patch status = %d, want %d; body = %s", monthPatch.Code, http.StatusOK, monthPatch.Body.String())
	}
	var patchedMonth model.Reminder
	decodeRoutedJSON(t, monthPatch.Body, &patchedMonth)
	if patchedMonth.Expiration == nil || patchedMonth.Expiration.Date != updatedMonth ||
		patchedMonth.Expiration.DatePrecision != model.ExpirationDatePrecisionMonth {
		t.Fatalf("patched month expiration = %#v", patchedMonth.Expiration)
	}
	nullPrecision := routedRequest(t, httpHandler, http.MethodPatch, "/v1/reminders/"+monthReminder.ID,
		apiKeySecret, "application/merge-patch+json", `{"expiration":{"date_precision":null}}`)
	if nullPrecision.Code != http.StatusUnprocessableEntity {
		t.Fatalf("null expiration precision status = %d, want %d; body = %s",
			nullPrecision.Code, http.StatusUnprocessableEntity, nullPrecision.Body.String())
	}

	invalidExpirations := []string{
		`{"date":"2030-05","date_precision":"day","steps":[{"day_offset":-1,"local_time":"10:00","urgency":"routine"}]}`,
		`{"date":"2030-05-17","date_precision":"month","steps":[{"day_offset":-1,"local_time":"10:00","urgency":"routine"}]}`,
		`{"date":"2030-13","date_precision":"month","steps":[{"day_offset":-1,"local_time":"10:00","urgency":"routine"}]}`,
		`{"date":"2030-05","date_precision":"quarter","steps":[{"day_offset":-1,"local_time":"10:00","urgency":"routine"}]}`,
	}
	for index, invalidExpiration := range invalidExpirations {
		response := routedRequest(t, httpHandler, http.MethodPost, "/v1/reminders", apiKeySecret, "application/json",
			fmt.Sprintf(`{"idempotency_key":"invalid-expiration-%d","kind":"expiration","name":"Invalid","expiration":%s}`, index, invalidExpiration))
		if response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid expiration %d status = %d, want %d; body = %s",
				index, response.Code, http.StatusUnprocessableEntity, response.Body.String())
		}
	}

	renewedDate := expirationDate.AddDate(0, 0, 5).Format(time.DateOnly)
	renewedResponse := routedRequest(t, httpHandler, http.MethodPatch, "/v1/reminders/"+expiration.ID,
		apiKeySecret, "application/merge-patch+json", `{"expiration":{"date":"`+renewedDate+`"}}`)
	if renewedResponse.Code != http.StatusOK {
		t.Fatalf("expiration patch status = %d, want %d; body = %s", renewedResponse.Code, http.StatusOK, renewedResponse.Body.String())
	}

	listedResponse := routedRequest(t, httpHandler, http.MethodGet, "/v1/reminders?kind=expiration", apiKeySecret, "", "")
	if listedResponse.Code != http.StatusOK || !bytes.Contains(listedResponse.Body.Bytes(), []byte(renewedDate)) {
		t.Fatalf("expiration list status/body = %d/%s", listedResponse.Code, listedResponse.Body.String())
	}
}

func routedRequest(t *testing.T, handler http.Handler, method, target, bearer, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequestWithContext(context.Background(), method, target, bytes.NewBufferString(body))

	request.RemoteAddr = routedReminderRemoteAddress
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}

	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	return response
}

func routedCapabilityRequest(
	t *testing.T,
	handler http.Handler,
	method, target, responseToken, body string,
) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequestWithContext(context.Background(), method, target, bytes.NewBufferString(body))
	request.RemoteAddr = routedReminderRemoteAddress
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Anchor-Response-Token", responseToken)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	return response
}

func decodeRoutedJSON(t *testing.T, body io.Reader, destination any) {
	t.Helper()

	if err := json.NewDecoder(body).Decode(destination); err != nil {
		t.Fatalf("decode routed JSON: %v", err)
	}
}

func routedSessionRequest(
	t *testing.T,
	application *app.App,
	handler http.Handler,
	body, accessToken, csrfToken string,
	includeCSRF bool,
) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/reminders", bytes.NewBufferString(body))
	request.RemoteAddr = routedReminderRemoteAddress
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: application.AuthCookies.AccessTokenCookieName(), Value: accessToken})

	if includeCSRF {
		request.AddCookie(&http.Cookie{Name: application.AuthCookies.CSRFCookieName(), Value: csrfToken})
		request.Header.Set("X-Csrf-Token", csrfToken)
	}

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	return response
}
