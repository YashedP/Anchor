//nolint:testpackage,paralleltest // These integration tests share Goose's process-global migration state.
package service

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
)

var errTestDatabaseUnavailable = errors.New("database unavailable")

func newServiceTestDB(t *testing.T) *sqlx.DB {
	t.Helper()

	connection := filepath.Join(t.TempDir(), "service.db") +
		"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"

	database, err := db.Init("sqlite", connection)
	if err != nil {
		t.Fatalf("initialize service test database: %v", err)
	}

	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close service test database: %v", err)
		}
	})

	if err := db.RunMigrations(database.DB, "sqlite"); err != nil {
		t.Fatalf("run service test migrations: %v", err)
	}

	return database
}

func TestSendMagicLinkPropagatesLookupFailure(t *testing.T) {
	service := NewAuthService(
		nil,
		&stubUserRepository{byEmailErr: errTestDatabaseUnavailable},
		nil,
		nil,
		nil,
		nil,
		nil,
		fixedClientIPResolver{},
		false,
		time.Hour,
		time.Minute,
	)

	_, err := service.SendMagicLink(context.Background(), "user@example.com")
	if !errors.Is(err, errTestDatabaseUnavailable) {
		t.Fatalf("expected lookup error, got %v", err)
	}
}

func TestSignupFlowsUseProvisioningRepository(t *testing.T) {
	authRepo := &recordingAuthRepository{}
	service := NewAuthService(
		authRepo,
		&stubUserRepository{byEmailErr: repository.ErrUserNotFound},
		nil,
		&stubTokenRepository{},
		nil,
		&stubLoginAttemptRepository{},
		&stubAuthEmailService{},
		fixedClientIPResolver{},
		false,
		time.Hour,
		time.Minute,
	)

	if _, err := service.SendMagicLink(context.Background(), "magic@example.com"); err != nil {
		t.Fatalf("send magic link: %v", err)
	}

	if _, err := service.AuthenticateOAuth(context.Background(), "oauth@example.com", "test"); err != nil {
		t.Fatalf("authenticate oauth: %v", err)
	}

	if authRepo.provisionCalls != 2 {
		t.Fatalf("expected both signup flows to provision transactionally, got %d calls", authRepo.provisionCalls)
	}
}

func TestVerifySessionRejectsMalformedTokenBeforeRepositoryLookup(t *testing.T) {
	sessionRepo := &countingSessionRepository{}
	service := NewAuthService(
		nil,
		nil,
		nil,
		nil,
		sessionRepo,
		nil,
		nil,
		fixedClientIPResolver{},
		false,
		time.Hour,
		time.Minute,
	)

	_, err := service.VerifySession(context.Background(), "malformed")
	if !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("expected invalid session, got %v", err)
	}

	if sessionRepo.lookupCalls != 0 {
		t.Fatalf("repository lookups = %d, want 0", sessionRepo.lookupCalls)
	}
}

func TestVerifyForgotPasswordRejectsWrongPurposeToken(t *testing.T) {
	database := newServiceTestDB(t)
	ctx := context.Background()
	now := time.Now()
	userID := uuid.New().String()
	user := &model.User{
		ID:        userID,
		Email:     "reset-purpose@example.com",
		CreatedAt: now,
	}
	profile := &model.Profile{
		ID:        uuid.New().String(),
		UserID:    userID,
		Name:      "",
		CreatedAt: now,
		UpdatedAt: now,
	}
	subscription := &model.Subscription{
		ID:        uuid.New().String(),
		UserID:    userID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: now,
		UpdatedAt: now,
	}

	authRepo := repository.NewAuthRepository(database)
	if err := authRepo.ProvisionAccount(ctx, user, profile, subscription); err != nil {
		t.Fatalf("provision account: %v", err)
	}

	token := &model.Token{
		UserID:    user.ID,
		Type:      model.TokenTypeMagicLink,
		Token:     uuid.New().String(),
		ExpiresAt: now.Add(time.Hour),
		CreatedAt: now,
	}
	if err := repository.NewTokenRepository(database).Create(ctx, token); err != nil {
		t.Fatalf("create wrong-purpose token: %v", err)
	}

	service := NewAuthService(
		authRepo,
		repository.NewUserRepository(database),
		repository.NewProfileRepository(database),
		repository.NewTokenRepository(database),
		repository.NewSessionRepository(database),
		repository.NewLoginAttemptRepository(database),
		&stubAuthEmailService{},
		fixedClientIPResolver{},
		false,
		time.Hour,
		time.Minute,
	)

	if _, err := service.VerifyForgotPassword(ctx, token.Token); !errors.Is(err, ErrInvalidVerifyToken) {
		t.Fatalf("expected invalid verification token, got %v", err)
	}

	var grants int
	if err := database.GetContext(ctx, &grants, `SELECT COUNT(*) FROM password_reset_grants WHERE user_id = $1`, user.ID); err != nil {
		t.Fatalf("count reset grants: %v", err)
	}

	if grants != 0 {
		t.Fatalf("expected no reset grants, got %d", grants)
	}
}

func TestDeleteAccountDoesNotRunExternalCleanupWhenDeleteFails(t *testing.T) {
	database := newServiceTestDB(t)
	ctx := context.Background()
	now := time.Now()
	userID := uuid.New().String()
	user := &model.User{
		ID:        userID,
		Email:     "delete@example.com",
		CreatedAt: now,
	}
	profile := &model.Profile{
		ID:        uuid.New().String(),
		UserID:    userID,
		Name:      "Delete Test",
		CreatedAt: now,
		UpdatedAt: now,
	}
	subscription := &model.Subscription{
		ID:        uuid.New().String(),
		UserID:    userID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: now,
		UpdatedAt: now,
	}

	authRepo := repository.NewAuthRepository(database)
	if err := authRepo.ProvisionAccount(ctx, user, profile, subscription); err != nil {
		t.Fatalf("provision deletion account: %v", err)
	}

	if _, err := database.ExecContext(ctx, `
		CREATE TRIGGER fail_user_delete
		BEFORE DELETE ON users
		BEGIN
			SELECT RAISE(FAIL, 'user deletion failed');
		END
	`); err != nil {
		t.Fatalf("create delete trigger: %v", err)
	}

	files := &recordingUserFiles{
		files: []*model.File{{
			ID:          uuid.New().String(),
			UserID:      userID,
			StoragePath: "public/avatars/test.png",
		}},
	}
	email := &recordingDeletedEmail{}
	userService := NewUserService(
		authRepo,
		repository.NewUserRepository(database),
		repository.NewProfileRepository(database),
		files,
		email,
		&fixedSubscriptionReader{subscription: subscription},
	)

	err := userService.DeleteAccount(ctx, userID)
	if err == nil {
		t.Fatal("expected account deletion failure")
	}

	if files.deleteCalled {
		t.Fatal("storage cleanup ran before authoritative deletion")
	}

	if email.called {
		t.Fatal("confirmation email sent before authoritative deletion")
	}
}

type stubUserRepository struct {
	byEmailErr error
}

type recordingAuthRepository struct {
	provisionCalls int
}

func (r *recordingAuthRepository) ProvisionAccount(
	context.Context,
	*model.User,
	*model.Profile,
	*model.Subscription,
) error {
	r.provisionCalls++

	return nil
}

func (r *recordingAuthRepository) ConsumeTokenAndCreateResetGrant(
	context.Context,
	string,
	string,
	*model.PasswordResetGrant,
	time.Time,
) error {
	return nil
}

func (r *recordingAuthRepository) UpdatePasswordAndRevokeOthers(
	context.Context,
	string,
	string,
	string,
	string,
	time.Time,
) error {
	return nil
}

func (r *recordingAuthRepository) CompletePasswordReset(
	context.Context,
	string,
	string,
	*model.Session,
	time.Time,
) (*model.User, error) {
	return nil, repository.ErrPasswordResetGrantNotFound
}

type stubTokenRepository struct{}

func (r *stubTokenRepository) Create(context.Context, *model.Token) error {
	return nil
}

func (r *stubTokenRepository) ConsumeToken(context.Context, string, string) (*model.Token, error) {
	return nil, repository.ErrTokenNotFound
}

func (r *stubTokenRepository) DeleteByUserAndType(context.Context, string, string) error {
	return nil
}

type stubLoginAttemptRepository struct{}

func (r *stubLoginAttemptRepository) Create(_ context.Context, attempt *model.LoginAttempt) error {
	attempt.ID = uuid.New().String()

	return nil
}

func (r *stubLoginAttemptRepository) ByIDAndSecretHash(context.Context, string, string) (*model.LoginAttempt, error) {
	return nil, repository.ErrLoginAttemptNotFound
}

func (r *stubLoginAttemptRepository) ApproveByMagicTokenHash(context.Context, string, time.Time) (*model.LoginAttempt, error) {
	return nil, repository.ErrLoginAttemptNotFound
}

func (r *stubLoginAttemptRepository) Complete(context.Context, string, string, time.Time) (*model.LoginAttempt, error) {
	return nil, repository.ErrLoginAttemptNotFound
}

func (r *stubLoginAttemptRepository) ExpirePendingForUser(context.Context, string) error {
	return nil
}

type stubAuthEmailService struct{}

func (s *stubAuthEmailService) SendForgotPasswordEmail(context.Context, string, string) error {
	return nil
}

func (s *stubAuthEmailService) SendMagicLinkEmail(context.Context, string, string) error {
	return nil
}

func (s *stubAuthEmailService) SendWelcomeEmail(context.Context, string, string) error {
	return nil
}

func (s *stubAuthEmailService) SendEmailChangeVerification(context.Context, string, string, string) error {
	return nil
}

func (s *stubAuthEmailService) SendEmailChangeNotification(context.Context, string, string, string) error {
	return nil
}

func (r *stubUserRepository) Create(context.Context, *model.User) error {
	return nil
}

func (r *stubUserRepository) ByID(context.Context, string) (*model.User, error) {
	return nil, repository.ErrUserNotFound
}

func (r *stubUserRepository) ByEmail(context.Context, string) (*model.User, error) {
	return nil, r.byEmailErr
}

func (r *stubUserRepository) Update(context.Context, *model.User) error {
	return nil
}

func (r *stubUserRepository) Delete(context.Context, string) error {
	return nil
}

type recordingUserFiles struct {
	files        []*model.File
	deleteCalled bool
}

func (f *recordingUserFiles) AllUserFiles(context.Context, string) ([]*model.File, error) {
	return f.files, nil
}

func (f *recordingUserFiles) DeleteFilesFromStorage(context.Context, []*model.File) error {
	f.deleteCalled = true

	return nil
}

type recordingDeletedEmail struct {
	called bool
}

func (e *recordingDeletedEmail) SendAccountDeletedEmail(context.Context, string, string) error {
	e.called = true

	return nil
}

type fixedSubscriptionReader struct {
	subscription *model.Subscription
}

type fixedClientIPResolver struct{}

func (fixedClientIPResolver) Resolve(*http.Request) string {
	return "127.0.0.1"
}

type countingSessionRepository struct {
	lookupCalls int
}

func (r *countingSessionRepository) Create(context.Context, *model.Session) error {
	return nil
}

func (r *countingSessionRepository) ByTokenHash(context.Context, string) (*model.Session, error) {
	r.lookupCalls++

	return nil, repository.ErrSessionNotFound
}

func (r *countingSessionRepository) UpdateLastSeen(context.Context, string, time.Time) error {
	return nil
}

func (r *countingSessionRepository) Revoke(context.Context, string, time.Time) error {
	return nil
}

func (r *countingSessionRepository) RevokeByTokenHash(context.Context, string, time.Time) error {
	return nil
}

func (r *countingSessionRepository) RevokeAllForUser(context.Context, string, time.Time) error {
	return nil
}

func (r *countingSessionRepository) RevokeAllExcept(context.Context, string, string, time.Time) error {
	return nil
}

func (r *countingSessionRepository) DeleteExpired(context.Context, time.Time) error {
	return nil
}

func (r *fixedSubscriptionReader) Subscription(context.Context, string) (*model.Subscription, error) {
	return r.subscription, nil
}
