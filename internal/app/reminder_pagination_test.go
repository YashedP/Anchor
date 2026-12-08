//nolint:paralleltest,wsl_v5 // Routed pagination tests share one migrated application and owner.
package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/routes"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestRoutedReminderDatePagination(t *testing.T) {
	for _, driver := range []string{"sqlite", "pgx"} {
		t.Run(driver, func(t *testing.T) {
			testRoutedReminderDatePagination(t, reminderPaginationConfig(t, driver))
		})
	}
}

func reminderPaginationConfig(t *testing.T, driver string) *config.Config {
	t.Helper()
	if driver == "sqlite" {
		return testConfig(driver, filepath.Join(t.TempDir(), "pagination.db"))
	}
	dsn := os.Getenv("GOBOILERPLATE_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("GOBOILERPLATE_POSTGRES_TEST_DSN is not set")
	}
	administrator, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatalf("open PostgreSQL: %v", err)
	}
	t.Cleanup(func() { _ = administrator.Close() })
	schema := fmt.Sprintf("anchor_pagination_%d", time.Now().UnixNano())
	quotedSchema := `"` + schema + `"`
	if _, err := administrator.ExecContext(context.Background(), "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create pagination schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = administrator.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE")
	})
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}

	return testConfig(driver, dsn+separator+"search_path="+url.QueryEscape(schema))
}

func testRoutedReminderDatePagination(t *testing.T, cfg *config.Config) {
	t.Helper()
	cfg.APIKeyPerKeyRateLimitRequests = 1000
	cfg.APIKeyPerUserRateLimitRequests = 1000

	application, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })

	const owner = "pagination-owner"
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := application.DB.ExecContext(context.Background(),
		`INSERT INTO users (id,email,password_hash,created_at) VALUES ($1,$2,$3,$4)`,
		owner, "pagination@example.test", "password-hash", timestamp.From(now)); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	token, userKey := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := application.AnchorService.UpdateSettings(context.Background(), owner, service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}
	key, err := application.APIKeyService.Create(context.Background(), service.APIKeyCreateInput{
		UserID: owner, Name: "pagination", Actions: []string{string(model.APIActionAnchorRead), string(model.APIActionAnchorManage)},
	})
	if err != nil {
		t.Fatalf("Create(API key) error = %v", err)
	}
	// Use the production router, including authentication, validation, and SQL.
	handler := routes.SetupRoutes(application)

	for _, kind := range []model.ReminderKind{model.ReminderKindOneTime, model.ReminderKindExpiration} {
		t.Run(string(kind), func(t *testing.T) {
			sortBy := "due_at"
			if kind == model.ReminderKindExpiration {
				sortBy = "expiration_date"
			}
			items := createPaginationReminders(t, handler, key.Secret, kind, now)

			for _, direction := range []string{"asc", "desc"} {
				expected := slices.Clone(items)
				if direction == "desc" {
					slices.Reverse(expected)
				}
				for _, limit := range []int{25, 50, 100} {
					t.Run(fmt.Sprintf("%s/%d", direction, limit), func(t *testing.T) {
						query := url.Values{"kind": {string(kind)}, "sort": {sortBy}, "direction": {direction}, "limit": {strconv.Itoa(limit)}}
						assertReminderPages(t, handler, key.Secret, query, expected)
					})
				}
			}
		})
	}

	for _, query := range []string{
		"sort=due_at", "kind=birthday&sort=due_at", "kind=expiration&sort=due_at",
		"kind=one_time&sort=expiration_date", "sort=unknown", "direction=unknown",
	} {
		response := routedRequest(t, handler, http.MethodGet, "/v1/reminders?"+query, key.Secret, "", "")
		if response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid query %q: status %d, body %s", query, response.Code, response.Body.String())
		}
	}
}

func displayExpirationDate(item *model.Reminder) string {
	if item.Expiration.DatePrecision == model.ExpirationDatePrecisionMonth {
		return item.Expiration.Date + "-01"
	}

	return item.Expiration.Date
}

func assertReminderPages(t *testing.T, handler http.Handler, secret string, query url.Values, expected []*model.Reminder) {
	t.Helper()
	read := func() service.ReminderListPage {
		response := routedRequest(t, handler, http.MethodGet, "/v1/reminders?"+query.Encode(), secret, "", "")
		if response.Code != http.StatusOK {
			t.Fatalf("list: status %d, body %s", response.Code, response.Body.String())
		}
		var page service.ReminderListPage
		decodeRoutedJSON(t, response.Body, &page)
		if page.TotalCount != len(expected) {
			t.Fatalf("total = %d, want %d", page.TotalCount, len(expected))
		}

		return page
	}

	var pages []service.ReminderListPage
	var received []string
	for {
		page := read()
		pages = append(pages, page)
		for _, item := range page.Items {
			received = append(received, item.ID)
		}
		if page.NextCursor == "" {
			break
		}
		if len(pages) > len(expected) {
			t.Fatal("pagination did not terminate")
		}
		query.Set("cursor", page.NextCursor)
	}
	want := make([]string, len(expected))
	for index, item := range expected {
		want[index] = item.ID
	}
	if !slices.Equal(received, want) {
		t.Fatalf("forward order = %v, want %v", received, want)
	}
	for index := len(pages) - 1; index > 0; index-- {
		query.Set("cursor", pages[index].PreviousCursor)
		previous := read()
		if len(previous.Items) != len(pages[index-1].Items) {
			t.Fatalf("previous page length = %d, want %d", len(previous.Items), len(pages[index-1].Items))
		}
		for itemIndex, item := range previous.Items {
			if item.ID != pages[index-1].Items[itemIndex].ID {
				t.Fatalf("previous page item %d = %s, want %s", itemIndex, item.ID, pages[index-1].Items[itemIndex].ID)
			}
		}
	}

	// A cursor must not be replayed under a different ordering or filter.
	if len(pages) > 1 {
		query.Set("cursor", pages[0].NextCursor)
		opposite := "asc"
		if query.Get("direction") == "asc" {
			opposite = "desc"
		}
		for _, change := range []struct{ key, value string }{{"direction", opposite}, {"sort", "created_at"}, {"q", "Dated"}, {"limit", "1"}} {
			changed := query.Clone()
			changed.Set(change.key, change.value)
			response := routedRequest(t, handler, http.MethodGet, "/v1/reminders?"+changed.Encode(), secret, "", "")
			if response.Code != http.StatusUnprocessableEntity {
				t.Fatalf("changed cursor %s: status %d", change.key, response.Code)
			}
		}
	}
}

func createPaginationReminders(t *testing.T, handler http.Handler, secret string, kind model.ReminderKind, now time.Time) []*model.Reminder {
	t.Helper()
	items := make([]*model.Reminder, 0, 60)
	for index := range 60 {
		// Interleave batches and share dates across page boundaries.
		day := ((index%30)*2 + index/30) / 3
		due := now.AddDate(0, 0, day+2)
		body := map[string]any{
			"idempotency_key": fmt.Sprintf("%s-%d", kind, index), "kind": kind,
			"name": fmt.Sprintf("Dated item %02d", index),
		}
		if index%3 == 0 {
			body["state"] = "paused"
		}
		if kind == model.ReminderKindOneTime {
			body["due_at"] = timestamp.From(due)
		} else {
			date := due.Format(time.DateOnly)
			precision := model.ExpirationDatePrecisionDay
			if index%4 == 0 {
				date = due.Format("2006-01")
				precision = model.ExpirationDatePrecisionMonth
			}
			body["expiration"] = map[string]any{
				"date": date, "date_precision": precision,
				"steps": []model.CalendarAlertStep{{DayOffset: -index % 3, LocalTime: "10:00", Urgency: model.UrgencyRoutine}},
			}
		}
		raw, marshalErr := json.Marshal(body)
		if marshalErr != nil {
			t.Fatalf("marshal create: %v", marshalErr)
		}
		response := routedRequest(t, handler, http.MethodPost, "/v1/reminders", secret, "application/json", string(raw))
		if response.Code != http.StatusCreated {
			t.Fatalf("create %d: status %d, body %s", index, response.Code, response.Body.String())
		}
		var item model.Reminder
		decodeRoutedJSON(t, response.Body, &item)
		items = append(items, &item)
	}
	slices.SortFunc(items, func(a, b *model.Reminder) int {
		var comparison int
		if kind == model.ReminderKindOneTime {
			comparison = a.DueAt.Compare(b.DueAt.Time)
		} else {
			comparison = strings.Compare(displayExpirationDate(a), displayExpirationDate(b))
		}
		if comparison != 0 {
			return comparison
		}

		return strings.Compare(a.ID, b.ID)
	})

	return items
}
