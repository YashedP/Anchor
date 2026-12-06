//nolint:wsl_v5 // Identity test fakes group setup and state mutation tightly for readability.
package identity_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	identityTestUserID          = "user-1"
	identityTestSessionID       = "session-1"
	identityTestNewEmail        = "new@example.com"
	identityTestDisplayName     = "Ada"
	identityTestOnboardingEmail = "onboarding@example.com"
)

var (
	errTemporaryWriteFailure = errors.New("temporary write failure")
	errProfileNotFound       = errors.New("profile not found")
)

func newAuthServiceFixture(t *testing.T) *authServiceFixture {
	t.Helper()

	fixture := &authServiceFixture{
		authRepo:           newFakeAuthRepo(),
		userRepo:           newFakeUserRepo(),
		identityRepo:       newFakeAuthIdentityRepo(),
		products:           newFakeAccountProducts(),
		sessionRepo:        newFakeSessionRepo(),
		emailChallengeRepo: newFakeEmailAuthChallengeRepo(),
		email:              &fakeEmailService{},
		accessTokens:       newTestAccessTokens(t),
	}
	fixture.authRepo.identityRepo = fixture.identityRepo
	fixture.authRepo.userRepo = fixture.userRepo
	fixture.authRepo.products = fixture.products
	fixture.authRepo.emailChallengeRepo = fixture.emailChallengeRepo
	fixture.authRepo.sessionRepo = fixture.sessionRepo
	fixture.service = identity.NewService(
		fixture.authRepo,
		fixture.userRepo,
		fixture.identityRepo,
		fixture.sessionRepo,
		fixture.emailChallengeRepo,
		fixture.products,
		fixture.email,
		fixture.accessTokens,
		24*time.Hour,
		time.Hour,
	)

	return fixture
}

func newTestAccessTokens(t *testing.T) *authtoken.Service {
	t.Helper()

	key, err := authtoken.GenerateKey(authtoken.AlgorithmES256)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	keys, err := authtoken.NewKeySet(key)
	if err != nil {
		t.Fatalf("NewKeySet() error = %v", err)
	}

	accessTokens, err := authtoken.NewService(keys, "https://api.example.com", 5*time.Minute)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	return accessTokens
}

type authServiceFixture struct {
	service            *identity.Service
	authRepo           *fakeAuthRepo
	userRepo           *fakeUserRepo
	identityRepo       *fakeAuthIdentityRepo
	products           *fakeAccountProducts
	sessionRepo        *fakeSessionRepo
	emailChallengeRepo *fakeEmailAuthChallengeRepo
	email              *fakeEmailService
	accessTokens       *authtoken.Service
}

type fakeUserRepo struct {
	users                     map[string]*model.User
	byIDErr                   error
	byEmailErr                error
	updateErr                 error
	setPasswordErr            error
	removePasswordErr         error
	deleteAccountErr          error
	lastByEmail               string
	deletedID                 string
	setPasswordUserID         string
	setPasswordHash           string
	removePasswordUserID      string
	deleteAccountUserID       string
	completedOnboardingUserID string
	completedOnboardingAt     timestamp.Time
}

func newFakeUserRepo() *fakeUserRepo {
	return &fakeUserRepo{
		users: map[string]*model.User{},
	}
}

func (r *fakeUserRepo) ByID(_ context.Context, id string) (*model.User, error) {
	if r.byIDErr != nil {
		return nil, r.byIDErr
	}

	user, ok := r.users[id]
	if !ok {
		return nil, store.ErrUserNotFound
	}

	return cloneUser(user), nil
}

func (r *fakeUserRepo) ByEmail(_ context.Context, email string) (*model.User, error) {
	r.lastByEmail = email
	if r.byEmailErr != nil {
		return nil, r.byEmailErr
	}

	for _, user := range r.users {
		if user.Email == email {
			return cloneUser(user), nil
		}
	}

	return nil, store.ErrUserNotFound
}

func (r *fakeUserRepo) Update(_ context.Context, user *model.User) error {
	if r.updateErr != nil {
		return r.updateErr
	}

	if _, ok := r.users[user.ID]; !ok {
		return store.ErrUserNotFound
	}

	r.users[user.ID] = cloneUser(user)

	return nil
}

func (r *fakeUserRepo) SetPasswordIfUnset(_ context.Context, userID, passwordHash string) (*model.User, error) {
	if r.setPasswordErr != nil {
		return nil, r.setPasswordErr
	}

	user, ok := r.users[userID]
	if !ok {
		return nil, store.ErrUserNotFound
	}
	if user.HasPasswordConfigured() {
		return nil, store.ErrPasswordAlreadySet
	}

	r.setPasswordUserID = userID
	r.setPasswordHash = passwordHash
	user.PasswordHash = &passwordHash

	return cloneUser(user), nil
}

func (r *fakeUserRepo) RemovePasswordIfSet(_ context.Context, userID string) (*model.User, error) {
	if r.removePasswordErr != nil {
		return nil, r.removePasswordErr
	}

	user, ok := r.users[userID]
	if !ok {
		return nil, store.ErrUserNotFound
	}
	if !user.HasPasswordConfigured() {
		return nil, store.ErrPasswordNotSet
	}

	r.removePasswordUserID = userID
	user.PasswordHash = nil

	return cloneUser(user), nil
}

func (r *fakeUserRepo) DeleteAccountIfAllowed(ctx context.Context, userID string, checkAndPrepare store.TxHook) (string, error) {
	r.deleteAccountUserID = userID
	if r.deleteAccountErr != nil {
		return "", r.deleteAccountErr
	}

	user, ok := r.users[userID]
	if !ok {
		return "", store.ErrUserNotFound
	}

	if err := checkAndPrepare.RunInTx(ctx, nil); err != nil {
		return "", fmt.Errorf("account deletion hook: %w", err)
	}

	delete(r.users, userID)
	r.deletedID = userID

	return user.Email, nil
}

type fakeSessionRepo struct {
	sessionsByID         map[string]*model.Session
	sessionsByHash       map[string]*model.Session
	createErr            error
	byIDErr              error
	activeByIDCalls      int
	revokeErr            error
	created              *model.Session
	listUserID           string
	listActiveNow        timestamp.Time
	lastDeletedUserID    string
	lastDeletedID        string
	recentAuthSessionID  string
	recentAuthUserID     string
	recentAuthVerifiedAt timestamp.Time
}

func newFakeSessionRepo() *fakeSessionRepo {
	return &fakeSessionRepo{
		sessionsByID:   map[string]*model.Session{},
		sessionsByHash: map[string]*model.Session{},
	}
}

func (r *fakeSessionRepo) Create(_ context.Context, session *model.Session) error {
	if r.createErr != nil {
		return r.createErr
	}

	r.created = cloneSession(session)
	r.sessionsByID[session.ID] = cloneSession(session)
	r.sessionsByHash[session.TokenHash] = cloneSession(session)

	return nil
}

func (r *fakeSessionRepo) ByID(_ context.Context, id string) (*model.Session, error) {
	if r.byIDErr != nil {
		return nil, r.byIDErr
	}

	session, ok := r.sessionsByID[id]
	if !ok {
		return nil, store.ErrSessionNotFound
	}

	return cloneSession(session), nil
}

func (r *fakeSessionRepo) ListActiveByUser(_ context.Context, userID string, now timestamp.Time) ([]*model.Session, error) {
	r.listUserID = userID
	r.listActiveNow = now

	sessions := []*model.Session{}
	for _, session := range r.sessionsByID {
		if session.UserID == userID && session.ExpiresAt.After(now.Time) {
			sessions = append(sessions, cloneSession(session))
		}
	}

	return sessions, nil
}

func (r *fakeSessionRepo) UpdateRecentAuthVerifiedAt(_ context.Context, id, userID string, verifiedAt timestamp.Time) (*model.Session, error) {
	r.recentAuthSessionID = id
	r.recentAuthUserID = userID
	r.recentAuthVerifiedAt = verifiedAt

	session, ok := r.sessionsByID[id]
	if !ok || session.UserID != userID {
		return nil, store.ErrSessionNotFound
	}

	session.RecentAuthVerifiedAt = verifiedAt
	r.sessionsByHash[session.TokenHash] = cloneSession(session)

	return cloneSession(session), nil
}

func (r *fakeSessionRepo) ActiveByIDAndUser(_ context.Context, id, userID string, now timestamp.Time) (*model.Session, error) {
	r.activeByIDCalls++
	if r.byIDErr != nil {
		return nil, r.byIDErr
	}

	session, ok := r.sessionsByID[id]
	if !ok || session.UserID != userID || !session.ExpiresAt.After(now.Time) {
		return nil, store.ErrSessionNotFound
	}

	return cloneSession(session), nil
}

// fallbackDisplayName is the greeting product hooks use without a profile name.
const fallbackDisplayName = "User"

// The refresh-token state machine is tested against real SQLite and
// PostgreSQL repositories (auth_refresh_test.go), never against this fake,
// because its correctness lives in conditional SQL.
var errFakeRefreshUnsupported = errors.New("fake session repository does not model refresh tokens; use the real repository")

func (r *fakeSessionRepo) RefreshTokenState(context.Context, string, timestamp.Time) (*store.RefreshTokenState, error) {
	return nil, errFakeRefreshUnsupported
}

func (r *fakeSessionRepo) RotateRefreshToken(context.Context, string, string, timestamp.Time, int) (*model.Session, error) {
	return nil, errFakeRefreshUnsupported
}

func (r *fakeSessionRepo) RecoverRefreshToken(context.Context, store.RefreshTokenRecovery) (*model.Session, error) {
	return nil, errFakeRefreshUnsupported
}

func (r *fakeSessionRepo) EndSessionAfterRefreshTokenReuse(context.Context, string, string, timestamp.Time) error {
	return errFakeRefreshUnsupported
}

func (r *fakeSessionRepo) DeleteByAnyRefreshTokenHash(context.Context, string) error {
	return errFakeRefreshUnsupported
}

func (r *fakeSessionRepo) DeleteByIDAndUser(_ context.Context, id, userID string) error {
	r.lastDeletedID = id
	r.lastDeletedUserID = userID
	if r.revokeErr != nil {
		return r.revokeErr
	}

	session, ok := r.sessionsByID[id]
	if !ok || session.UserID != userID {
		return store.ErrSessionNotFound
	}

	delete(r.sessionsByID, id)
	delete(r.sessionsByHash, session.TokenHash)

	return nil
}

type fakeAuthRepo struct {
	identityRepo                  *fakeAuthIdentityRepo
	provisionErr                  error
	provisionOAuthErr             error
	connectOAuthErr               error
	requestEmailChangeErr         error
	completeEmailChangeErr        error
	markOAuthIdentityUsedErr      error
	completeResetChallengeErr     error
	createResetChallengeErr       error
	updatePasswordErr             error
	completePasswordResetErr      error
	completePasswordResetUser     string
	provisionedUser               *model.User
	provisionedIdentity           *model.AuthIdentity
	connectedIdentity             *model.AuthIdentity
	requestedEmailChangeUserID    string
	requestedEmailChangeSessionID string
	requestedEmailChangeEmail     string
	requestedEmailChangeHash      string
	oauthIdentityUsedID           string
	oauthIdentityUsedEmail        string
	userRepo                      *fakeUserRepo
	products                      *fakeAccountProducts
	emailChallengeRepo            *fakeEmailAuthChallengeRepo
	sessionRepo                   *fakeSessionRepo
	grant                         *model.AuthGrant
	updatePasswordUserID          string
	updatePasswordSessionID       string
	updatePasswordExpectedHash    string
	updatePasswordNewHash         string
	resetGrantHash                string
	resetPasswordHash             string
	resetSession                  *model.Session
}

func newFakeAuthRepo() *fakeAuthRepo {
	return &fakeAuthRepo{completePasswordResetUser: identityTestUserID}
}

func (r *fakeAuthRepo) CompleteEmailSignIn(
	ctx context.Context,
	challengeID, browserSecretHash, codeHash string,
	_ int,
	user *model.User,
	session *model.Session,
	now timestamp.Time,
	provision store.TxHook,
) (*model.User, error) {
	if r.provisionErr != nil {
		return nil, r.provisionErr
	}

	if r.emailChallengeRepo == nil {
		return nil, store.ErrEmailAuthChallengeNotFound
	}

	challenge, ok := r.emailChallengeRepo.challenges[challengeID]
	if !ok || challenge.BrowserSecretHash != browserSecretHash || challenge.Purpose != model.EmailAuthChallengePurposeSignIn || !challenge.ExpiresAt.After(now.Time) {
		return nil, store.ErrEmailAuthChallengeNotFound
	}
	if challenge.CodeHash != codeHash {
		challenge.FailedAttempts++

		return nil, store.ErrEmailAuthCodeInvalid
	}
	delete(r.emailChallengeRepo.challenges, challengeID)

	var authenticated *model.User
	if challenge.UserID != nil {
		authenticated, _ = r.userRepo.ByID(ctx, *challenge.UserID)
	}
	if r.userRepo != nil {
		if existing, err := r.userRepo.ByEmail(ctx, challenge.Email); err == nil {
			authenticated = existing
		} else if !errors.Is(err, store.ErrUserNotFound) {
			return nil, err
		}
	}

	if authenticated == nil {
		user.Email = challenge.Email
		if err := provision.RunInTx(ctx, nil); err != nil {
			return nil, fmt.Errorf("provisioning hook: %w", err)
		}
		r.provisionedUser = cloneUser(user)
		r.userRepo.users[user.ID] = cloneUser(user)
		authenticated = cloneUser(user)
	}

	session.UserID = authenticated.ID
	if r.sessionRepo != nil {
		r.sessionRepo.sessionsByID[session.ID] = cloneSession(session)
		r.sessionRepo.sessionsByHash[session.TokenHash] = cloneSession(session)
	}

	return authenticated, nil
}

func (r *fakeAuthRepo) CompleteRecentEmailAuth(ctx context.Context, challengeID, browserSecretHash, codeHash, userID, sessionID string, _ int, now timestamp.Time) (*model.Session, error) {
	challenge, ok := r.emailChallengeRepo.challenges[challengeID]
	if !ok || challenge.BrowserSecretHash != browserSecretHash || challenge.CodeHash != codeHash || challenge.Purpose != model.EmailAuthChallengePurposeRecentAuth || challenge.UserID == nil || *challenge.UserID != userID || challenge.SessionID == nil || *challenge.SessionID != sessionID || !challenge.ExpiresAt.After(now.Time) {
		return nil, store.ErrEmailAuthChallengeNotFound
	}
	delete(r.emailChallengeRepo.challenges, challengeID)

	return r.sessionRepo.UpdateRecentAuthVerifiedAt(ctx, sessionID, userID, now)
}

func (r *fakeAuthRepo) CreatePasswordResetChallenge(ctx context.Context, email string, challenge *model.EmailAuthChallenge) error {
	if r.createResetChallengeErr != nil {
		return r.createResetChallengeErr
	}

	user, err := r.userRepo.ByEmail(ctx, email)
	if err != nil {
		return err
	}
	if !user.HasPasswordConfigured() {
		return store.ErrPasswordNotSet
	}

	for id, existing := range r.emailChallengeRepo.challenges {
		if existing.UserID != nil && *existing.UserID == user.ID && existing.Purpose == model.EmailAuthChallengePurposePasswordReset {
			delete(r.emailChallengeRepo.challenges, id)
		}
	}
	r.grant = nil
	challenge.UserID = &user.ID
	r.emailChallengeRepo.challenges[challenge.ID] = cloneEmailAuthChallenge(challenge)

	return nil
}

func (r *fakeAuthRepo) CompletePasswordResetChallenge(
	_ context.Context,
	challengeID, browserSecretHash, codeHash string,
	_ int,
	grant *model.AuthGrant,
	now timestamp.Time,
) error {
	if r.completeResetChallengeErr != nil {
		return r.completeResetChallengeErr
	}

	challenge, ok := r.emailChallengeRepo.challenges[challengeID]
	if !ok || challenge.BrowserSecretHash != browserSecretHash || challenge.Purpose != model.EmailAuthChallengePurposePasswordReset || challenge.UserID == nil || !challenge.ExpiresAt.After(now.Time) {
		return store.ErrEmailAuthChallengeNotFound
	}
	if challenge.CodeHash != codeHash {
		challenge.FailedAttempts++

		return store.ErrEmailAuthCodeInvalid
	}

	delete(r.emailChallengeRepo.challenges, challengeID)
	grant.UserID = *challenge.UserID
	r.grant = cloneAuthGrant(grant)

	return nil
}

func (r *fakeAuthRepo) ProvisionOAuthAccount(ctx context.Context, user *model.User, identity *model.AuthIdentity, provision store.TxHook) error {
	if r.provisionOAuthErr != nil {
		return r.provisionOAuthErr
	}

	if err := provision.RunInTx(ctx, nil); err != nil {
		return fmt.Errorf("provisioning hook: %w", err)
	}

	r.provisionedUser = cloneUser(user)
	r.provisionedIdentity = cloneAuthIdentity(identity)

	return nil
}

func (r *fakeAuthRepo) ConnectOAuthIdentity(_ context.Context, identity *model.AuthIdentity) error {
	if r.connectOAuthErr != nil {
		return r.connectOAuthErr
	}

	r.connectedIdentity = cloneAuthIdentity(identity)
	if r.identityRepo != nil {
		if err := r.identityRepo.add(identity); err != nil {
			return err
		}
	}

	return nil
}

func (r *fakeAuthRepo) RequestEmailChange(ctx context.Context, userID, sessionID string, challenge *model.EmailAuthChallenge, loadDisplayName store.TxHook) (string, error) {
	if r.requestEmailChangeErr != nil {
		return "", r.requestEmailChangeErr
	}

	if r.userRepo == nil || r.emailChallengeRepo == nil {
		return "", store.ErrUserNotFound
	}

	user, ok := r.userRepo.users[userID]
	if !ok {
		return "", store.ErrUserNotFound
	}
	if user.Email == challenge.Email {
		return "", store.ErrEmailAlreadySet
	}
	for _, existing := range r.userRepo.users {
		if existing.Email == challenge.Email && existing.ID != userID {
			return "", store.ErrDuplicateEmail
		}
	}

	for id, existing := range r.emailChallengeRepo.challenges {
		if existing.UserID != nil && *existing.UserID == userID && existing.Purpose == model.EmailAuthChallengePurposeEmailChange {
			delete(r.emailChallengeRepo.challenges, id)
		}
	}
	challenge.UserID = &userID
	challenge.SessionID = &sessionID
	r.emailChallengeRepo.challenges[challenge.ID] = cloneEmailAuthChallenge(challenge)

	oldEmail := user.Email
	user.PendingEmail = &challenge.Email
	r.requestedEmailChangeUserID = userID
	r.requestedEmailChangeSessionID = sessionID
	r.requestedEmailChangeEmail = challenge.Email
	r.requestedEmailChangeHash = challenge.CodeHash

	if err := loadDisplayName.RunInTx(ctx, nil); err != nil {
		return "", fmt.Errorf("display name hook: %w", err)
	}

	return oldEmail, nil
}

func (r *fakeAuthRepo) CompleteEmailChange(_ context.Context, challengeID, browserSecretHash, codeHash, userID, sessionID string, _ int, now timestamp.Time) (*model.User, error) {
	if r.completeEmailChangeErr != nil {
		return nil, r.completeEmailChangeErr
	}

	if r.emailChallengeRepo == nil || r.userRepo == nil {
		return nil, store.ErrEmailAuthChallengeNotFound
	}

	challenge, ok := r.emailChallengeRepo.challenges[challengeID]
	if !ok || challenge.BrowserSecretHash != browserSecretHash || challenge.Purpose != model.EmailAuthChallengePurposeEmailChange || challenge.UserID == nil || *challenge.UserID != userID || challenge.SessionID == nil || *challenge.SessionID != sessionID || !challenge.ExpiresAt.After(now.Time) {
		return nil, store.ErrEmailAuthChallengeNotFound
	}
	if challenge.CodeHash != codeHash {
		challenge.FailedAttempts++

		return nil, store.ErrEmailAuthCodeInvalid
	}

	user, ok := r.userRepo.users[userID]
	if !ok {
		return nil, store.ErrUserNotFound
	}
	if user.PendingEmail == nil || *user.PendingEmail == "" {
		return nil, store.ErrPendingEmailMissing
	}
	if *user.PendingEmail != challenge.Email {
		return nil, store.ErrPendingEmailMismatch
	}

	pendingEmail := *user.PendingEmail
	for _, existing := range r.userRepo.users {
		if existing.Email == pendingEmail && existing.ID != user.ID {
			return nil, store.ErrDuplicateEmail
		}
	}

	delete(r.emailChallengeRepo.challenges, challengeID)
	user.Email = pendingEmail
	user.PendingEmail = nil
	for id, candidate := range r.emailChallengeRepo.challenges {
		if candidate.UserID != nil && *candidate.UserID == userID && candidate.Purpose == model.EmailAuthChallengePurposePasswordReset {
			delete(r.emailChallengeRepo.challenges, id)
		}
	}
	r.grant = nil

	return cloneUser(user), nil
}

func (r *fakeAuthRepo) MarkOAuthIdentityUsed(_ context.Context, identityID, userID, verifiedProviderEmail string, now timestamp.Time) error {
	if r.markOAuthIdentityUsedErr != nil {
		return r.markOAuthIdentityUsedErr
	}
	if r.identityRepo == nil {
		return store.ErrAuthIdentityNotFound
	}

	identity, ok := r.identityRepo.identities[identityID]
	if !ok || identity.UserID != userID {
		return store.ErrAuthIdentityNotFound
	}

	if verifiedProviderEmail != "" {
		identity.ProviderEmail = verifiedProviderEmail
	}
	identity.UpdatedAt = now
	identity.LastUsedAt = &now
	r.identityRepo.markedID = identityID
	r.oauthIdentityUsedID = identityID
	r.oauthIdentityUsedEmail = verifiedProviderEmail

	return nil
}

func (r *fakeUserRepo) CompleteOnboarding(ctx context.Context, userID string, now timestamp.Time, updateProfile store.TxHook) (string, error) {
	if err := updateProfile.RunInTx(ctx, nil); err != nil {
		return "", fmt.Errorf("onboarding hook: %w", err)
	}

	r.completedOnboardingUserID = userID
	r.completedOnboardingAt = now

	return identityTestOnboardingEmail, nil
}

func (r *fakeAuthRepo) UpdatePasswordAndReplaceSession(_ context.Context, change store.PasswordChange) (*model.Session, error) {
	if r.updatePasswordErr != nil {
		return nil, r.updatePasswordErr
	}

	r.updatePasswordUserID = change.UserID
	r.updatePasswordSessionID = change.CurrentSessionID
	r.updatePasswordExpectedHash = change.ExpectedPasswordHash
	r.updatePasswordNewHash = change.NewPasswordHash

	return &model.Session{
		ID:        change.ReplacementID,
		UserID:    change.UserID,
		TokenHash: change.ReplacementTokenHash,
		ExpiresAt: change.Now.Add(time.Hour),
		CreatedAt: change.Now, LastSeenAt: change.Now, RecentAuthVerifiedAt: change.Now,
	}, nil
}

func (r *fakeAuthRepo) CompletePasswordReset(_ context.Context, grantHash, passwordHash string, session *model.Session, _ timestamp.Time) (string, error) {
	if r.completePasswordResetErr != nil {
		return "", r.completePasswordResetErr
	}

	session.UserID = r.completePasswordResetUser
	r.resetGrantHash = grantHash
	r.resetPasswordHash = passwordHash
	r.resetSession = cloneSession(session)

	return r.completePasswordResetUser, nil
}

func (r *fakeAuthRepo) SetPasswordIfUnsetAndInvalidateRecovery(ctx context.Context, userID, passwordHash string) (*model.User, error) {
	return r.userRepo.SetPasswordIfUnset(ctx, userID, passwordHash)
}

func (r *fakeAuthRepo) RemovePasswordIfSetAndInvalidateRecovery(ctx context.Context, userID string) (*model.User, error) {
	return r.userRepo.RemovePasswordIfSet(ctx, userID)
}

// fakeAccountProducts stands in for the product side of identity workflows.
// Its transactional methods ignore the transaction: the fake repositories that
// call them have none.
type fakeAccountProducts struct {
	profiles           map[string]*model.Profile
	profileNameErr     error
	provisionErr       error
	provisionedUserIDs []string
	provisionedAt      timestamp.Time
}

func newFakeAccountProducts() *fakeAccountProducts {
	return &fakeAccountProducts{profiles: map[string]*model.Profile{}}
}

func (p *fakeAccountProducts) ProvisionAccount(_ context.Context, _ *sqlx.Tx, userID string, now timestamp.Time) error {
	if p.provisionErr != nil {
		return p.provisionErr
	}

	p.provisionedUserIDs = append(p.provisionedUserIDs, userID)
	p.provisionedAt = now
	p.profiles[userID] = &model.Profile{UserID: userID, CreatedAt: now, UpdatedAt: now}

	return nil
}

func (p *fakeAccountProducts) EmailChangeDisplayName(_ context.Context, _ *sqlx.Tx, userID string) (string, error) {
	if profile, ok := p.profiles[userID]; ok && profile.Name != "" {
		return profile.Name, nil
	}

	return fallbackDisplayName, nil
}

func (p *fakeAccountProducts) ProfileName(_ context.Context, userID string) (string, error) {
	if p.profileNameErr != nil {
		return "", p.profileNameErr
	}

	profile, ok := p.profiles[userID]
	if !ok {
		return "", errProfileNotFound
	}

	return profile.Name, nil
}

type fakeAuthIdentityRepo struct {
	identities           map[string]*model.AuthIdentity
	byProviderSubjectErr error
	byUserProviderErr    error
	listErr              error
	markUsedErr          error
	deleteErr            error
	markedID             string
	deletedUserID        string
	deletedProvider      model.OAuthProvider
}

func newFakeAuthIdentityRepo() *fakeAuthIdentityRepo {
	return &fakeAuthIdentityRepo{identities: map[string]*model.AuthIdentity{}}
}

func (r *fakeAuthIdentityRepo) ByProviderSubject(_ context.Context, provider model.OAuthProvider, providerSubject string) (*model.AuthIdentity, error) {
	if r.byProviderSubjectErr != nil {
		return nil, r.byProviderSubjectErr
	}

	for _, identity := range r.identities {
		if identity.Provider == provider && identity.ProviderSubject == providerSubject {
			return cloneAuthIdentity(identity), nil
		}
	}

	return nil, store.ErrAuthIdentityNotFound
}

func (r *fakeAuthIdentityRepo) ByUserProvider(_ context.Context, userID string, provider model.OAuthProvider) (*model.AuthIdentity, error) {
	if r.byUserProviderErr != nil {
		return nil, r.byUserProviderErr
	}

	for _, identity := range r.identities {
		if identity.UserID == userID && identity.Provider == provider {
			return cloneAuthIdentity(identity), nil
		}
	}

	return nil, store.ErrAuthIdentityNotFound
}

func (r *fakeAuthIdentityRepo) ListByUser(_ context.Context, userID string) ([]*model.AuthIdentity, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}

	var identities []*model.AuthIdentity
	for _, identity := range r.identities {
		if identity.UserID == userID {
			identities = append(identities, cloneAuthIdentity(identity))
		}
	}

	return identities, nil
}

func (r *fakeAuthIdentityRepo) MarkUsedWithProviderEmail(_ context.Context, id, providerEmail string, now timestamp.Time) error {
	if r.markUsedErr != nil {
		return r.markUsedErr
	}

	identity, ok := r.identities[id]
	if !ok {
		return store.ErrAuthIdentityNotFound
	}

	identity.ProviderEmail = providerEmail
	identity.UpdatedAt = now
	identity.LastUsedAt = &now
	r.markedID = id

	return nil
}

func (r *fakeAuthIdentityRepo) DeleteByUserProvider(_ context.Context, userID string, provider model.OAuthProvider) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}

	for id, identity := range r.identities {
		if identity.UserID == userID && identity.Provider == provider {
			delete(r.identities, id)
			r.deletedUserID = userID
			r.deletedProvider = provider

			return nil
		}
	}

	return store.ErrAuthIdentityNotFound
}

func (r *fakeAuthIdentityRepo) add(identity *model.AuthIdentity) error {
	for _, existing := range r.identities {
		if existing.Provider == identity.Provider && existing.ProviderSubject == identity.ProviderSubject {
			return store.ErrDuplicateAuthIdentityProviderSubject
		}
		if existing.UserID == identity.UserID && existing.Provider == identity.Provider {
			return store.ErrDuplicateAuthIdentityUserProvider
		}
	}

	r.identities[identity.ID] = cloneAuthIdentity(identity)

	return nil
}

type fakeEmailAuthChallengeRepo struct {
	challenges       map[string]*model.EmailAuthChallenge
	createErr        error
	createErrors     []error
	currentUserEmail string
}

func newFakeEmailAuthChallengeRepo() *fakeEmailAuthChallengeRepo {
	return &fakeEmailAuthChallengeRepo{challenges: map[string]*model.EmailAuthChallenge{}}
}

func (r *fakeEmailAuthChallengeRepo) Create(_ context.Context, challenge *model.EmailAuthChallenge) error {
	if len(r.createErrors) > 0 {
		err := r.createErrors[0]
		r.createErrors = r.createErrors[1:]
		if err != nil {
			return err
		}
	}
	if r.createErr != nil {
		return r.createErr
	}
	if challenge.Purpose == model.EmailAuthChallengePurposeRecentAuth && r.currentUserEmail != "" {
		challenge.Email = r.currentUserEmail
	}
	if challenge.ID == "" {
		challenge.ID = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(r.challenges)+1)
	}
	r.challenges[challenge.ID] = cloneEmailAuthChallenge(challenge)

	return nil
}

type fakeEmailService struct {
	passwordResetCodes   []emailCodeCall
	signInCodeEmails     []emailCodeCall
	recentAuthCodeEmails []emailCodeCall
	emailChangeCodes     []emailChangeCodeCall
	emailNotifications   []emailChangeNotificationCall
	oauthConnected       []oauthNotificationCall
	oauthDisconnected    []oauthNotificationCall
	err                  error
	notificationErr      error
}

type emailCodeCall struct {
	email  string
	code   string
	expiry time.Duration
}

type emailChangeCodeCall struct {
	newEmail string
	code     string
	userName string
	expiry   time.Duration
}

type emailChangeNotificationCall struct {
	oldEmail string
	newEmail string
	userName string
}

type oauthNotificationCall struct {
	email         string
	provider      string
	providerEmail string
	userName      string
}

func (s *fakeEmailService) SendPasswordResetCodeEmail(_ context.Context, email, code string, expiry time.Duration) error {
	s.passwordResetCodes = append(s.passwordResetCodes, emailCodeCall{email: email, code: code, expiry: expiry})

	return s.err
}

func (s *fakeEmailService) SendSignInCodeEmail(_ context.Context, email, code string, expiry time.Duration) error {
	s.signInCodeEmails = append(s.signInCodeEmails, emailCodeCall{email: email, code: code, expiry: expiry})

	return s.err
}

func (s *fakeEmailService) SendRecentAuthCodeEmail(_ context.Context, email, code string, expiry time.Duration) error {
	s.recentAuthCodeEmails = append(s.recentAuthCodeEmails, emailCodeCall{email: email, code: code, expiry: expiry})

	return s.err
}

func (s *fakeEmailService) SendEmailChangeCodeEmail(_ context.Context, newEmail, code, userName string, expiry time.Duration) error {
	s.emailChangeCodes = append(s.emailChangeCodes, emailChangeCodeCall{newEmail: newEmail, code: code, userName: userName, expiry: expiry})

	return s.err
}

func (s *fakeEmailService) SendEmailChangeNotification(_ context.Context, oldEmail, newEmail, userName string) error {
	s.emailNotifications = append(s.emailNotifications, emailChangeNotificationCall{oldEmail: oldEmail, newEmail: newEmail, userName: userName})

	return s.notificationErr
}

func (s *fakeEmailService) SendOAuthIdentityConnectedEmail(_ context.Context, email, provider, providerEmail, userName string) error {
	s.oauthConnected = append(s.oauthConnected, oauthNotificationCall{email: email, provider: provider, providerEmail: providerEmail, userName: userName})

	return s.notificationErr
}

func (s *fakeEmailService) SendOAuthIdentityDisconnectedEmail(_ context.Context, email, provider, providerEmail, userName string) error {
	s.oauthDisconnected = append(s.oauthDisconnected, oauthNotificationCall{email: email, provider: provider, providerEmail: providerEmail, userName: userName})

	return s.notificationErr
}

func testUser(t *testing.T, id, email, password string, _ bool) *model.User {
	t.Helper()

	user := &model.User{
		ID:        id,
		Email:     email,
		CreatedAt: timestamp.From(time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)),
	}
	if password != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			t.Fatalf("hash test password: %v", err)
		}

		hashString := string(hash)
		user.PasswordHash = &hashString
	}

	return user
}

func cloneUser(user *model.User) *model.User {
	if user == nil {
		return nil
	}

	cloned := *user

	return &cloned
}

func cloneSession(session *model.Session) *model.Session {
	if session == nil {
		return nil
	}

	cloned := *session

	return &cloned
}

func cloneAuthGrant(grant *model.AuthGrant) *model.AuthGrant {
	if grant == nil {
		return nil
	}

	cloned := *grant

	return &cloned
}

func cloneAuthIdentity(identity *model.AuthIdentity) *model.AuthIdentity {
	if identity == nil {
		return nil
	}

	cloned := *identity

	return &cloned
}

func cloneEmailAuthChallenge(challenge *model.EmailAuthChallenge) *model.EmailAuthChallenge {
	if challenge == nil {
		return nil
	}

	cloned := *challenge

	return &cloned
}
