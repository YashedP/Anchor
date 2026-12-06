//nolint:wsl_v5 // Service tests group setup, action, and assertions tightly for readability.
package service_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func openAccountHooksDatabase(t *testing.T) *sqlx.DB {
	t.Helper()

	database, err := db.Init(context.Background(), "sqlite", filepath.Join(t.TempDir(), "hooks.db"))
	if err != nil {
		t.Fatalf("db.Init() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	if err := db.RunMigrations(database.DB, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}

	return database
}

func inAccountHooksTx(ctx context.Context, t *testing.T, database *sqlx.DB, run func(tx *sqlx.Tx) error) {
	t.Helper()

	tx, err := database.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTxx() error = %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := run(tx); err != nil {
		t.Fatalf("hook error = %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit() error = %v", err)
	}
}

func TestAccountHooksProvisionAndNameAccounts(t *testing.T) { //nolint:paralleltest // goose keeps package-level migration state.
	ctx := context.Background()
	database := openAccountHooksDatabase(t)
	hooks := service.NewAccountHooks(repository.NewProfileRepository(database))
	now := timestamp.Now()

	if _, err := database.ExecContext(ctx, `INSERT INTO users (id, email, created_at) VALUES ($1, $2, $3)`, serviceTestUserID, "user@example.com", now); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	inAccountHooksTx(ctx, t, database, func(tx *sqlx.Tx) error {
		return hooks.ProvisionAccount(ctx, tx, serviceTestUserID, now)
	})

	profile := &model.Profile{}
	if err := database.GetContext(ctx, profile, `SELECT id, user_id, name, created_at, updated_at FROM profiles WHERE user_id = $1`, serviceTestUserID); err != nil {
		t.Fatalf("load provisioned profile: %v", err)
	}
	if profile.ID == "" || profile.Name != "" || profile.CreatedAt != now || profile.UpdatedAt != now {
		t.Fatalf("provisioned profile = %#v, want an empty profile created now", profile)
	}

	var plan, status, provider string
	if err := database.QueryRowxContext(ctx, `SELECT plan_id, status, provider FROM subscriptions WHERE user_id = $1`, serviceTestUserID).Scan(&plan, &status, &provider); err != nil {
		t.Fatalf("load provisioned subscription: %v", err)
	}
	if plan != string(model.SubscriptionPlanFree) || status != string(model.SubscriptionStatusActive) || provider != string(model.ProviderNone) {
		t.Fatalf("provisioned subscription = %s/%s/%s, want an active free subscription without a provider", plan, status, provider)
	}

	assertNames := func(t *testing.T, wantGreeting, wantProfileName string) {
		t.Helper()

		var greeting string
		inAccountHooksTx(ctx, t, database, func(tx *sqlx.Tx) error {
			name, err := hooks.EmailChangeDisplayName(ctx, tx, serviceTestUserID)
			if err != nil {
				return fmt.Errorf("email change display name: %w", err)
			}
			greeting = name

			return nil
		})
		profileName, err := hooks.ProfileName(ctx, serviceTestUserID)
		if greeting != wantGreeting || err != nil || profileName != wantProfileName {
			t.Fatalf("names = %q, %q, %v; want %q and %q", greeting, profileName, err, wantGreeting, wantProfileName)
		}
	}

	assertNames(t, "User", "")

	if _, err := database.ExecContext(ctx, `UPDATE profiles SET name = $1 WHERE user_id = $2`, serviceTestDisplayName, serviceTestUserID); err != nil {
		t.Fatalf("name profile: %v", err)
	}
	assertNames(t, serviceTestDisplayName, serviceTestDisplayName)

	if _, err := hooks.ProfileName(ctx, "missing-user"); !errors.Is(err, repository.ErrProfileNotFound) {
		t.Fatalf("ProfileName(missing) error = %v, want ErrProfileNotFound", err)
	}
}
