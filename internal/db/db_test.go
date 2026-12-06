//nolint:paralleltest,testpackage,wsl_v5 // Migration tests mutate goose package-level state and need unexported helpers.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

func TestNormalizeConnectionSQLitePragmas(t *testing.T) {
	tests := []struct {
		name       string
		driver     string
		connection string
		want       string
	}{
		{
			name:       "non sqlite unchanged",
			driver:     "pgx",
			connection: "postgres://example.test/db",
			want:       "postgres://example.test/db",
		},
		{
			name:       "sqlite without query appends busy timeout then foreign keys",
			driver:     "sqlite",
			connection: "data/app.db",
			want:       "data/app.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "sqlite with query preserves existing parameters",
			driver:     "sqlite",
			connection: "file:test.db?cache=shared",
			want:       "file:test.db?cache=shared&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "sqlite trailing question mark",
			driver:     "sqlite",
			connection: "file:test.db?",
			want:       "file:test.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "sqlite trailing ampersand",
			driver:     "sqlite",
			connection: "file:test.db?cache=shared&",
			want:       "file:test.db?cache=shared&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "existing busy timeout is preserved",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=busy_timeout(1000)",
			want:       "file:test.db?_pragma=busy_timeout(1000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "existing foreign keys is preserved",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=foreign_keys(ON)",
			want:       "file:test.db?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)",
		},
		{
			name:       "lookalike foreign key does not suppress enforcement",
			driver:     "sqlite",
			connection: "file:test.db?not_foreign_keys=1",
			want:       "file:test.db?not_foreign_keys=1&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "disabled foreign keys are overridden last",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=foreign_keys(0)",
			want:       "file:test.db?_pragma=foreign_keys(0)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "encoded case variant is recognized",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=FoReIgN_KeYs%28ON%29",
			want:       "file:test.db?_pragma=FoReIgN_KeYs%28ON%29&_pragma=busy_timeout(5000)",
		},
		{
			name:       "later disabled duplicate is overridden",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=foreign_keys(ON)&_pragma=foreign_keys(OFF)",
			want:       "file:test.db?_pragma=foreign_keys(ON)&_pragma=foreign_keys(OFF)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeConnection(tt.driver, tt.connection)
			if got != tt.want {
				t.Fatalf("normalizeConnection() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInitSQLiteEnforcesForeignKeys(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "app.db")
	database, err := Init(context.Background(), "sqlite", databasePath+"?_pragma=foreign_keys(0)&not_foreign_keys=1")
	if err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})

	var foreignKeys int
	if err := database.GetContext(context.Background(), &foreignKeys, "PRAGMA foreign_keys"); err != nil {
		t.Fatalf("read PRAGMA foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", foreignKeys)
	}

	var busyTimeout int
	if err := database.GetContext(context.Background(), &busyTimeout, "PRAGMA busy_timeout"); err != nil {
		t.Fatalf("read PRAGMA busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("PRAGMA busy_timeout = %d, want 5000", busyTimeout)
	}

	if _, err := database.ExecContext(context.Background(), `
		CREATE TABLE parents (id TEXT PRIMARY KEY);
		CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL REFERENCES parents(id) ON DELETE CASCADE);
	`); err != nil {
		t.Fatalf("create foreign key fixture: %v", err)
	}
	if _, err := database.ExecContext(context.Background(), `INSERT INTO children (id, parent_id) VALUES ('orphan', 'missing')`); err == nil {
		t.Fatal("orphan insert through Init succeeded")
	}
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO parents (id) VALUES ('parent');
		INSERT INTO children (id, parent_id) VALUES ('child', 'parent');
		DELETE FROM parents WHERE id = 'parent';
	`); err != nil {
		t.Fatalf("exercise foreign key cascade: %v", err)
	}
	var childCount int
	if err := database.GetContext(context.Background(), &childCount, `SELECT COUNT(*) FROM children WHERE id = 'child'`); err != nil {
		t.Fatalf("count cascaded child: %v", err)
	}
	if childCount != 0 {
		t.Fatalf("cascaded child count = %d, want 0", childCount)
	}
}

func TestRunMigrationsSQLiteIdempotentAndSchemaUsable(t *testing.T) {
	database := openSQLiteMigrationDB(t)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() first error = %v", err)
	}
	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() second error = %v", err)
	}

	for _, table := range []string{
		"users",
		"profiles",
		"sessions",
		"auth_grants",
		"email_auth_challenges",
		"api_keys",
		"anchor_settings",
		"delivery_integrations",
		"automations",
		"notification_policies",
		"notification_rules",
		"one_off_reminders",
		"birthdays",
		"reminder_create_idempotency",
		"notifications",
		"notification_events",
		"notification_deliveries",
		"notification_delivery_attempts",
		"notification_response_tokens",
	} {
		assertSQLiteObjectExists(t, database, "table", table)
	}

	for _, index := range []string{
		"idx_auth_identities_provider_subject",
		"idx_auth_grants_user_type",
		"idx_api_keys_user_status",
		"idx_api_keys_user_created",
		"idx_api_keys_user_status_created",
		"idx_api_keys_user_name",
		"idx_api_keys_user_last_used",
		"idx_api_keys_user_expires",
		"idx_email_auth_challenges_expires_at",
		"idx_delivery_integrations_default",
		"idx_automations_owner_schedule",
		"idx_notification_rules_due",
		"idx_notification_rules_owner_kind",
		"idx_notification_policies_owner",
		"idx_notifications_rule_occurrence",
		"idx_notifications_owner_state_changed",
		"idx_notifications_owner_due",
		"idx_notification_events_timeline",
		"idx_notification_events_type",
		"idx_notification_events_owner_type_time",
		"idx_notification_deliveries_owner_accepted",
		"idx_notification_deliveries_owner_failed",
		"idx_notifications_owner_response_changed",
	} {
		assertSQLiteObjectExists(t, database, "index", index)
	}

	assertSQLiteColumnExists(t, database, "users", "email")
	assertSQLiteColumnExists(t, database, "api_keys", "user_id")
	assertSQLiteColumnExists(t, database, "api_keys", "key_hash")
	assertSQLiteColumnExists(t, database, "anchor_settings", "birthday_policy_id")
	assertSQLiteColumnExists(t, database, "notifications", "rule_id")
	assertSQLiteTextColumn(t, database, "users", "created_at")
	assertSQLiteTextColumn(t, database, "sessions", "expires_at")
	assertSQLiteTextColumn(t, database, "api_keys", "created_at")
	assertSQLiteTableMissing(t, database, "automation_exceptions")
	assertSQLiteTimestampTextOrdering(t, database)
	assertSQLiteForeignKeysRejectOrphans(t, database)
	assertSQLiteForeignKeysCascadeOwnedRows(t, database)
}

func TestNotificationRulesMigrationBackfillsSQLiteAutomations(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 5); err != nil {
		t.Fatalf("apply migrations through 005: %v", err)
	}
	seedAutomationExceptionMigrationFixtureWithoutException(t, database)
	seedNotificationRuleMigrationLifecycleFixtures(t, database)

	if err := goose.UpTo(database, ".", 6); err != nil {
		t.Fatalf("apply migration 006: %v", err)
	}

	var featureKind, policyID, timingStrategy string
	if err := database.QueryRowContext(context.Background(), `
		SELECT r.feature_kind, r.policy_id, p.timing_strategy
		FROM notification_rules r
		JOIN notification_policies p ON p.id=r.policy_id AND p.user_id=r.user_id
		WHERE r.id='migration-automation' AND r.user_id='migration-owner'
	`).Scan(&featureKind, &policyID, &timingStrategy); err != nil {
		t.Fatalf("load backfilled rule: %v", err)
	}
	if featureKind != "automation" || policyID != "automation-policy:migration-automation" || timingStrategy != "interval_count" {
		t.Fatalf("backfilled rule = (%q, %q, %q)", featureKind, policyID, timingStrategy)
	}

	var ruleID, occurrenceKey string
	if err := database.QueryRowContext(context.Background(), `
		SELECT rule_id, occurrence_key FROM notifications WHERE id='migration-notification'
	`).Scan(&ruleID, &occurrenceKey); err != nil {
		t.Fatalf("load backfilled notification: %v", err)
	}
	if ruleID != "migration-automation" || occurrenceKey != "legacy:migration-notification" {
		t.Fatalf("backfilled notification = (%q, %q)", ruleID, occurrenceKey)
	}

	var automationRuleCount, automationPolicyCount int
	if err := database.QueryRowContext(context.Background(), `
		SELECT
			(SELECT COUNT(*) FROM notification_rules WHERE user_id='migration-owner' AND feature_kind='automation'),
			(SELECT COUNT(*) FROM notification_policies WHERE user_id='migration-owner' AND timing_strategy='interval_count')
	`).Scan(&automationRuleCount, &automationPolicyCount); err != nil {
		t.Fatalf("count backfilled Automation foundations: %v", err)
	}
	if automationRuleCount != 3 || automationPolicyCount != 3 {
		t.Fatalf("backfilled foundations = rules %d policies %d, want 3/3", automationRuleCount, automationPolicyCount)
	}

	var lifecycleCount, directRuleCount, receiptCount int
	if err := database.QueryRowContext(context.Background(), `
		SELECT
			(SELECT COUNT(*) FROM notifications WHERE id IN
				('migration-snoozed','migration-exhausted','migration-emergency') AND rule_id=automation_id),
			(SELECT COUNT(*) FROM notifications WHERE id='migration-direct' AND rule_id IS NULL),
			(SELECT COUNT(*) FROM notification_deliveries WHERE id='migration-emergency-delivery'
				AND state='accepted' AND provider_receipt='receipt-migration')
	`).Scan(&lifecycleCount, &directRuleCount, &receiptCount); err != nil {
		t.Fatalf("load upgraded lifecycle fixtures: %v", err)
	}
	if lifecycleCount != 3 || directRuleCount != 1 || receiptCount != 1 {
		t.Fatalf("upgraded lifecycle fixtures = lifecycle %d direct %d receipt %d, want 3/1/1",
			lifecycleCount, directRuleCount, receiptCount)
	}
	assertMigrationFixturePreserved(t, database)
}

func TestExpirationReminderMigrationPreservesSQLiteData(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 6); err != nil {
		t.Fatalf("apply migrations through 006: %v", err)
	}
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id,email,created_at) VALUES
			('expiration-migration-owner','expiration-migration@example.com','2026-07-25T12:00:00Z');
		INSERT INTO notification_policies
			(id,user_id,timing_strategy,configuration,revision,created_at,updated_at) VALUES
			('expiration-existing-policy','expiration-migration-owner','interval_count',
			'{"version":1,"response_requirement":"complete","initial_urgency":"routine","maximum_urgency":"routine","emergency_escalation_enabled":false,"skip_enabled":true,"snooze_enabled":true,"repeat_seconds":60,"completion_grace_seconds":300,"maximum_prompts":1,"overlap_enabled":false}',
			1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO notification_rules
			(id,user_id,feature_kind,state,policy_id,next_due_at,revision,created_at,updated_at) VALUES
			('expiration-existing-rule','expiration-migration-owner','one_time','active','expiration-existing-policy',
			'2026-08-01T10:00:00Z',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO one_off_reminders
			(rule_id,user_id,name,message,due_at,created_at,updated_at) VALUES
			('expiration-existing-rule','expiration-migration-owner','Existing','Existing',
			'2026-08-01T10:00:00Z','2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
	`); err != nil {
		t.Fatalf("seed pre-expiration migration fixture: %v", err)
	}

	if err := goose.UpTo(database, ".", 7); err != nil {
		t.Fatalf("apply migration 007: %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "expirations")
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO notification_policies
			(id,user_id,timing_strategy,configuration,revision,created_at,updated_at) VALUES
			('expiration-calendar-policy','expiration-migration-owner','calendar_steps',
			'{"version":1,"steps":[{"day_offset":-7,"local_time":"10:00","urgency":"routine"}],"emergency_escalation_enabled":false,"completion_grace_seconds":300}',
			1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO notification_rules
			(id,user_id,feature_kind,state,policy_id,next_due_at,revision,created_at,updated_at) VALUES
			('expiration-calendar-rule','expiration-migration-owner','expiration','active','expiration-calendar-policy',
			'2034-05-10T10:00:00Z',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO expirations
			(rule_id,user_id,name,expiration_date,occurrence_generation,created_at,updated_at) VALUES
			('expiration-calendar-rule','expiration-migration-owner','Passport','2034-05-17',1,
			'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
	`); err != nil {
		t.Fatalf("seed migration 007 expiration fixture: %v", err)
	}
	if err := goose.UpTo(database, ".", 8); err != nil {
		t.Fatalf("apply migration 008: %v", err)
	}
	var precision string
	if err := database.QueryRowContext(context.Background(), `SELECT date_precision FROM expirations
		WHERE rule_id='expiration-calendar-rule'`).Scan(&precision); err != nil || precision != "day" {
		t.Fatalf("backfilled date precision = %q, %v, want day", precision, err)
	}
	var count int
	if err := database.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM one_off_reminders
		WHERE rule_id='expiration-existing-rule'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("preserved one-time reminder count/error = %d/%v", count, err)
	}
}

func TestNotificationRuleOwnerAssociationsSQLite(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id,email,created_at) VALUES
			('rule-owner-a','rule-owner-a@example.com','2026-07-25T12:00:00Z'),
			('rule-owner-b','rule-owner-b@example.com','2026-07-25T12:00:00Z');
		INSERT INTO notification_policies
			(id,user_id,timing_strategy,configuration,revision,created_at,updated_at) VALUES
			('policy-a','rule-owner-a','calendar_steps','{"version":1}',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z'),
			('policy-b','rule-owner-b','calendar_steps','{"version":1}',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO anchor_settings
			(user_id,home_timezone,quiet_start,quiet_end,default_delivery_policy,created_at,updated_at) VALUES
			('rule-owner-a','UTC','22:00','07:00','{"version":1}','2026-07-25T12:00:00Z','2026-07-25T12:00:00Z'),
			('rule-owner-b','UTC','22:00','07:00','{"version":1}','2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO notification_rules
			(id,user_id,feature_kind,state,policy_id,next_due_at,revision,created_at,updated_at) VALUES
			('rule-a','rule-owner-a','birthday','active','policy-a','2026-08-01T10:00:00Z',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z'),
			('rule-b','rule-owner-b','birthday','active','policy-b','2026-08-01T10:00:00Z',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
	`); err != nil {
		t.Fatalf("seed owner association fixture: %v", err)
	}

	if _, err := database.ExecContext(context.Background(), `UPDATE anchor_settings
		SET birthday_policy_id='policy-b' WHERE user_id='rule-owner-a'`); err == nil {
		t.Fatal("cross-owner birthday policy association succeeded")
	}
	if _, err := database.ExecContext(context.Background(), `INSERT INTO reminder_create_idempotency
		(user_id,idempotency_key,canonical_request_hash,reminder_id,created_at)
		VALUES ('rule-owner-a','cross-owner','hash','rule-b','2026-07-25T12:00:00Z')`); err == nil {
		t.Fatal("cross-owner reminder idempotency association succeeded")
	}
	if _, err := database.ExecContext(context.Background(), `INSERT INTO notifications
		(id,public_id,user_id,origin,rule_id,idempotency_key,canonical_request_hash,title,message,
		source_metadata,policy_snapshot,current_urgency,state,state_changed_at,configured_timezone,
		due_at,created_at,updated_at) VALUES
		('cross-owner-notification','cross-owner-public','rule-owner-a','reminder','rule-b','cross-owner','hash',
		'Cross owner','Must fail','{"version":1}','{"version":1}','routine','queued','2026-07-25T12:00:00Z',
		'UTC','2026-08-01T10:00:00Z','2026-07-25T12:00:00Z','2026-07-25T12:00:00Z')`); err == nil {
		t.Fatal("cross-owner notification rule association succeeded")
	}
}

func TestRemoveAutomationExceptionsMigrationPreservesSQLiteData(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 1); err != nil {
		t.Fatalf("apply migration 001: %v", err)
	}
	seedAutomationExceptionMigrationFixture(t, database)
	assertSQLiteObjectExists(t, database, "table", "automation_exceptions")

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("apply migrations 002 through 005: %v", err)
	}
	assertSQLiteTableMissing(t, database, "automation_exceptions")
	assertMigrationFixturePreserved(t, database)
	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("repeat migration startup: %v", err)
	}
}

func TestDashboardAnalyticsMigrationPreservesSQLiteData(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 1); err != nil {
		t.Fatalf("apply migration 001: %v", err)
	}
	seedAutomationExceptionMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 3); err != nil {
		t.Fatalf("apply through migration 003: %v", err)
	}
	assertMigrationFixturePreserved(t, database)

	if err := goose.UpTo(database, ".", 4); err != nil {
		t.Fatalf("apply migration 004: %v", err)
	}
	assertMigrationFixturePreserved(t, database)
	for _, index := range []string{
		"idx_notification_events_owner_type_time",
		"idx_notification_deliveries_owner_accepted",
		"idx_notification_deliveries_owner_failed",
		"idx_notifications_owner_response_changed",
	} {
		assertSQLiteObjectExists(t, database, "index", index)
	}
}

func TestAPIKeyListIndexesMigrationPreservesSQLiteData(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 4); err != nil {
		t.Fatalf("apply migrations through 004: %v", err)
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('api-index-user', 'api-index@example.com', '2026-07-25T12:00:00Z');
		INSERT INTO api_keys (
			id, key_id, user_id, name, key_prefix, key_hash,
			hash_version, actions, status, created_at, updated_at
		) VALUES (
			'api-index-key', 'akindex', 'api-index-user', 'Index Key',
			'anchor_akindex', 'api-index-hash', 1, '["anchor:read"]',
			'active', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'
		);
	`); err != nil {
		t.Fatalf("seed API key index migration fixture: %v", err)
	}

	if err := goose.UpTo(database, ".", 5); err != nil {
		t.Fatalf("apply migration 005: %v", err)
	}

	var name string
	if err := database.QueryRowContext(
		context.Background(),
		`SELECT name FROM api_keys WHERE id='api-index-key'`,
	).Scan(&name); err != nil {
		t.Fatalf("load preserved API key: %v", err)
	}
	if name != "Index Key" {
		t.Fatalf("preserved API key name = %q, want Index Key", name)
	}
	for _, index := range []string{
		"idx_api_keys_user_created",
		"idx_api_keys_user_status_created",
		"idx_api_keys_user_name",
		"idx_api_keys_user_last_used",
		"idx_api_keys_user_expires",
	} {
		assertSQLiteObjectExists(t, database, "index", index)
	}
}

func TestMigrateDownSQLiteBaselineAndBackUp(t *testing.T) {
	database := openSQLiteMigrationDB(t)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "api_keys")
	assertSQLiteObjectExists(t, database, "table", "anchor_settings")
	assertSQLiteTableMissing(t, database, "automation_exceptions")
	assertSQLiteTextColumn(t, database, "profiles", "onboarded_at")
	assertSQLiteObjectExists(t, database, "table", "superseded_refresh_tokens")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 012 error = %v", err)
	}
	assertSQLiteTextColumn(t, database, "users", "onboarded_at")
	if _, exists := sqliteColumnInfoIfExists(t, database, "profiles", "onboarded_at"); exists {
		t.Fatal("profiles.onboarded_at survived rolling back migration 012")
	}

	// 011 changes data only, so stepping it down leaves the 010 schema.
	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 011 error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "superseded_refresh_tokens")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 010 error = %v", err)
	}
	assertSQLiteTableMissing(t, database, "superseded_refresh_tokens")
	assertSQLiteTextColumn(t, database, "sessions", "rotated_at")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 009 error = %v", err)
	}
	if _, exists := sqliteColumnInfoIfExists(t, database, "sessions", "previous_token_hash"); exists {
		t.Fatal("sessions.previous_token_hash survived rolling back migration 009")
	}

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 008 error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "expirations")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 007 error = %v", err)
	}
	assertSQLiteTableMissing(t, database, "expirations")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 006 error = %v", err)
	}
	assertSQLiteTableMissing(t, database, "notification_rules")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 005 error = %v", err)
	}
	assertSQLiteObjectMissing(t, database, "index", "idx_api_keys_user_created")
	assertSQLiteTableMissing(t, database, "automation_exceptions")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 004 error = %v", err)
	}
	assertSQLiteTableMissing(t, database, "automation_exceptions")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 003 error = %v", err)
	}
	assertSQLiteTableMissing(t, database, "automation_exceptions")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 002 error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "automation_exceptions")
	assertSQLiteObjectExists(t, database, "table", "anchor_settings")
	assertSQLiteObjectExists(t, database, "table", "api_keys")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() migration 001 error = %v", err)
	}
	assertSQLiteTableMissing(t, database, "anchor_settings")
	assertSQLiteTableMissing(t, database, "api_keys")

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() after down error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "api_keys")
	assertSQLiteObjectExists(t, database, "table", "anchor_settings")
	assertSQLiteTableMissing(t, database, "automation_exceptions")
	assertSQLiteObjectExists(t, database, "index", "idx_api_keys_user_created")
}

func TestInitialSchemaEnforcesCanonicalEmailAndAuthArtifactConstraints(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}

	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('security-user', 'user@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO email_auth_challenges (
			id, user_id, email, purpose, browser_secret_hash, code_hash, expires_at, created_at
		) VALUES (
			'old-challenge', 'security-user', 'user@example.com', 'password_reset',
			'old-browser-hash', 'old-code-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z'
		);
		INSERT INTO auth_grants (id, user_id, type, token_hash, expires_at, created_at)
		VALUES ('old-grant', 'security-user', 'password_reset', 'old-grant-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z');
	`)
	if err != nil {
		t.Fatalf("seed constrained auth state: %v", err)
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('duplicate-user', 'user@example.com', '2026-07-05T15:19:23Z')
	`); err == nil {
		t.Fatal("duplicate email succeeded, want unique constraint error")
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO email_auth_challenges (
			id, user_id, email, purpose, browser_secret_hash, code_hash, expires_at, created_at
		) VALUES (
			'duplicate-browser', 'security-user', 'user@example.com', 'password_reset',
			'old-browser-hash', 'new-code-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:20:23Z'
		)
	`); err == nil {
		t.Fatal("duplicate browser-secret hash succeeded, want unique constraint error")
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO auth_grants (id, user_id, type, token_hash, expires_at, created_at)
		VALUES ('new-grant', 'security-user', 'password_reset', 'new-grant-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:20:23Z')
	`); err == nil {
		t.Fatal("second auth grant of one type succeeded, want unique constraint error")
	}
}

func TestRunMigrationsPostgresCompatibility(t *testing.T) {
	dsn := os.Getenv("GOBOILERPLATE_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("GOBOILERPLATE_POSTGRES_TEST_DSN is not set")
	}

	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)

	schema := fmt.Sprintf("anchor_test_%d", time.Now().UnixNano())
	quotedSchema := quotePostgresIdent(schema)
	if _, err := database.ExecContext(context.Background(), "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create postgres schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = database.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE")
	})
	if _, err := database.ExecContext(context.Background(), "SET search_path TO "+quotedSchema); err != nil {
		t.Fatalf("set postgres search_path: %v", err)
	}

	if err := setupGoose("pgx"); err != nil {
		t.Fatalf("setupGoose(postgres) error = %v", err)
	}
	if err := goose.UpTo(database, ".", 1); err != nil {
		t.Fatalf("apply postgres migration 001: %v", err)
	}
	seedAutomationExceptionMigrationFixture(t, database)
	assertPostgresTableExists(t, database, schema, "automation_exceptions")

	if err := goose.UpTo(database, ".", 7); err != nil {
		t.Fatalf("apply postgres migrations through 007: %v", err)
	}
	assertPostgresTableMissing(t, database, schema, "automation_exceptions")
	assertMigrationFixturePreserved(t, database)
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id,email,created_at) VALUES
			('pg-expiration-migration-owner','pg-expiration-migration@example.com','2026-07-25T12:00:00Z');
		INSERT INTO notification_policies
			(id,user_id,timing_strategy,configuration,revision,created_at,updated_at) VALUES
			('pg-expiration-policy','pg-expiration-migration-owner','calendar_steps',
			'{"version":1,"steps":[{"day_offset":-7,"local_time":"10:00","urgency":"routine"}],"emergency_escalation_enabled":false,"completion_grace_seconds":300}',
			1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO notification_rules
			(id,user_id,feature_kind,state,policy_id,next_due_at,revision,created_at,updated_at) VALUES
			('pg-expiration-rule','pg-expiration-migration-owner','expiration','active','pg-expiration-policy',
			'2034-05-10T10:00:00Z',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO expirations
			(rule_id,user_id,name,expiration_date,occurrence_generation,created_at,updated_at) VALUES
			('pg-expiration-rule','pg-expiration-migration-owner','Passport','2034-05-17',1,
			'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
	`); err != nil {
		t.Fatalf("seed postgres migration 007 expiration fixture: %v", err)
	}
	if err := RunMigrations(database, "pgx"); err != nil {
		t.Fatalf("apply postgres migration 008: %v", err)
	}
	var expirationPrecision string
	if err := database.QueryRowContext(context.Background(), `SELECT date_precision FROM expirations
		WHERE rule_id='pg-expiration-rule'`).Scan(&expirationPrecision); err != nil || expirationPrecision != "day" {
		t.Fatalf("postgres backfilled date precision = %q, %v, want day", expirationPrecision, err)
	}

	assertPostgresTableExists(t, database, schema, "users")
	assertPostgresTableExists(t, database, schema, "api_keys")
	assertPostgresColumnExists(t, database, schema, "users", "email")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_status")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_created")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_status_created")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_name")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_last_used")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_expires")
	assertPostgresIndexExists(t, database, schema, "idx_email_auth_challenges_expires_at")
	assertPostgresIndexExists(t, database, schema, "idx_notifications_owner_state_changed")
	assertPostgresIndexExists(t, database, schema, "idx_notifications_owner_due")
	assertPostgresTimestampColumn(t, database, schema, "users", "created_at")
	assertPostgresTimestampColumn(t, database, schema, "sessions", "expires_at")
	assertPostgresTimestampColumn(t, database, schema, "api_keys", "created_at")
	assertPostgresTableExists(t, database, schema, "anchor_settings")
	assertPostgresTableExists(t, database, schema, "automations")
	assertPostgresTableExists(t, database, schema, "notification_policies")
	assertPostgresTableExists(t, database, schema, "notification_rules")
	assertPostgresTableExists(t, database, schema, "one_off_reminders")
	assertPostgresTableExists(t, database, schema, "birthdays")
	assertPostgresTableExists(t, database, schema, "expirations")
	assertPostgresColumnExists(t, database, schema, "expirations", "date_precision")
	assertPostgresTableExists(t, database, schema, "reminder_create_idempotency")
	assertPostgresColumnExists(t, database, schema, "anchor_settings", "birthday_policy_id")
	assertPostgresColumnExists(t, database, schema, "notifications", "rule_id")
	assertPostgresTableExists(t, database, schema, "notifications")
	assertPostgresNotificationRuleOwnerAssociations(t, database)
}

func assertPostgresNotificationRuleOwnerAssociations(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id,email,created_at) VALUES
			('pg-rule-owner-a','pg-rule-owner-a@example.com','2026-07-25T12:00:00Z'),
			('pg-rule-owner-b','pg-rule-owner-b@example.com','2026-07-25T12:00:00Z');
		INSERT INTO notification_policies
			(id,user_id,timing_strategy,configuration,revision,created_at,updated_at) VALUES
			('pg-policy-a','pg-rule-owner-a','calendar_steps','{"version":1}',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z'),
			('pg-policy-b','pg-rule-owner-b','calendar_steps','{"version":1}',1,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
		INSERT INTO anchor_settings
			(user_id,home_timezone,quiet_start,quiet_end,default_delivery_policy,created_at,updated_at) VALUES
			('pg-rule-owner-a','UTC','22:00','07:00','{"version":1}','2026-07-25T12:00:00Z','2026-07-25T12:00:00Z'),
			('pg-rule-owner-b','UTC','22:00','07:00','{"version":1}','2026-07-25T12:00:00Z','2026-07-25T12:00:00Z');
	`); err != nil {
		t.Fatalf("seed PostgreSQL owner association fixture: %v", err)
	}

	if _, err := database.ExecContext(context.Background(), `UPDATE anchor_settings
		SET birthday_policy_id='pg-policy-b' WHERE user_id='pg-rule-owner-a'`); err == nil {
		t.Fatal("PostgreSQL cross-owner birthday policy association succeeded")
	}
}

func seedAutomationExceptionMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('migration-owner', 'migration-owner@example.com', '2026-07-25T12:00:00Z');
		INSERT INTO automations (
			id, user_id, name, state, delivery_policy, title, message,
			source_metadata, schedule_spec, created_at, updated_at
		) VALUES (
			'migration-automation', 'migration-owner', 'Migration fixture', 'active',
			'{"version":1}', 'Migration fixture', 'Preserve this Automation.',
			'{"version":1}', '{"version":1,"kind":"daily"}',
			'2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'
		);
		INSERT INTO automation_exceptions (
			id, user_id, automation_id, local_date, action, details, created_at
		) VALUES (
			'migration-exception', 'migration-owner', 'migration-automation',
			'2026-07-26', 'skip', '{"version":1}', '2026-07-25T12:00:00Z'
		);
		INSERT INTO notifications (
			id, public_id, user_id, origin, automation_id, title, message,
			source_metadata, policy_snapshot, current_urgency, state,
			state_changed_at, configured_timezone, due_at, created_at, updated_at
		) VALUES (
			'migration-notification', 'migration-public', 'migration-owner',
			'automation', 'migration-automation', 'Migration Notification',
			'Preserve this Notification.', '{"version":1}', '{"version":1}',
			'routine', 'completed', '2026-07-25T12:30:00Z', 'UTC',
			'2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z', '2026-07-25T12:30:00Z'
		);
	`); err != nil {
		t.Fatalf("seed migration fixture: %v", err)
	}
}

func seedAutomationExceptionMigrationFixtureWithoutException(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('migration-owner', 'migration-owner@example.com', '2026-07-25T12:00:00Z');
		INSERT INTO automations (
			id, user_id, name, state, delivery_policy, title, message,
			source_metadata, schedule_spec, created_at, updated_at
		) VALUES (
			'migration-automation', 'migration-owner', 'Migration fixture', 'active',
			'{"version":1}', 'Migration fixture', 'Preserve this Automation.',
			'{"version":1}', '{"version":1,"kind":"daily"}',
			'2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'
		);
		INSERT INTO notifications (
			id, public_id, user_id, origin, automation_id, title, message,
			source_metadata, policy_snapshot, current_urgency, state,
			state_changed_at, configured_timezone, due_at, created_at, updated_at
		) VALUES (
			'migration-notification', 'migration-public', 'migration-owner',
			'automation', 'migration-automation', 'Migration Notification',
			'Preserve this Notification.', '{"version":1}', '{"version":1}',
			'routine', 'completed', '2026-07-25T12:30:00Z', 'UTC',
			'2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z', '2026-07-25T12:30:00Z'
		);
	`); err != nil {
		t.Fatalf("seed notification rule migration fixture: %v", err)
	}
}

func seedNotificationRuleMigrationLifecycleFixtures(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO delivery_integrations (
			id,user_id,provider,name,state,is_default,configuration_version,
			connection_health,created_at,updated_at
		) VALUES (
			'migration-integration','migration-owner','pushover','Migration Pushover','active',TRUE,1,
			'healthy','2026-07-25T12:00:00Z','2026-07-25T12:00:00Z'
		);
		INSERT INTO automations (
			id,user_id,name,state,delivery_policy,title,message,source_metadata,
			schedule_spec,next_due_at,created_at,updated_at
		) VALUES
			(
				'migration-paused','migration-owner','Paused fixture','paused',
				'{"version":1,"response_requirement":"complete","initial_urgency":"routine","maximum_urgency":"routine","emergency_escalation_enabled":false,"skip_enabled":true,"snooze_enabled":true,"repeat_seconds":300,"completion_grace_seconds":300,"maximum_prompts":20}',
				'Paused fixture','Paused body','{"version":1}',
				'{"version":1,"kind":"daily"}','2026-07-26T12:00:00Z',
				'2026-07-25T12:00:01Z','2026-07-25T12:00:01Z'
			),
			(
				'migration-ended','migration-owner','Ended one-time fixture','active',
				'{"version":1,"response_requirement":"complete","initial_urgency":"routine","maximum_urgency":"routine","emergency_escalation_enabled":false,"skip_enabled":true,"snooze_enabled":true,"repeat_seconds":300,"completion_grace_seconds":300,"maximum_prompts":20}',
				'Ended fixture','Ended body','{"version":1}',
				'{"version":1,"kind":"one_time"}',NULL,
				'2026-07-25T12:00:02Z','2026-07-25T12:00:02Z'
			);
		INSERT INTO notification_events (
			id,notification_id,user_id,event_type,actor_type,occurred_at,details,created_at
		) VALUES (
			'migration-completed-early-event','migration-notification','migration-owner','completed','owner',
			'2026-07-25T12:30:00Z','{"version":1,"attributes":{"completed_early":true}}','2026-07-25T12:30:00Z'
		);
		INSERT INTO notifications (
			id,public_id,user_id,origin,automation_id,idempotency_key,canonical_request_hash,
			title,message,source_metadata,policy_snapshot,current_urgency,state,state_changed_at,
			configured_timezone,due_at,snoozed_until,prompt_count,next_prompt_at,created_at,updated_at
		) VALUES
			(
				'migration-snoozed','migration-snoozed-public','migration-owner','automation','migration-paused',NULL,NULL,
				'Snoozed fixture','Snoozed body','{"version":1}',
				'{"version":1,"response_requirement":"complete","initial_urgency":"routine","maximum_urgency":"routine","emergency_escalation_enabled":false,"skip_enabled":true,"snooze_enabled":true,"repeat_seconds":300,"completion_grace_seconds":300,"maximum_prompts":20}',
				'routine','snoozed','2026-07-25T12:05:00Z','UTC','2026-07-25T12:00:00Z',
				'2026-07-25T13:00:00Z',1,'2026-07-25T13:00:00Z','2026-07-25T12:00:00Z','2026-07-25T12:05:00Z'
			),
			(
				'migration-exhausted','migration-exhausted-public','migration-owner','automation','migration-automation',NULL,NULL,
				'Exhausted fixture','Exhausted body','{"version":1}',
				'{"version":1,"response_requirement":"complete","initial_urgency":"routine","maximum_urgency":"routine","emergency_escalation_enabled":false,"skip_enabled":true,"snooze_enabled":true,"repeat_seconds":300,"completion_grace_seconds":300,"maximum_prompts":20}',
				'routine','active','2026-07-25T12:20:00Z','UTC','2026-07-25T12:00:00Z',
				NULL,20,NULL,'2026-07-25T12:00:00Z','2026-07-25T12:20:00Z'
			),
			(
				'migration-emergency','migration-emergency-public','migration-owner','automation','migration-automation',NULL,NULL,
				'Emergency fixture','Emergency body','{"version":1}',
				'{"version":1,"response_requirement":"complete","initial_urgency":"emergency","maximum_urgency":"emergency","emergency_escalation_enabled":false,"skip_enabled":true,"snooze_enabled":true,"repeat_seconds":60,"completion_grace_seconds":300,"maximum_prompts":20}',
				'emergency','active','2026-07-25T12:10:00Z','UTC','2026-07-25T12:00:00Z',
				NULL,1,NULL,'2026-07-25T12:00:00Z','2026-07-25T12:10:00Z'
			),
			(
				'migration-direct','migration-direct-public','migration-owner','api',NULL,'migration-direct-key','migration-direct-hash',
				'Direct fixture','Direct body','{"version":1}',
				'{"version":1,"response_requirement":"inform","initial_urgency":"routine","maximum_urgency":"routine","emergency_escalation_enabled":false,"skip_enabled":true,"snooze_enabled":false,"repeat_seconds":300,"completion_grace_seconds":300,"maximum_prompts":1}',
				'routine','sent','2026-07-25T12:00:00Z','UTC','2026-07-25T12:00:00Z',
				NULL,1,NULL,'2026-07-25T12:00:00Z','2026-07-25T12:00:00Z'
			);
		INSERT INTO notification_deliveries (
			id,public_id,notification_id,user_id,integration_id,cycle,provider,provider_options,
			provider_state,state,next_attempt_at,provider_receipt,accepted_at,expires_at,created_at,updated_at
		) VALUES (
			'migration-emergency-delivery','migration-emergency-delivery-public','migration-emergency',
			'migration-owner','migration-integration',1,'pushover','{"version":1}','{"version":1}',
			'accepted','2026-07-25T12:00:00Z','receipt-migration','2026-07-25T12:10:00Z',
			'2026-07-25T13:10:00Z','2026-07-25T12:10:00Z','2026-07-25T12:10:00Z'
		);
	`); err != nil {
		t.Fatalf("seed notification rule lifecycle fixtures: %v", err)
	}
}

func assertMigrationFixturePreserved(t *testing.T, database *sql.DB) {
	t.Helper()

	for table, id := range map[string]string{
		"users": "migration-owner", "automations": "migration-automation", "notifications": "migration-notification",
	} {
		var got int
		if err := database.QueryRowContext(
			context.Background(),
			"SELECT COUNT(*) FROM "+table+" WHERE id=$1", id,
		).Scan(&got); err != nil {
			t.Fatalf("count preserved %s fixture: %v", table, err)
		}
		if got != 1 {
			t.Fatalf("preserved %s fixture count = %d, want 1", table, got)
		}
	}
}

func openSQLiteMigrationDB(t *testing.T) *sql.DB {
	t.Helper()

	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	dsn := "file:" + name + "?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})
	database.SetMaxOpenConns(1)

	return database
}

func assertSQLiteObjectExists(t *testing.T, database *sql.DB, objectType, name string) {
	t.Helper()

	var count int
	err := database.QueryRowContext(
		context.Background(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?`,
		objectType,
		name,
	).Scan(&count)
	if err != nil {
		t.Fatalf("query sqlite_master for %s %s: %v", objectType, name, err)
	}
	if count != 1 {
		t.Fatalf("sqlite %s %s count = %d, want 1", objectType, name, count)
	}
}

func assertSQLiteObjectMissing(t *testing.T, database *sql.DB, objectType, name string) {
	t.Helper()

	var count int
	err := database.QueryRowContext(
		context.Background(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?`,
		objectType,
		name,
	).Scan(&count)
	if err != nil {
		t.Fatalf("query sqlite_master for missing %s %s: %v", objectType, name, err)
	}
	if count != 0 {
		t.Fatalf("sqlite %s %s count = %d, want 0", objectType, name, count)
	}
}

func assertSQLiteTableMissing(t *testing.T, database *sql.DB, name string) {
	t.Helper()

	var count int
	err := database.QueryRowContext(
		context.Background(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?`,
		"table",
		name,
	).Scan(&count)
	if err != nil {
		t.Fatalf("query sqlite_master for missing table %s: %v", name, err)
	}
	if count != 0 {
		t.Fatalf("sqlite table %s count = %d, want 0", name, count)
	}
}

func assertSQLiteColumnExists(t *testing.T, database *sql.DB, tableName, columnName string) {
	t.Helper()

	_ = sqliteColumnInfo(t, database, tableName, columnName)
}

func assertSQLiteTextColumn(t *testing.T, database *sql.DB, tableName, columnName string) {
	t.Helper()

	column := sqliteColumnInfo(t, database, tableName, columnName)
	if !strings.EqualFold(column.columnType, "TEXT") {
		t.Fatalf("column %s.%s type = %q, want TEXT", tableName, columnName, column.columnType)
	}
}

type sqliteColumn struct {
	columnType string
}

func sqliteColumnInfo(t *testing.T, database *sql.DB, tableName, columnName string) sqliteColumn {
	t.Helper()

	column, ok := sqliteColumnInfoIfExists(t, database, tableName, columnName)
	if ok {
		return column
	}

	t.Fatalf("column %s.%s was not found", tableName, columnName)

	return sqliteColumn{}
}

func sqliteColumnInfoIfExists(t *testing.T, database *sql.DB, tableName, columnName string) (sqliteColumn, bool) {
	t.Helper()

	rows, err := database.QueryContext(context.Background(), "PRAGMA table_info("+tableName+")")
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", tableName, err)
	}
	defer func() {
		_ = rows.Close()
	}()

	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &pk); err != nil {
			t.Fatalf("scan PRAGMA table_info(%s): %v", tableName, err)
		}
		if name == columnName {
			return sqliteColumn{columnType: columnType}, true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate PRAGMA table_info(%s): %v", tableName, err)
	}

	return sqliteColumn{}, false
}

func assertSQLiteTimestampTextOrdering(t *testing.T, database *sql.DB) {
	t.Helper()

	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at) VALUES ('ordering-user', 'ordering@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO sessions (id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at) VALUES
			('ordering-session-late', 'ordering-user', 'ordering-session-hash-late', '2026-07-05T15:19:24Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z'),
			('ordering-session-early', 'ordering-user', 'ordering-session-hash-early', '2026-07-05T15:19:22Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
	`)
	if err != nil {
		t.Fatalf("seed timestamp ordering rows: %v", err)
	}

	var firstID string
	err = database.QueryRowContext(
		context.Background(),
		`SELECT id FROM sessions WHERE user_id = 'ordering-user' ORDER BY expires_at ASC LIMIT 1`,
	).Scan(&firstID)
	if err != nil {
		t.Fatalf("query timestamp ordering row: %v", err)
	}
	if firstID != "ordering-session-early" {
		t.Fatalf("first session by expires_at = %q, want ordering-session-early", firstID)
	}
}

func assertSQLiteForeignKeysRejectOrphans(t *testing.T, database *sql.DB) {
	t.Helper()

	_, err := database.ExecContext(
		context.Background(),
		`INSERT INTO profiles (id, user_id, name) VALUES ('profile-orphan', 'missing-user', 'Missing')`,
	)
	if err == nil {
		t.Fatal("orphan profile insert succeeded, want foreign key failure")
	}
}

func assertSQLiteForeignKeysCascadeOwnedRows(t *testing.T, database *sql.DB) {
	t.Helper()

	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at) VALUES ('cascade-user', 'cascade@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES ('cascade-profile', 'cascade-user', 'Cascade', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
		INSERT INTO sessions (id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at) VALUES ('cascade-session', 'cascade-user', 'cascade-session-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
		INSERT INTO api_keys (
			id, key_id, user_id, name, key_prefix, key_hash,
			hash_version, actions, status, created_at, updated_at
		) VALUES (
			'cascade-api-key', 'akcascade', 'cascade-user',
			'Cascade Key', 'gbp_akcascade', 'cascade-api-key-hash',
			1, '["account:read"]', 'active', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z'
		);
		DELETE FROM users WHERE id = 'cascade-user';
	`)
	if err != nil {
		t.Fatalf("seed and delete cascade rows: %v", err)
	}

	for _, table := range []string{"profiles", "sessions", "api_keys"} {
		var count int
		err := database.QueryRowContext(
			context.Background(),
			"SELECT COUNT(*) FROM "+table+" WHERE user_id = 'cascade-user'",
		).Scan(&count)
		if err != nil {
			t.Fatalf("count cascade rows in %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s cascade row count = %d, want 0", table, count)
		}
	}
}

func assertPostgresTableExists(t *testing.T, database *sql.DB, schema, tableName string) {
	t.Helper()

	count := postgresTableCount(t, database, schema, tableName)
	if count != 1 {
		t.Fatalf("postgres table %s count = %d, want 1", tableName, count)
	}
}

func assertPostgresTableMissing(t *testing.T, database *sql.DB, schema, tableName string) {
	t.Helper()

	count := postgresTableCount(t, database, schema, tableName)
	if count != 0 {
		t.Fatalf("postgres table %s count = %d, want 0", tableName, count)
	}
}

func postgresTableCount(t *testing.T, database *sql.DB, schema, tableName string) int {
	t.Helper()

	var count int
	err := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*)
		FROM information_schema.tables
		WHERE table_schema = $1 AND table_name = $2
	`, schema, tableName).Scan(&count)
	if err != nil {
		t.Fatalf("query postgres table %s: %v", tableName, err)
	}

	return count
}

func assertPostgresColumnExists(t *testing.T, database *sql.DB, schema, tableName, columnName string) {
	t.Helper()

	if postgresColumnCount(t, database, schema, tableName, columnName) != 1 {
		t.Fatalf("postgres column %s.%s is missing", tableName, columnName)
	}
}

func postgresColumnCount(t *testing.T, database *sql.DB, schema, tableName, columnName string) int {
	t.Helper()

	var count int
	err := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*)
		FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2 AND column_name = $3
	`, schema, tableName, columnName).Scan(&count)
	if err != nil {
		t.Fatalf("query postgres column %s.%s: %v", tableName, columnName, err)
	}

	return count
}

func assertPostgresIndexExists(t *testing.T, database *sql.DB, schema, indexName string) {
	t.Helper()

	var count int
	err := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*)
		FROM pg_indexes
		WHERE schemaname = $1 AND indexname = $2
	`, schema, indexName).Scan(&count)
	if err != nil {
		t.Fatalf("query postgres index %s: %v", indexName, err)
	}
	if count != 1 {
		t.Fatalf("postgres index %s count = %d, want 1", indexName, count)
	}
}

func assertPostgresTimestampColumn(t *testing.T, database *sql.DB, schema, tableName, columnName string) {
	t.Helper()

	var (
		dataType  string
		precision sql.NullInt64
	)
	err := database.QueryRowContext(context.Background(), `
		SELECT data_type, datetime_precision
		FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2 AND column_name = $3
	`, schema, tableName, columnName).Scan(&dataType, &precision)
	if err != nil {
		t.Fatalf("query postgres timestamp column %s.%s: %v", tableName, columnName, err)
	}
	if dataType != "timestamp with time zone" {
		t.Fatalf("postgres column %s.%s data_type = %q, want timestamp with time zone", tableName, columnName, dataType)
	}
	if !precision.Valid || precision.Int64 != 0 {
		t.Fatalf("postgres column %s.%s datetime_precision = %v, want 0", tableName, columnName, precision)
	}
}

func quotePostgresIdent(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}
