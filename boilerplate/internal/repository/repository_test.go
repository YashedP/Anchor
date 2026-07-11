//nolint:wsl_v5 // Repository test helpers group setup and assertions tightly for readability.
package repository_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	dbpkg "github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

//nolint:gochecknoglobals // Test helper serializes goose package-level migration setup.
var repositoryMigrationMu sync.Mutex

type repositoryGetter interface {
	GetContext(ctx context.Context, dest any, query string, args ...any) error
}

func newRepositoryTestDB(t *testing.T) *sqlx.DB {
	t.Helper()

	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	dsn := "file:" + name + "?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

	database, err := sqlx.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})
	database.SetMaxOpenConns(1)

	repositoryMigrationMu.Lock()
	defer repositoryMigrationMu.Unlock()

	if err := dbpkg.RunMigrations(database.DB, "sqlite"); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	assertRepositoryForeignKeysEnabled(t, database)

	return database
}

func newPostgresRepositoryTestDB(t *testing.T) *sqlx.DB {
	t.Helper()

	dsn := os.Getenv("GOBOILERPLATE_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("GOBOILERPLATE_POSTGRES_TEST_DSN is not set")
	}

	database, err := sqlx.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)

	schema := fmt.Sprintf("goboilerplate_repository_test_%d", time.Now().UnixNano())
	quotedSchema := `"` + strings.ReplaceAll(schema, `"`, `""`) + `"`
	if _, err := database.ExecContext(context.Background(), "CREATE SCHEMA "+quotedSchema); err != nil {
		_ = database.Close()
		t.Fatalf("create postgres schema: %v", err)
	}
	if _, err := database.ExecContext(context.Background(), "SET search_path TO "+quotedSchema); err != nil {
		_ = database.Close()
		t.Fatalf("set postgres search path: %v", err)
	}

	t.Cleanup(func() {
		_, _ = database.ExecContext(context.Background(), "SET search_path TO public")
		_, _ = database.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE")
		_ = database.Close()
	})

	repositoryMigrationMu.Lock()
	defer repositoryMigrationMu.Unlock()

	if err := dbpkg.RunMigrations(database.DB, "pgx"); err != nil {
		t.Fatalf("run postgres migrations: %v", err)
	}

	return database
}

func primePostgresConnectionPool(t *testing.T, database *sqlx.DB, count int) {
	t.Helper()

	var schema string
	if err := database.GetContext(context.Background(), &schema, `SELECT current_schema()`); err != nil {
		t.Fatalf("load postgres test schema: %v", err)
	}
	database.SetMaxOpenConns(count)
	database.SetMaxIdleConns(count)
	connections := make([]*sqlx.Conn, 0, count)
	for range count {
		connection, err := database.Connx(context.Background())
		if err != nil {
			t.Fatalf("open priming connection: %v", err)
		}
		connections = append(connections, connection)
	}
	for index, connection := range connections {
		if _, err := connection.ExecContext(context.Background(), `SET search_path TO "`+schema+`"`); err != nil {
			t.Fatalf("set connection %d search path: %v", index, err)
		}
	}
	for _, connection := range connections {
		if err := connection.Close(); err != nil {
			t.Fatalf("close priming connection: %v", err)
		}
	}
}

func repositoryTestNow() time.Time {
	return time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
}

func mustExec(t *testing.T, database *sqlx.DB, query string, args ...any) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec query %q: %v", query, err)
	}
}

func mustCount(t *testing.T, database *sqlx.DB, query string, args ...any) int {
	t.Helper()

	var count int
	if err := database.GetContext(context.Background(), &count, query, args...); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}

	return count
}

func assertRepositoryForeignKeysEnabled(t *testing.T, database *sqlx.DB) {
	t.Helper()

	var foreignKeys int
	if err := database.GetContext(context.Background(), &foreignKeys, "PRAGMA foreign_keys"); err != nil {
		t.Fatalf("read PRAGMA foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", foreignKeys)
	}
}

func seedUser(t *testing.T, database *sqlx.DB, id string) {
	t.Helper()

	seedUserWithEmail(t, database, id, id+"@example.com")
}

func seedUserWithEmail(t *testing.T, database *sqlx.DB, id, email string) {
	t.Helper()

	now := repositoryTestNow()
	passwordHash := "hash-" + id
	mustExec(
		t,
		database,
		`INSERT INTO users (id, email, password_hash, created_at) VALUES ($1, $2, $3, $4)`,
		id,
		email,
		&passwordHash,
		timestamp.From(now),
	)
}

func seedSubscription(t *testing.T, database *sqlx.DB, id, userID string) *model.Subscription {
	t.Helper()

	now := repositoryTestNow()
	sub := &model.Subscription{
		ID:        id,
		UserID:    userID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: timestamp.From(now),
		UpdatedAt: timestamp.From(now),
	}
	mustExec(
		t,
		database,
		`INSERT INTO subscriptions (
			id, user_id, plan_id, status, provider,
			provider_customer_id, provider_subscription_id, current_period_end,
			cancel_at_period_end, amount, currency, interval,
			latest_provider_event_at, latest_provider_event_rank,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		sub.ID,
		sub.UserID,
		sub.PlanID,
		sub.Status,
		sub.Provider,
		sub.ProviderCustomerID,
		sub.ProviderSubscriptionID,
		sub.CurrentPeriodEnd,
		sub.CancelAtPeriodEnd,
		sub.Amount,
		sub.Currency,
		sub.Interval,
		sub.LatestProviderEventAt,
		sub.LatestProviderEventRank,
		sub.CreatedAt,
		sub.UpdatedAt,
	)

	return sub
}

func seedSession(t *testing.T, database *sqlx.DB, id, userID, tokenHash string) {
	t.Helper()

	now := repositoryTestNow()
	session := &model.Session{
		ID:                   id,
		UserID:               userID,
		TokenHash:            tokenHash,
		UserAgent:            "repository-test-agent",
		IPAddress:            "203.0.113.10",
		ExpiresAt:            timestamp.From(now.Add(24 * time.Hour)),
		CreatedAt:            timestamp.From(now),
		LastSeenAt:           timestamp.From(now),
		RecentAuthVerifiedAt: timestamp.From(now),
	}
	mustExec(
		t,
		database,
		`INSERT INTO sessions (
			id, user_id, token_hash, user_agent, ip_address, expires_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		session.ID,
		session.UserID,
		session.TokenHash,
		session.UserAgent,
		session.IPAddress,
		session.ExpiresAt,
		session.CreatedAt,
		session.LastSeenAt,
		session.RecentAuthVerifiedAt,
	)
}

func seedToken(t *testing.T, database *sqlx.DB, id, userID string, tokenType model.TokenType, tokenHash string, expiresAt time.Time) *model.Token {
	t.Helper()

	return seedTokenWithSession(t, database, id, userID, "", tokenType, tokenHash, expiresAt)
}

func seedTokenWithSession(t *testing.T, database *sqlx.DB, id, userID, sessionID string, tokenType model.TokenType, tokenHash string, expiresAt time.Time) *model.Token {
	t.Helper()

	var tokenSessionID *string
	if sessionID != "" {
		tokenSessionID = &sessionID
	}

	token := &model.Token{
		ID:        id,
		UserID:    userID,
		SessionID: tokenSessionID,
		Type:      tokenType,
		TokenHash: tokenHash,
		ExpiresAt: timestamp.From(expiresAt),
		CreatedAt: timestamp.From(repositoryTestNow()),
	}
	mustExec(
		t,
		database,
		`INSERT INTO tokens (id, user_id, session_id, type, token_hash, expires_at, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		token.ID,
		token.UserID,
		token.SessionID,
		token.Type,
		token.TokenHash,
		token.ExpiresAt,
		token.CreatedAt,
	)

	return token
}

func seedAuthGrant(t *testing.T, database *sqlx.DB, id, userID, tokenHash string) *model.AuthGrant {
	t.Helper()

	grant := &model.AuthGrant{
		ID:        id,
		UserID:    userID,
		Type:      model.AuthGrantTypePasswordReset,
		TokenHash: tokenHash,
		ExpiresAt: timestamp.From(repositoryTestNow().Add(time.Hour)),
		CreatedAt: timestamp.From(repositoryTestNow()),
	}
	mustExec(
		t,
		database,
		`INSERT INTO auth_grants (id, user_id, type, token_hash, expires_at, created_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		grant.ID,
		grant.UserID,
		grant.Type,
		grant.TokenHash,
		grant.ExpiresAt,
		grant.CreatedAt,
	)

	return grant
}

func seedAuthIdentity(t *testing.T, database *sqlx.DB, id, userID string, provider model.OAuthProvider, subject string) {
	t.Helper()

	now := repositoryTestNow()
	identity := &model.AuthIdentity{
		ID:              id,
		UserID:          userID,
		Provider:        provider,
		ProviderSubject: subject,
		ProviderEmail:   fmt.Sprintf("%s-%s@example.com", userID, provider),
		CreatedAt:       timestamp.From(now),
		UpdatedAt:       timestamp.From(now),
	}
	mustExec(
		t,
		database,
		`INSERT INTO auth_identities (
			id, user_id, provider, provider_subject, provider_email,
			created_at, updated_at, last_used_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		identity.ID,
		identity.UserID,
		identity.Provider,
		identity.ProviderSubject,
		identity.ProviderEmail,
		identity.CreatedAt,
		identity.UpdatedAt,
		identity.LastUsedAt,
	)
}

func seedLoginAttempt(t *testing.T, database *sqlx.DB, id, userID, secretHash, magicTokenHash string) *model.LoginAttempt {
	t.Helper()

	attempt := &model.LoginAttempt{
		ID:             id,
		UserID:         stringPtr(userID),
		Email:          id + "@example.com",
		Purpose:        model.LoginAttemptPurposeSignIn,
		SecretHash:     secretHash,
		MagicTokenHash: magicTokenHash,
		Status:         model.LoginAttemptStatusPending,
		ExpiresAt:      timestamp.From(repositoryTestNow().Add(time.Hour)),
		CreatedAt:      timestamp.From(repositoryTestNow()),
	}
	mustExec(
		t,
		database,
		`INSERT INTO login_attempts (
			id, user_id, session_id, email, purpose, secret_hash, magic_token_hash, status,
			expires_at, approved_at, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		attempt.ID,
		attempt.UserID,
		attempt.SessionID,
		attempt.Email,
		attempt.Purpose,
		attempt.SecretHash,
		attempt.MagicTokenHash,
		attempt.Status,
		attempt.ExpiresAt,
		attempt.ApprovedAt,
		attempt.CreatedAt,
	)

	return attempt
}

func seedGoal(t *testing.T, database *sqlx.DB, id, userID, title string, currentStep int, status model.GoalStatus) {
	t.Helper()

	now := repositoryTestNow().Add(time.Duration(currentStep) * time.Minute)
	goal := &model.Goal{
		ID:          id,
		UserID:      userID,
		Title:       title,
		Description: "Description for " + title,
		Status:      status,
		CurrentStep: currentStep,
		CreatedAt:   timestamp.From(now),
		UpdatedAt:   timestamp.From(now),
	}
	mustExec(
		t,
		database,
		`INSERT INTO goals (id, user_id, title, description, status, current_step, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		goal.ID,
		goal.UserID,
		goal.Title,
		goal.Description,
		goal.Status,
		goal.CurrentStep,
		goal.CreatedAt,
		goal.UpdatedAt,
	)
}

func seedFile(t *testing.T, database *sqlx.DB, id, userID, ownerID string, fileType model.FileType, createdAt time.Time) *model.File {
	t.Helper()

	file := &model.File{
		ID:           id,
		UserID:       userID,
		OwnerType:    "user",
		OwnerID:      ownerID,
		Type:         fileType,
		Filename:     id + ".png",
		OriginalName: id + "-original.png",
		MimeType:     "image/png",
		Size:         42,
		StoragePath:  "avatars/" + id + ".png",
		CreatedAt:    timestamp.From(createdAt),
	}
	mustExec(
		t,
		database,
		`INSERT INTO files (
			id, user_id, owner_type, owner_id, type, filename, original_name,
			mime_type, size, storage_path, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		file.ID,
		file.UserID,
		file.OwnerType,
		file.OwnerID,
		file.Type,
		file.Filename,
		file.OriginalName,
		file.MimeType,
		file.Size,
		file.StoragePath,
		file.CreatedAt,
	)

	return file
}

func stringPtr(value string) *string {
	return &value
}
