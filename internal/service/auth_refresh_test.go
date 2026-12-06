//nolint:wsl_v5 // Scenario tests group setup, action, and assertions tightly for readability.
package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// These scenarios run against real repositories because the refresh-token
// state machine's correctness lives in conditional SQL. PostgreSQL runs only
// when GOBOILERPLATE_POSTGRES_TEST_DSN is set.

const refreshTestUserID = "refresh-user"

//nolint:gochecknoglobals // goose keeps package-level migration state.
var refreshMigrationMu sync.Mutex

type refreshBackend struct {
	name string
	// open returns a fresh migrated database and a function that opens the
	// same database again through a handle that rejects every write.
	open func(t *testing.T) (*sqlx.DB, func(t *testing.T) *sqlx.DB)
}

func refreshBackends() []refreshBackend {
	return []refreshBackend{
		{name: "sqlite", open: openRefreshSQLite},
		{name: "postgres", open: openRefreshPostgres},
	}
}

func openRefreshSQLite(t *testing.T) (*sqlx.DB, func(t *testing.T) *sqlx.DB) {
	t.Helper()

	// A file database with a real connection pool, so concurrent refreshes
	// contend for SQLite's write lock as they do in production.
	path := filepath.Join(t.TempDir(), "refresh.db")
	database, err := db.Init(context.Background(), "sqlite", path)
	if err != nil {
		t.Fatalf("db.Init() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	refreshMigrationMu.Lock()
	defer refreshMigrationMu.Unlock()

	if err := db.RunMigrations(database.DB, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}

	openReadOnly := func(t *testing.T) *sqlx.DB {
		t.Helper()

		// query_only rejects any statement that would write, even one that
		// matches no rows.
		readOnly, err := db.Init(context.Background(), "sqlite", path+"?_pragma=query_only(1)")
		if err != nil {
			t.Fatalf("db.Init(read-only) error = %v", err)
		}
		t.Cleanup(func() { _ = readOnly.Close() })

		return readOnly
	}

	return database, openReadOnly
}

func openRefreshPostgres(t *testing.T) (*sqlx.DB, func(t *testing.T) *sqlx.DB) {
	t.Helper()

	dsn := os.Getenv("GOBOILERPLATE_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("GOBOILERPLATE_POSTGRES_TEST_DSN is not set")
	}

	admin, err := sqlx.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	defer func() { _ = admin.Close() }()

	// A random suffix: parallel tests can start within one clock tick.
	schema := "goboilerplate_refresh_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(context.Background(), `CREATE SCHEMA "`+schema+`"`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		cleanup, err := sqlx.Open("pgx", dsn)
		if err == nil {
			_, _ = cleanup.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS "`+schema+`" CASCADE`)
			_ = cleanup.Close()
		}
	})

	// search_path as a runtime parameter applies to every pooled connection.
	schemaDSN := func(t *testing.T, params map[string]string) string {
		t.Helper()

		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse dsn: %v", err)
		}
		query := parsed.Query()
		query.Set("search_path", schema)
		for name, value := range params {
			query.Set(name, value)
		}
		parsed.RawQuery = query.Encode()

		return parsed.String()
	}

	database, err := sqlx.Open("pgx", schemaDSN(t, nil))
	if err != nil {
		t.Fatalf("open postgres schema: %v", err)
	}
	database.SetMaxOpenConns(16)
	t.Cleanup(func() { _ = database.Close() })

	refreshMigrationMu.Lock()
	defer refreshMigrationMu.Unlock()

	if err := db.RunMigrations(database.DB, "pgx"); err != nil {
		t.Fatalf("RunMigrations(postgres) error = %v", err)
	}

	openReadOnly := func(t *testing.T) *sqlx.DB {
		t.Helper()

		// Every transaction, including each autocommit statement, is read
		// only, so any write fails even if it would match no rows.
		readOnly, err := sqlx.Open("pgx", schemaDSN(t, map[string]string{"default_transaction_read_only": "on"}))
		if err != nil {
			t.Fatalf("open read-only postgres: %v", err)
		}
		t.Cleanup(func() { _ = readOnly.Close() })

		return readOnly
	}

	return database, openReadOnly
}

type refreshFixture struct {
	database      *sqlx.DB
	openReadOnly  func(t *testing.T) *sqlx.DB
	service       *service.AuthService
	tokens        *authtoken.Service
	start         *service.SessionStart
	sessionExpiry time.Duration
}

func newRefreshFixture(t *testing.T, backend refreshBackend, sessionExpiry time.Duration) *refreshFixture {
	t.Helper()

	database, openReadOnly := backend.open(t)
	now := timestamp.Now()
	if _, err := database.ExecContext(context.Background(),
		`INSERT INTO users (id, email, created_at) VALUES ($1, $2, $3)`,
		refreshTestUserID, "refresh@example.com", now,
	); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	tokens := newTestAccessTokens(t)
	authService := newRefreshAuthService(database, tokens, sessionExpiry)

	start, err := authService.CreateSession(context.Background(), refreshTestUserID, service.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	return &refreshFixture{
		database:      database,
		openReadOnly:  openReadOnly,
		service:       authService,
		tokens:        tokens,
		start:         start,
		sessionExpiry: sessionExpiry,
	}
}

func newRefreshAuthService(database *sqlx.DB, tokens *authtoken.Service, sessionExpiry time.Duration) *service.AuthService {
	return service.NewAuthService(
		repository.NewAuthRepository(database),
		repository.NewUserRepository(database),
		repository.NewAuthIdentityRepository(database),
		repository.NewProfileRepository(database),
		repository.NewSessionRepository(database),
		repository.NewEmailAuthChallengeRepository(database),
		&fakeEmailService{},
		tokens,
		sessionExpiry,
		time.Hour,
	)
}

// readOnlyService is the fixture's service over a database handle that
// rejects every write, sharing the fixture's data and signing keys.
func (f *refreshFixture) readOnlyService(t *testing.T) *service.AuthService {
	t.Helper()

	return newRefreshAuthService(f.openReadOnly(t), f.tokens, f.sessionExpiry)
}

func forEachRefreshBackend(t *testing.T, run func(t *testing.T, backend refreshBackend)) {
	t.Helper()

	for _, backend := range refreshBackends() {
		t.Run(backend.name, func(t *testing.T) {
			t.Parallel()
			run(t, backend)
		})
	}
}

func (f *refreshFixture) refresh(t *testing.T, token string) *service.RefreshResult {
	t.Helper()

	result, err := f.service.Refresh(context.Background(), token)
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}

	return result
}

func (f *refreshFixture) rotate(t *testing.T, token string) string {
	t.Helper()

	result := f.refresh(t, token)
	if result.RefreshToken == "" {
		t.Fatal("Refresh() did not rotate")
	}

	return result.RefreshToken
}

func (f *refreshFixture) assertRejected(t *testing.T, token, why string) {
	t.Helper()

	if _, err := f.service.Refresh(context.Background(), token); !errors.Is(err, service.ErrRefreshTokenInvalid) {
		t.Fatalf("Refresh(%s) error = %v, want ErrRefreshTokenInvalid", why, err)
	}
}

// ageSupersession moves every supersession of the session past the grace
// window, as if more than RefreshGraceWindow had elapsed.
func (f *refreshFixture) ageSupersession(t *testing.T) {
	t.Helper()

	if _, err := f.database.ExecContext(context.Background(),
		`UPDATE superseded_refresh_tokens SET superseded_at = $1 WHERE session_id = $2`,
		timestamp.Now().Add(-service.RefreshGraceWindow-2*time.Second), f.start.Session.ID,
	); err != nil {
		t.Fatalf("age supersession: %v", err)
	}
}

func (f *refreshFixture) sessionAlive(t *testing.T) bool {
	t.Helper()

	_, err := f.service.CurrentSession(context.Background(), refreshTestUserID, f.start.Session.ID)
	switch {
	case err == nil:
		return true
	case errors.Is(err, service.ErrSessionNotActive):
		return false
	default:
		t.Fatalf("CurrentSession() error = %v", err)

		return false
	}
}

func (f *refreshFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()

	var count int
	if err := f.database.GetContext(context.Background(), &count, query, args...); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}

	return count
}

func (f *refreshFixture) currentHash(t *testing.T) string {
	t.Helper()

	var hash string
	if err := f.database.GetContext(context.Background(), &hash, `SELECT token_hash FROM sessions WHERE id = $1`, f.start.Session.ID); err != nil {
		t.Fatalf("load current hash: %v", err)
	}

	return hash
}

func refreshTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}

func (f *refreshFixture) assertNoOrphans(t *testing.T) {
	t.Helper()

	if orphans := f.count(t, `
		SELECT COUNT(*) FROM superseded_refresh_tokens t
		WHERE NOT EXISTS (SELECT 1 FROM sessions s WHERE s.id = t.session_id)
	`); orphans != 0 {
		t.Fatalf("orphaned superseded rows = %d", orphans)
	}
}

// Hypothesis: several tabs refreshing with the same token at once sign the
// browser out, rotate more than once, or hand a tab a refresh cookie that
// overwrites the winner's.
func TestRefreshConcurrentTabsShareOneRotation(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		for _, tabs := range []int{2, 3} {
			fixture := newRefreshFixture(t, backend, 24*time.Hour)

			results := make([]*service.RefreshResult, tabs)
			errs := make([]error, tabs)
			var wait sync.WaitGroup
			for index := range tabs {
				wait.Go(func() {
					results[index], errs[index] = fixture.service.Refresh(context.Background(), fixture.start.RefreshToken)
				})
			}
			wait.Wait()

			var cookie string
			rotations := 0
			for index := range tabs {
				if errs[index] != nil {
					t.Fatalf("%d tabs: tab %d Refresh() error = %v", tabs, index, errs[index])
				}
				if _, err := fixture.tokens.Verify(results[index].AccessToken.Value); err != nil {
					t.Fatalf("%d tabs: tab %d access token invalid: %v", tabs, index, err)
				}
				if results[index].RefreshToken != "" {
					rotations++
					cookie = results[index].RefreshToken
				}
			}
			if rotations != 1 {
				t.Fatalf("%d tabs: rotations = %d, want exactly 1 (only the winner sets a refresh cookie)", tabs, rotations)
			}
			if fixture.currentHash(t) != refreshTokenHash(cookie) || !fixture.sessionAlive(t) {
				t.Fatalf("%d tabs: the browser's cookie is not the session's current token", tabs)
			}

			// The browser's surviving cookie keeps working after the window.
			fixture.ageSupersession(t)
			fixture.rotate(t, cookie)
		}
	})
}

// Hypothesis: a lost rotating response signs the user out (finding 1): the
// retry inside the window gets no refresh cookie, and the next refresh after
// the window is treated as theft.
func TestRefreshLostResponseRecovers(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		held := fixture.start.RefreshToken

		fixture.rotate(t, held) // response lost: the browser still holds `held`

		inside := fixture.refresh(t, held)
		if inside.RefreshToken != "" {
			t.Fatal("retry inside the grace window rotated; it must issue an access token only")
		}

		fixture.ageSupersession(t)
		recovered := fixture.rotate(t, held)
		if !fixture.sessionAlive(t) || fixture.currentHash(t) != refreshTokenHash(recovered) {
			t.Fatal("retry after the window did not recover the session with a working token")
		}

		// The browser now holds a working refresh token.
		fixture.ageSupersession(t)
		fixture.rotate(t, recovered)

		// Retry directly after the window, with no retry inside it.
		direct := newRefreshFixture(t, backend, 24*time.Hour)
		direct.rotate(t, direct.start.RefreshToken)
		direct.ageSupersession(t)
		next := direct.rotate(t, direct.start.RefreshToken)
		direct.ageSupersession(t)
		direct.rotate(t, next)

		// Several tabs retrying the same lost response after the window share
		// one re-rotation, so no tab's cookie is retired by another.
		tabs := newRefreshFixture(t, backend, 24*time.Hour)
		tabs.rotate(t, tabs.start.RefreshToken)
		tabs.ageSupersession(t)
		var (
			wait      sync.WaitGroup
			mu        sync.Mutex
			rotations []string
		)
		for range 3 {
			wait.Go(func() {
				result, err := tabs.service.Refresh(context.Background(), tabs.start.RefreshToken)
				if err != nil {
					t.Errorf("concurrent lost-response retry error = %v", err)

					return
				}
				if result.RefreshToken != "" {
					mu.Lock()
					rotations = append(rotations, result.RefreshToken)
					mu.Unlock()
				}
			})
		}
		wait.Wait()
		if len(rotations) != 1 || tabs.currentHash(t) != refreshTokenHash(rotations[0]) {
			t.Fatalf("concurrent lost-response retries rotated %d times, want 1", len(rotations))
		}
	})
}

// Hypothesis: a thief who uses a stolen refresh token several times keeps the
// session while the user is signed out (finding 2).
func TestRefreshTheftWithSeveralUsesEndsSession(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		// Before the victim's next refresh.
		before := newRefreshFixture(t, backend, 24*time.Hour)
		stolen := before.start.RefreshToken
		thief := before.rotate(t, stolen)
		thief = before.rotate(t, thief)
		before.ageSupersession(t)
		before.assertRejected(t, stolen, "victim after repeated theft")
		if before.sessionAlive(t) {
			t.Fatal("reuse of a token two rotations old did not end the session")
		}
		before.assertRejected(t, thief, "thief after reuse detection")
		before.assertNoOrphans(t)

		// After the victim's next refresh: the thief replays the victim's old
		// token, then keeps rotating its own chain.
		after := newRefreshFixture(t, backend, 24*time.Hour)
		stolen = after.start.RefreshToken
		victim := after.rotate(t, stolen)
		after.ageSupersession(t)
		thief = after.rotate(t, stolen) // lost-response path: victim's token retired
		thief = after.rotate(t, thief)
		after.ageSupersession(t)
		after.assertRejected(t, victim, "victim after theft")
		if after.sessionAlive(t) {
			t.Fatal("victim presenting its retired token did not end the session")
		}
		after.assertRejected(t, thief, "thief after reuse detection")
	})
}

// Hypothesis (restated per the owner's decision): a token used exactly once by
// a thief before the victim's next refresh is indistinguishable from a lost
// response. The victim recovers the session, the thief's unused replacement is
// retired, the thief keeps only one access token capped by its lifetime and
// the session expiry, and the thief's later use of the retired replacement
// ends the session.
func TestRefreshSingleTheftBeforeVictimRefreshEvictsThief(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		stolen := fixture.start.RefreshToken

		theft := fixture.refresh(t, stolen)
		thiefReplacement := theft.RefreshToken
		claims, err := fixture.tokens.Verify(theft.AccessToken.Value)
		if err != nil {
			t.Fatalf("thief access token invalid: %v", err)
		}
		if lifetime := claims.ExpiresAt.Sub(claims.IssuedAt); lifetime > fixture.tokens.Lifetime() ||
			claims.ExpiresAt.After(fixture.start.Session.ExpiresAt.Time) {
			t.Fatalf("thief access token lives %s until %v, want at most %s and no later than the session",
				lifetime, claims.ExpiresAt, fixture.tokens.Lifetime())
		}

		// Inside the window, the victim gets an access token only.
		if inside := fixture.refresh(t, stolen); inside.RefreshToken != "" {
			t.Fatal("victim inside the window rotated")
		}

		// After the window, the victim recovers through the lost-response path.
		fixture.ageSupersession(t)
		victim := fixture.rotate(t, stolen)
		if !fixture.sessionAlive(t) || fixture.currentHash(t) != refreshTokenHash(victim) {
			t.Fatal("victim did not recover the session")
		}
		if fixture.count(t, `SELECT COUNT(*) FROM superseded_refresh_tokens WHERE token_hash = $1`, refreshTokenHash(thiefReplacement)) != 1 {
			t.Fatal("the thief's unused replacement was not retired as superseded")
		}

		// The thief can no longer rotate: inside the window it gets one more
		// access token at most, never a refresh token.
		if result := fixture.refresh(t, thiefReplacement); result.RefreshToken != "" {
			t.Fatal("thief rotated its retired replacement")
		}

		// Outside the window, the thief's retired replacement is reuse.
		fixture.ageSupersession(t)
		fixture.assertRejected(t, thiefReplacement, "thief's retired replacement")
		if fixture.sessionAlive(t) {
			t.Fatal("thief presenting its retired replacement did not end the session")
		}
		fixture.assertRejected(t, victim, "victim after reuse detection")
	})
}

// Hypothesis: a thief who replays the previous token through the lost-response
// path takes over silently, because the legitimate holder of the replacement
// it retired is not detected.
func TestRefreshLostResponsePathCannotHideTheft(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		stolen := fixture.start.RefreshToken
		legitimate := fixture.rotate(t, stolen)

		fixture.ageSupersession(t)
		thief := fixture.rotate(t, stolen) // retires `legitimate`

		// Inside the window the legitimate holder is treated as concurrency.
		if result := fixture.refresh(t, legitimate); result.RefreshToken != "" {
			t.Fatal("retired replacement rotated inside the window")
		}

		// Its next refresh outside the window is reuse.
		fixture.ageSupersession(t)
		fixture.assertRejected(t, legitimate, "retired replacement after the window")
		if fixture.sessionAlive(t) {
			t.Fatal("retired replacement after the window did not end the session")
		}
		fixture.assertRejected(t, thief, "thief after reuse detection")
	})
}

// Hypothesis: concurrent requests racing through two branches leave the row
// inconsistent, rotate twice, or orphan superseded rows.
func TestRefreshBranchRacesStayConsistent(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		run := func(fixture *refreshFixture, contenders []string) (rotations []string, failures int) {
			var (
				wait sync.WaitGroup
				mu   sync.Mutex
			)
			for _, token := range contenders {
				wait.Go(func() {
					result, err := fixture.service.Refresh(context.Background(), token)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case errors.Is(err, service.ErrRefreshTokenInvalid):
						failures++
					case err != nil:
						t.Errorf("Refresh() error = %v", err)
					case result.RefreshToken != "":
						rotations = append(rotations, result.RefreshToken)
					}
				})
			}
			wait.Wait()

			return rotations, failures
		}

		// Rotation of the current token races the lost-response path from the
		// previous one. Either serialisation is legitimate: lost response first
		// (session survives, current token presenters get access tokens) or
		// rotation first (the previous token is then reuse and ends the
		// session). Exactly one rotation wins either way.
		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		previous := fixture.start.RefreshToken
		current := fixture.rotate(t, previous)
		fixture.ageSupersession(t)
		rotations, _ := run(fixture, []string{current, previous, current, previous, current, previous})
		if len(rotations) != 1 {
			t.Fatalf("rotation vs lost-response winners = %d, want exactly 1", len(rotations))
		}
		if fixture.sessionAlive(t) && fixture.currentHash(t) != refreshTokenHash(rotations[0]) {
			t.Fatal("surviving session's current token is not the winner's")
		}
		fixture.assertNoOrphans(t)

		// Rotation races reuse of an old token: the session always ends.
		reuse := newRefreshFixture(t, backend, 24*time.Hour)
		old := reuse.start.RefreshToken
		middle := reuse.rotate(t, old)
		latest := reuse.rotate(t, middle)
		reuse.ageSupersession(t)
		rotations, failures := run(reuse, []string{latest, old, latest, old})
		if len(rotations) > 1 || failures < 2 || reuse.sessionAlive(t) {
			t.Fatalf("rotation vs reuse: rotations %d failures %d alive %t; want at most one rotation and the session ended",
				len(rotations), failures, reuse.sessionAlive(t))
		}
		reuse.assertNoOrphans(t)
		if remaining := reuse.count(t, `SELECT COUNT(*) FROM superseded_refresh_tokens`); remaining != 0 {
			t.Fatalf("superseded rows after the session ended = %d", remaining)
		}
	})
}

// Hypothesis: knowing only a session ID (the sid claim, or the session list)
// is enough to end or alter a session.
func TestRefreshSessionIDAloneCannotAffectSession(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		sessionID := fixture.start.Session.ID
		before := fixture.currentHash(t)

		fixture.assertRejected(t, sessionID, "session ID as refresh token")
		for _, attempt := range []struct{ userID, sessionID, refresh string }{
			{refresh: sessionID},
			{refresh: refreshTokenHash(fixture.start.RefreshToken)},
			{sessionID: sessionID, userID: "someone-else"},
		} {
			if _, err := fixture.service.Logout(context.Background(), attempt.userID, attempt.sessionID, attempt.refresh); err != nil {
				t.Fatalf("Logout() error = %v", err)
			}
		}

		if !fixture.sessionAlive(t) || fixture.currentHash(t) != before {
			t.Fatal("a session ID without a genuine token changed the session")
		}

		// Control: the genuine refresh token ends it, and its rows go with it.
		fixture.rotate(t, fixture.start.RefreshToken)
		if _, err := fixture.service.Logout(context.Background(), "", "", fixture.start.RefreshToken); err != nil {
			t.Fatalf("Logout(previous refresh token) error = %v", err)
		}
		if fixture.sessionAlive(t) || fixture.count(t, `SELECT COUNT(*) FROM superseded_refresh_tokens`) != 0 {
			t.Fatal("logout by the previous refresh token did not end the session and its superseded rows")
		}
	})
}

// Hypothesis: a client looping on refresh grows superseded rows without
// bound, or the limit cuts off an ordinary browser.
func TestRefreshPerSessionLimitEndsSession(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		// Ten minutes over a five-minute access-token lifetime allows
		// 4 * ceil(10/5) + 64 = 72 superseded tokens.
		const limit = 72

		fixture := newRefreshFixture(t, backend, 10*time.Minute)
		token := fixture.start.RefreshToken
		for range limit {
			token = fixture.rotate(t, token)
		}
		if got := fixture.count(t, `SELECT COUNT(*) FROM superseded_refresh_tokens`); got != limit {
			t.Fatalf("superseded rows = %d, want %d", got, limit)
		}

		fixture.assertRejected(t, token, "rotation past the limit")
		if fixture.sessionAlive(t) || fixture.count(t, `SELECT COUNT(*) FROM superseded_refresh_tokens`) != 0 {
			t.Fatal("the limit did not end the session and remove its superseded rows")
		}
	})
}

// Hypothesis: an access token issued just before the session's absolute
// expiry outlives the session (finding 5).
func TestRefreshAccessTokenNeverOutlivesSession(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		sessionEnd := timestamp.Now().Add(90 * time.Second)
		if _, err := fixture.database.ExecContext(context.Background(),
			`UPDATE sessions SET expires_at = $1 WHERE id = $2`, sessionEnd, fixture.start.Session.ID); err != nil {
			t.Fatalf("shorten session: %v", err)
		}

		rotated := fixture.refresh(t, fixture.start.RefreshToken)
		grace := fixture.refresh(t, fixture.start.RefreshToken)
		for name, token := range map[string]authtoken.Token{"rotation": rotated.AccessToken, "grace": grace.AccessToken} {
			claims, err := fixture.tokens.Verify(token.Value)
			if err != nil {
				t.Fatalf("%s token invalid: %v", name, err)
			}
			if claims.ExpiresAt.After(sessionEnd.Time) || !token.ExpiresAt.Equal(claims.ExpiresAt) {
				t.Fatalf("%s token expires %v (cookie %v), after the session's end %v", name, claims.ExpiresAt, token.ExpiresAt, sessionEnd)
			}
		}

		// A session about to end yields no token at all.
		if _, err := fixture.database.ExecContext(context.Background(),
			`UPDATE sessions SET expires_at = $1 WHERE id = $2`, timestamp.Now().Add(time.Second), fixture.start.Session.ID); err != nil {
			t.Fatalf("shorten session: %v", err)
		}
		if _, err := fixture.service.Refresh(context.Background(), rotated.RefreshToken); err != nil &&
			!errors.Is(err, service.ErrRefreshTokenInvalid) {
			t.Fatalf("Refresh(near expiry) error = %v", err)
		}
	})
}
