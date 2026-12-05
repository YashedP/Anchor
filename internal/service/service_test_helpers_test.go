//nolint:wsl_v5 // Service test fakes group setup and state mutation tightly for readability.
package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	serviceTestUserID            = "user-1"
	serviceTestSessionID         = "session-1"
	serviceTestNewEmail          = "new@example.com"
	serviceTestDisplayName       = "Ada"
	serviceTestGoalID            = "goal-1"
	serviceTestAvatarContentType = "image/jpeg"
)

var (
	errTemporaryWriteFailure = errors.New("temporary write failure")
	errWelcomeEmailDown      = errors.New("welcome email down")
	errStorageDown           = errors.New("storage down")
	errEmailDown             = errors.New("email down")
	errAlreadyGone           = errors.New("already gone")
	errMissingObject         = errors.New("missing object")
)

func newAuthServiceFixture(t *testing.T) *authServiceFixture {
	t.Helper()

	fixture := &authServiceFixture{
		authRepo:           newFakeAuthRepo(),
		userRepo:           newFakeUserRepo(),
		identityRepo:       newFakeAuthIdentityRepo(),
		profileRepo:        newFakeProfileRepo(),
		sessionRepo:        newFakeSessionRepo(),
		emailChallengeRepo: newFakeEmailAuthChallengeRepo(),
		email:              &fakeEmailService{},
	}
	fixture.authRepo.identityRepo = fixture.identityRepo
	fixture.authRepo.userRepo = fixture.userRepo
	fixture.authRepo.profileRepo = fixture.profileRepo
	fixture.authRepo.emailChallengeRepo = fixture.emailChallengeRepo
	fixture.authRepo.sessionRepo = fixture.sessionRepo
	fixture.service = service.NewAuthService(
		fixture.authRepo,
		fixture.userRepo,
		fixture.identityRepo,
		fixture.profileRepo,
		fixture.sessionRepo,
		fixture.emailChallengeRepo,
		fixture.email,
		24*time.Hour,
		time.Hour,
	)

	return fixture
}

type authServiceFixture struct {
	service            *service.AuthService
	authRepo           *fakeAuthRepo
	userRepo           *fakeUserRepo
	identityRepo       *fakeAuthIdentityRepo
	profileRepo        *fakeProfileRepo
	sessionRepo        *fakeSessionRepo
	emailChallengeRepo *fakeEmailAuthChallengeRepo
	email              *fakeEmailService
}

type fakeUserRepo struct {
	users                  map[string]*model.User
	byIDErr                error
	byEmailErr             error
	updateErr              error
	deleteErr              error
	setPasswordErr         error
	removePasswordErr      error
	deleteAccountErr       error
	accountDeletion        *repository.AccountDeletionData
	lastByEmail            string
	deletedID              string
	setPasswordUserID      string
	setPasswordHash        string
	removePasswordUserID   string
	deleteAccountUserID    string
	deleteAccountCheckedAt timestamp.Time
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
		return nil, repository.ErrUserNotFound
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

	return nil, repository.ErrUserNotFound
}

func (r *fakeUserRepo) Update(_ context.Context, user *model.User) error {
	if r.updateErr != nil {
		return r.updateErr
	}

	if _, ok := r.users[user.ID]; !ok {
		return repository.ErrUserNotFound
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
		return nil, repository.ErrUserNotFound
	}
	if user.HasPasswordConfigured() {
		return nil, repository.ErrPasswordAlreadySet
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
		return nil, repository.ErrUserNotFound
	}
	if !user.HasPasswordConfigured() {
		return nil, repository.ErrPasswordNotSet
	}

	r.removePasswordUserID = userID
	user.PasswordHash = nil

	return cloneUser(user), nil
}

func (r *fakeUserRepo) Delete(_ context.Context, id string) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}

	if _, ok := r.users[id]; !ok {
		return repository.ErrUserNotFound
	}

	delete(r.users, id)
	r.deletedID = id

	return nil
}

func (r *fakeUserRepo) DeleteAccountIfAllowed(_ context.Context, userID string, now timestamp.Time) (*repository.AccountDeletionData, error) {
	r.deleteAccountUserID = userID
	r.deleteAccountCheckedAt = now
	if r.deleteAccountErr != nil {
		return nil, r.deleteAccountErr
	}

	user, ok := r.users[userID]
	if !ok {
		return nil, repository.ErrUserNotFound
	}

	data := &repository.AccountDeletionData{
		Email:       user.Email,
		DisplayName: "User",
	}
	if r.accountDeletion != nil {
		data = cloneAccountDeletionData(r.accountDeletion)
	}

	delete(r.users, userID)
	r.deletedID = userID

	return data, nil
}

type fakeSessionRepo struct {
	sessionsByID         map[string]*model.Session
	sessionsByHash       map[string]*model.Session
	createErr            error
	byTokenHashErr       error
	byIDErr              error
	updateStaleErr       error
	updateStaleOK        bool
	activeByIDCalls      int
	revokeErr            error
	created              *model.Session
	listUserID           string
	lastTokenHash        string
	listActiveNow        timestamp.Time
	lastDeletedUserID    string
	lastDeletedID        string
	lastSeenSessionID    string
	recentAuthSessionID  string
	recentAuthUserID     string
	recentAuthVerifiedAt timestamp.Time
	lastSeenAt           timestamp.Time
	staleBefore          timestamp.Time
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
		return nil, repository.ErrSessionNotFound
	}

	return cloneSession(session), nil
}

func (r *fakeSessionRepo) ByTokenHash(_ context.Context, tokenHash string) (*model.Session, error) {
	r.lastTokenHash = tokenHash
	if r.byTokenHashErr != nil {
		return nil, r.byTokenHashErr
	}

	session, ok := r.sessionsByHash[tokenHash]
	if !ok {
		return nil, repository.ErrSessionNotFound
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

func (r *fakeSessionRepo) UpdateLastSeenIfStale(_ context.Context, id string, lastSeenAt, staleBefore timestamp.Time) (bool, error) {
	r.lastSeenSessionID = id
	r.lastSeenAt = lastSeenAt
	r.staleBefore = staleBefore
	if r.updateStaleErr != nil {
		return false, r.updateStaleErr
	}

	if r.updateStaleOK {
		session, ok := r.sessionsByID[id]
		if ok {
			session.LastSeenAt = lastSeenAt
			r.sessionsByHash[session.TokenHash] = cloneSession(session)
		}
	}

	return r.updateStaleOK, nil
}

func (r *fakeSessionRepo) UpdateRecentAuthVerifiedAt(_ context.Context, id, userID string, verifiedAt timestamp.Time) error {
	r.recentAuthSessionID = id
	r.recentAuthUserID = userID
	r.recentAuthVerifiedAt = verifiedAt

	session, ok := r.sessionsByID[id]
	if !ok || session.UserID != userID {
		return repository.ErrSessionNotFound
	}

	session.RecentAuthVerifiedAt = verifiedAt
	r.sessionsByHash[session.TokenHash] = cloneSession(session)

	return nil
}

func (r *fakeSessionRepo) ActiveByIDAndUser(_ context.Context, id, userID string, now timestamp.Time) (*model.Session, error) {
	r.activeByIDCalls++
	if r.byIDErr != nil {
		return nil, r.byIDErr
	}

	session, ok := r.sessionsByID[id]
	if !ok || session.UserID != userID || !session.ExpiresAt.After(now.Time) {
		return nil, repository.ErrSessionNotFound
	}

	return cloneSession(session), nil
}

func (r *fakeSessionRepo) ActiveByPreviousTokenHash(_ context.Context, tokenHash string, now timestamp.Time) (*model.Session, error) {
	for _, session := range r.sessionsByID {
		if session.PreviousTokenHash != nil && *session.PreviousTokenHash == tokenHash && session.ExpiresAt.After(now.Time) {
			return cloneSession(session), nil
		}
	}

	return nil, repository.ErrSessionNotFound
}

func (r *fakeSessionRepo) RotateRefreshToken(_ context.Context, currentHash, newHash string, now timestamp.Time) (*model.Session, error) {
	session, ok := r.sessionsByHash[currentHash]
	if !ok || !session.ExpiresAt.After(now.Time) {
		return nil, repository.ErrSessionNotFound
	}

	stored := r.sessionsByID[session.ID]
	previous := stored.TokenHash
	stored.PreviousTokenHash = &previous
	stored.TokenHash = newHash
	stored.RotatedAt = &now
	stored.LastSeenAt = now
	delete(r.sessionsByHash, currentHash)
	r.sessionsByHash[newHash] = stored

	return cloneSession(stored), nil
}

func (r *fakeSessionRepo) DeleteByIDAndPreviousTokenHash(_ context.Context, id, tokenHash string) error {
	session, ok := r.sessionsByID[id]
	if !ok || session.PreviousTokenHash == nil || *session.PreviousTokenHash != tokenHash {
		return repository.ErrSessionNotFound
	}

	delete(r.sessionsByID, id)
	delete(r.sessionsByHash, session.TokenHash)

	return nil
}

func (r *fakeSessionRepo) DeleteByIDAndUser(_ context.Context, id, userID string) error {
	r.lastDeletedID = id
	r.lastDeletedUserID = userID
	if r.revokeErr != nil {
		return r.revokeErr
	}

	session, ok := r.sessionsByID[id]
	if !ok || session.UserID != userID {
		return repository.ErrSessionNotFound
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
	completeOnboardingErr         error
	completeEmailChangeErr        error
	markOAuthIdentityUsedErr      error
	completeResetChallengeErr     error
	createResetChallengeErr       error
	updatePasswordErr             error
	completePasswordResetErr      error
	completePasswordResetUser     string
	completedOnboardingUserID     string
	completedOnboardingName       string
	completedOnboardingAt         timestamp.Time
	provisionedUser               *model.User
	provisionedProfile            *model.Profile
	provisionedSubscription       *model.Subscription
	provisionedIdentity           *model.AuthIdentity
	connectedIdentity             *model.AuthIdentity
	requestedEmailChangeUserID    string
	requestedEmailChangeSessionID string
	requestedEmailChangeEmail     string
	requestedEmailChangeHash      string
	oauthIdentityUsedID           string
	oauthIdentityUsedEmail        string
	userRepo                      *fakeUserRepo
	profileRepo                   *fakeProfileRepo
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
	return &fakeAuthRepo{completePasswordResetUser: serviceTestUserID}
}

func (r *fakeAuthRepo) CompleteEmailSignIn(
	ctx context.Context,
	challengeID, browserSecretHash, codeHash string,
	_ int,
	user *model.User,
	profile *model.Profile,
	subscription *model.Subscription,
	session *model.Session,
	now timestamp.Time,
) (*model.User, error) {
	if r.provisionErr != nil {
		return nil, r.provisionErr
	}

	if r.emailChallengeRepo == nil {
		return nil, repository.ErrEmailAuthChallengeNotFound
	}

	challenge, ok := r.emailChallengeRepo.challenges[challengeID]
	if !ok || challenge.BrowserSecretHash != browserSecretHash || challenge.Purpose != model.EmailAuthChallengePurposeSignIn || !challenge.ExpiresAt.After(now.Time) {
		return nil, repository.ErrEmailAuthChallengeNotFound
	}
	if challenge.CodeHash != codeHash {
		challenge.FailedAttempts++

		return nil, repository.ErrEmailAuthCodeInvalid
	}
	delete(r.emailChallengeRepo.challenges, challengeID)

	var authenticated *model.User
	if challenge.UserID != nil {
		authenticated, _ = r.userRepo.ByID(ctx, *challenge.UserID)
	}
	if r.userRepo != nil {
		if existing, err := r.userRepo.ByEmail(ctx, challenge.Email); err == nil {
			authenticated = existing
		} else if !errors.Is(err, repository.ErrUserNotFound) {
			return nil, err
		}
	}

	if authenticated == nil {
		user.Email = challenge.Email
		r.provisionedUser = cloneUser(user)
		r.provisionedProfile = cloneProfile(profile)
		r.provisionedSubscription = cloneSubscription(subscription)
		r.userRepo.users[user.ID] = cloneUser(user)
		r.profileRepo.profiles[profile.UserID] = cloneProfile(profile)
		authenticated = cloneUser(user)
	}

	session.UserID = authenticated.ID
	if r.sessionRepo != nil {
		r.sessionRepo.sessionsByID[session.ID] = cloneSession(session)
		r.sessionRepo.sessionsByHash[session.TokenHash] = cloneSession(session)
	}

	return authenticated, nil
}

func (r *fakeAuthRepo) CompleteRecentEmailAuth(ctx context.Context, challengeID, browserSecretHash, codeHash, userID, sessionID string, _ int, now timestamp.Time) error {
	challenge, ok := r.emailChallengeRepo.challenges[challengeID]
	if !ok || challenge.BrowserSecretHash != browserSecretHash || challenge.CodeHash != codeHash || challenge.Purpose != model.EmailAuthChallengePurposeRecentAuth || challenge.UserID == nil || *challenge.UserID != userID || challenge.SessionID == nil || *challenge.SessionID != sessionID || !challenge.ExpiresAt.After(now.Time) {
		return repository.ErrEmailAuthChallengeNotFound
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
		return repository.ErrPasswordNotSet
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
		return repository.ErrEmailAuthChallengeNotFound
	}
	if challenge.CodeHash != codeHash {
		challenge.FailedAttempts++

		return repository.ErrEmailAuthCodeInvalid
	}

	delete(r.emailChallengeRepo.challenges, challengeID)
	grant.UserID = *challenge.UserID
	r.grant = cloneAuthGrant(grant)

	return nil
}

func (r *fakeAuthRepo) ProvisionOAuthAccount(_ context.Context, user *model.User, profile *model.Profile, subscription *model.Subscription, identity *model.AuthIdentity) error {
	if r.provisionOAuthErr != nil {
		return r.provisionOAuthErr
	}

	r.provisionedUser = cloneUser(user)
	r.provisionedProfile = cloneProfile(profile)
	r.provisionedSubscription = cloneSubscription(subscription)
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

func (r *fakeAuthRepo) RequestEmailChange(_ context.Context, userID, sessionID string, challenge *model.EmailAuthChallenge) (*repository.EmailChangeRequest, error) {
	if r.requestEmailChangeErr != nil {
		return nil, r.requestEmailChangeErr
	}

	if r.userRepo == nil || r.emailChallengeRepo == nil {
		return nil, repository.ErrUserNotFound
	}

	user, ok := r.userRepo.users[userID]
	if !ok {
		return nil, repository.ErrUserNotFound
	}
	if user.Email == challenge.Email {
		return nil, repository.ErrEmailAlreadySet
	}
	for _, existing := range r.userRepo.users {
		if existing.Email == challenge.Email && existing.ID != userID {
			return nil, repository.ErrDuplicateEmail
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

	displayName := "User"
	if r.profileRepo != nil {
		if profile, ok := r.profileRepo.profiles[userID]; ok && profile.Name != "" {
			displayName = profile.Name
		}
	}

	return &repository.EmailChangeRequest{OldEmail: oldEmail, DisplayName: displayName}, nil
}

func (r *fakeAuthRepo) CompleteEmailChange(_ context.Context, challengeID, browserSecretHash, codeHash, userID, sessionID string, _ int, now timestamp.Time) (*model.User, error) {
	if r.completeEmailChangeErr != nil {
		return nil, r.completeEmailChangeErr
	}

	if r.emailChallengeRepo == nil || r.userRepo == nil {
		return nil, repository.ErrEmailAuthChallengeNotFound
	}

	challenge, ok := r.emailChallengeRepo.challenges[challengeID]
	if !ok || challenge.BrowserSecretHash != browserSecretHash || challenge.Purpose != model.EmailAuthChallengePurposeEmailChange || challenge.UserID == nil || *challenge.UserID != userID || challenge.SessionID == nil || *challenge.SessionID != sessionID || !challenge.ExpiresAt.After(now.Time) {
		return nil, repository.ErrEmailAuthChallengeNotFound
	}
	if challenge.CodeHash != codeHash {
		challenge.FailedAttempts++

		return nil, repository.ErrEmailAuthCodeInvalid
	}

	user, ok := r.userRepo.users[userID]
	if !ok {
		return nil, repository.ErrUserNotFound
	}
	if user.PendingEmail == nil || *user.PendingEmail == "" {
		return nil, repository.ErrPendingEmailMissing
	}
	if *user.PendingEmail != challenge.Email {
		return nil, repository.ErrPendingEmailMismatch
	}

	pendingEmail := *user.PendingEmail
	for _, existing := range r.userRepo.users {
		if existing.Email == pendingEmail && existing.ID != user.ID {
			return nil, repository.ErrDuplicateEmail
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
		return repository.ErrAuthIdentityNotFound
	}

	identity, ok := r.identityRepo.identities[identityID]
	if !ok || identity.UserID != userID {
		return repository.ErrAuthIdentityNotFound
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

func (r *fakeAuthRepo) CompleteOnboarding(_ context.Context, userID, name string, now timestamp.Time) (string, error) {
	if r.completeOnboardingErr != nil {
		return "", r.completeOnboardingErr
	}

	r.completedOnboardingUserID = userID
	r.completedOnboardingName = name
	r.completedOnboardingAt = now

	return "user@example.com", nil
}

func (r *fakeAuthRepo) UpdatePasswordAndDeleteOtherSessions(
	_ context.Context,
	userID, currentSessionID, expectedPasswordHash, newPasswordHash string,
) error {
	if r.updatePasswordErr != nil {
		return r.updatePasswordErr
	}

	r.updatePasswordUserID = userID
	r.updatePasswordSessionID = currentSessionID
	r.updatePasswordExpectedHash = expectedPasswordHash
	r.updatePasswordNewHash = newPasswordHash

	return nil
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

type fakeProfileRepo struct {
	profiles    map[string]*model.Profile
	byUserIDErr error
	createErr   error
	updateErr   error
	lastUpdate  profileUpdateCall
}

type profileUpdateCall struct {
	userID string
	name   string
}

func newFakeProfileRepo() *fakeProfileRepo {
	return &fakeProfileRepo{profiles: map[string]*model.Profile{}}
}

func (r *fakeProfileRepo) ByUserID(_ context.Context, userID string) (*model.Profile, error) {
	if r.byUserIDErr != nil {
		return nil, r.byUserIDErr
	}

	profile, ok := r.profiles[userID]
	if !ok {
		return nil, repository.ErrProfileNotFound
	}

	return cloneProfile(profile), nil
}

func (r *fakeProfileRepo) Create(_ context.Context, profile *model.Profile) error {
	if r.createErr != nil {
		return r.createErr
	}

	r.profiles[profile.UserID] = cloneProfile(profile)

	return nil
}

func (r *fakeProfileRepo) UpdateName(_ context.Context, userID, name string) (*model.Profile, error) {
	r.lastUpdate = profileUpdateCall{userID: userID, name: name}
	if r.updateErr != nil {
		return nil, r.updateErr
	}

	profile, ok := r.profiles[userID]
	if !ok {
		return nil, repository.ErrProfileNotFound
	}

	profile.Name = name
	profile.UpdatedAt = timestamp.Now()

	return cloneProfile(profile), nil
}

type fakeAuthIdentityRepo struct {
	identities           map[string]*model.AuthIdentity
	byProviderSubjectErr error
	byUserProviderErr    error
	listErr              error
	countErr             error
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

	return nil, repository.ErrAuthIdentityNotFound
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

	return nil, repository.ErrAuthIdentityNotFound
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

func (r *fakeAuthIdentityRepo) CountByUser(_ context.Context, userID string) (int, error) {
	if r.countErr != nil {
		return 0, r.countErr
	}

	var count int
	for _, identity := range r.identities {
		if identity.UserID == userID {
			count++
		}
	}

	return count, nil
}

func (r *fakeAuthIdentityRepo) MarkUsed(_ context.Context, id string, now timestamp.Time) error {
	if r.markUsedErr != nil {
		return r.markUsedErr
	}

	identity, ok := r.identities[id]
	if !ok {
		return repository.ErrAuthIdentityNotFound
	}

	identity.UpdatedAt = now
	identity.LastUsedAt = &now
	r.markedID = id

	return nil
}

func (r *fakeAuthIdentityRepo) MarkUsedWithProviderEmail(_ context.Context, id, providerEmail string, now timestamp.Time) error {
	if r.markUsedErr != nil {
		return r.markUsedErr
	}

	identity, ok := r.identities[id]
	if !ok {
		return repository.ErrAuthIdentityNotFound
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

	return repository.ErrAuthIdentityNotFound
}

func (r *fakeAuthIdentityRepo) add(identity *model.AuthIdentity) error {
	for _, existing := range r.identities {
		if existing.Provider == identity.Provider && existing.ProviderSubject == identity.ProviderSubject {
			return repository.ErrDuplicateAuthIdentityProviderSubject
		}
		if existing.UserID == identity.UserID && existing.Provider == identity.Provider {
			return repository.ErrDuplicateAuthIdentityUserProvider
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
	welcomeEmails        []emailNameCall
	emailChangeCodes     []emailChangeCodeCall
	emailNotifications   []emailChangeNotificationCall
	oauthConnected       []oauthNotificationCall
	oauthDisconnected    []oauthNotificationCall
	accountDeleted       []emailNameCall
	err                  error
	notificationErr      error
}

type emailCodeCall struct {
	email  string
	code   string
	expiry time.Duration
}

type emailNameCall struct {
	email string
	name  string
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

func (s *fakeEmailService) SendWelcomeEmail(_ context.Context, email, name string) error {
	s.welcomeEmails = append(s.welcomeEmails, emailNameCall{email: email, name: name})

	return s.notificationErr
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

func (s *fakeEmailService) SendAccountDeletedEmail(_ context.Context, email, name string) error {
	s.accountDeleted = append(s.accountDeleted, emailNameCall{email: email, name: name})

	return s.err
}

type fakeSubscriptionReader struct {
	sub       *model.Subscription
	err       error
	userID    string
	readCalls int
}

func (r *fakeSubscriptionReader) Subscription(_ context.Context, userID string) (*model.Subscription, error) {
	r.userID = userID
	r.readCalls++
	if r.err != nil {
		return nil, r.err
	}

	if r.sub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.sub), nil
}

type fakeSubscriptionRepo struct {
	byIDSub                 *model.Subscription
	byUserSub               *model.Subscription
	byProviderSub           *model.Subscription
	byProviderCustomerSub   *model.Subscription
	hasBillingState         bool
	hasBillingStateErr      error
	err                     error
	recordApplied           bool
	recordErr               error
	reconcileApplied        bool
	reconcileErr            error
	applyApplied            bool
	applyErr                error
	lastByIDUserID          string
	lastByIDSubscriptionID  string
	lastProvider            model.SubscriptionProvider
	lastProviderSubID       string
	lastProviderCustomerID  string
	lastEvent               model.ProviderEvent
	lastEventSubscriptionID string
	lastReconcileRank       int
	lastApplyRank           int
	lastApplyUpdate         model.ProviderSubscriptionUpdate
}

func (r *fakeSubscriptionRepo) Create(context.Context, *model.Subscription) error {
	return nil
}

func (r *fakeSubscriptionRepo) ByID(_ context.Context, userID, subscriptionID string) (*model.Subscription, error) {
	r.lastByIDUserID = userID
	r.lastByIDSubscriptionID = subscriptionID
	if r.err != nil {
		return nil, r.err
	}

	if r.byIDSub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.byIDSub), nil
}

func (r *fakeSubscriptionRepo) ByUserID(_ context.Context, userID string) (*model.Subscription, error) {
	r.lastByIDUserID = userID
	if r.err != nil {
		return nil, r.err
	}

	if r.byUserSub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.byUserSub), nil
}

func (r *fakeSubscriptionRepo) HasBillingState(context.Context) (bool, error) {
	return r.hasBillingState, r.hasBillingStateErr
}

func (r *fakeSubscriptionRepo) ByProviderSubscriptionID(_ context.Context, provider model.SubscriptionProvider, providerSubID string) (*model.Subscription, error) {
	r.lastProvider = provider
	r.lastProviderSubID = providerSubID
	if r.err != nil {
		return nil, r.err
	}

	if r.byProviderSub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.byProviderSub), nil
}

func (r *fakeSubscriptionRepo) ByProviderCustomerID(_ context.Context, provider model.SubscriptionProvider, providerCustomerID string) (*model.Subscription, error) {
	r.lastProvider = provider
	r.lastProviderCustomerID = providerCustomerID
	if r.err != nil {
		return nil, r.err
	}

	if r.byProviderCustomerSub == nil {
		return nil, repository.ErrSubscriptionNotFound
	}

	return cloneSubscription(r.byProviderCustomerSub), nil
}

func (r *fakeSubscriptionRepo) RecordProviderEvent(_ context.Context, event model.ProviderEvent, subscriptionID string) (bool, error) {
	r.lastEvent = event
	r.lastEventSubscriptionID = subscriptionID

	return r.recordApplied, r.recordErr
}

func (r *fakeSubscriptionRepo) ReconcileProviderIdentifiers(
	_ context.Context,
	event model.ProviderEvent,
	subscriptionID string,
	rank int,
	providerCustomerID, providerSubscriptionID string,
) (bool, error) {
	r.lastEvent = event
	r.lastEventSubscriptionID = subscriptionID
	r.lastReconcileRank = rank
	r.lastProviderCustomerID = providerCustomerID
	r.lastProviderSubID = providerSubscriptionID

	return r.reconcileApplied, r.reconcileErr
}

func (r *fakeSubscriptionRepo) ApplyProviderEvent(_ context.Context, event model.ProviderEvent, subscriptionID string, rank int, update model.ProviderSubscriptionUpdate) (bool, error) {
	r.lastEvent = event
	r.lastEventSubscriptionID = subscriptionID
	r.lastApplyRank = rank
	r.lastApplyUpdate = update

	return r.applyApplied, r.applyErr
}

type fakeCheckoutReservationRepo struct{}

func (r *fakeCheckoutReservationRepo) Acquire(_ context.Context, _ string, candidate *model.CheckoutReservation) (*model.CheckoutReservation, error) {
	return candidate, nil
}

func (r *fakeCheckoutReservationRepo) Finalize(_ context.Context, reservationID, providerSessionID, checkoutURL string, now timestamp.Time) (*model.CheckoutReservation, error) {
	return &model.CheckoutReservation{
		ID:                reservationID,
		ProviderSessionID: &providerSessionID,
		CheckoutURL:       &checkoutURL,
		UpdatedAt:         now,
	}, nil
}

func (r *fakeCheckoutReservationRepo) ConfirmExpired(_ context.Context, _, _ string, _ timestamp.Time) (bool, error) {
	return true, nil
}

func (r *fakeCheckoutReservationRepo) Complete(_ context.Context, _ model.ProviderEvent, _ repository.CheckoutCompletion) (bool, error) {
	return true, nil
}

func (r *fakeCheckoutReservationRepo) Expire(_ context.Context, _ model.ProviderEvent, _ repository.CheckoutExpiration) (bool, error) {
	return true, nil
}

type fakeGoalRepo struct {
	goals                  map[string]*model.Goal
	count                  int
	err                    error
	createErr              error
	updateErr              error
	deleteErr              error
	completeErr            error
	uncompleteErr          error
	lastUserID             string
	lastGoalID             string
	lastSort               string
	lastLimit              int
	lastOffset             int
	lastCreated            *model.Goal
	lastEntryCount         int
	lastCreateLimit        int
	createConstraints      []repository.GoalCreationConstraint
	lastUpdatedUserID      string
	lastUpdatedGoalID      string
	lastUpdatedTitle       string
	lastUpdatedDescription string
	lastDeletedUserID      string
	lastDeletedGoalID      string
	lastCompletedUserID    string
	lastCompletedGoalID    string
	lastCompletedStep      int
	lastCompletedTotal     int
	lastUncompletedUserID  string
	lastUncompletedGoalID  string
	lastUncompletedStep    int
}

func newFakeGoalRepo() *fakeGoalRepo {
	return &fakeGoalRepo{goals: map[string]*model.Goal{}}
}

func (r *fakeGoalRepo) CreateWithEntriesWithinLimit(
	_ context.Context,
	goal *model.Goal,
	entryCount int,
	constraint repository.GoalCreationConstraint,
) error {
	r.lastUserID = goal.UserID
	r.lastCreateLimit = constraint.Limit
	r.createConstraints = append(r.createConstraints, constraint)
	if r.createErr != nil {
		return r.createErr
	}
	if constraint.Limit != -1 && r.count >= constraint.Limit {
		return repository.ErrGoalLimitReached
	}

	r.lastCreated = cloneGoal(goal)
	r.lastEntryCount = entryCount

	r.goals[goal.ID] = cloneGoal(goal)

	return nil
}

func (r *fakeGoalRepo) ByID(_ context.Context, userID, goalID string) (*model.Goal, error) {
	r.lastUserID = userID
	r.lastGoalID = goalID
	if r.err != nil {
		return nil, r.err
	}

	goal, ok := r.goals[goalID]
	if !ok || goal.UserID != userID {
		return nil, repository.ErrGoalNotFound
	}

	return cloneGoal(goal), nil
}

func (r *fakeGoalRepo) Goals(_ context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error) {
	r.lastUserID = userID
	r.lastSort = sortBy
	r.lastLimit = limit
	r.lastOffset = offset
	if r.err != nil {
		return nil, r.err
	}

	var goals []*model.Goal
	for _, goal := range r.goals {
		if goal.UserID == userID {
			goals = append(goals, cloneGoal(goal))
		}
	}

	return goals, nil
}

func (r *fakeGoalRepo) UpdateMetadata(
	_ context.Context,
	userID, goalID, title, description string,
) (*model.Goal, error) {
	r.lastUpdatedUserID = userID
	r.lastUpdatedGoalID = goalID
	r.lastUpdatedTitle = title
	r.lastUpdatedDescription = description
	if r.updateErr != nil {
		return nil, r.updateErr
	}

	goal, ok := r.goals[goalID]
	if !ok || goal.UserID != userID {
		return nil, repository.ErrGoalNotFound
	}

	goal.Title = title
	goal.Description = description

	return cloneGoal(goal), nil
}

func (r *fakeGoalRepo) Delete(_ context.Context, userID, goalID string) error {
	r.lastDeletedUserID = userID
	r.lastDeletedGoalID = goalID
	if r.deleteErr != nil {
		return r.deleteErr
	}

	delete(r.goals, goalID)

	return nil
}

func (r *fakeGoalRepo) CompleteEntry(_ context.Context, userID, goalID string, step, totalSteps int) (*model.Goal, error) {
	r.lastCompletedUserID = userID
	r.lastCompletedGoalID = goalID
	r.lastCompletedStep = step
	r.lastCompletedTotal = totalSteps
	if r.completeErr != nil {
		return nil, r.completeErr
	}

	goal := &model.Goal{ID: goalID, UserID: userID, CurrentStep: step, Status: model.GoalStatusActive}
	if step == totalSteps {
		goal.Status = model.GoalStatusCompleted
	}

	return goal, nil
}

func (r *fakeGoalRepo) UncompleteEntry(_ context.Context, userID, goalID string, step int) (*model.Goal, error) {
	r.lastUncompletedUserID = userID
	r.lastUncompletedGoalID = goalID
	r.lastUncompletedStep = step
	if r.uncompleteErr != nil {
		return nil, r.uncompleteErr
	}

	return &model.Goal{ID: goalID, UserID: userID, CurrentStep: step - 1, Status: model.GoalStatusActive}, nil
}

type fakeGoalEntryRepo struct {
	entries       []*model.GoalEntry
	err           error
	updateErr     error
	lastUserID    string
	lastGoalID    string
	lastStep      int
	lastNote      string
	lastCompleted *timestamp.Time
}

func (r *fakeGoalEntryRepo) Entries(_ context.Context, userID, goalID string) ([]*model.GoalEntry, error) {
	r.lastUserID = userID
	r.lastGoalID = goalID
	if r.err != nil {
		return nil, r.err
	}

	entries := make([]*model.GoalEntry, 0, len(r.entries))
	for _, entry := range r.entries {
		if entry.GoalID == goalID {
			entries = append(entries, cloneGoalEntry(entry))
		}
	}

	return entries, nil
}

func (r *fakeGoalEntryRepo) UpdateEntry(_ context.Context, userID, goalID string, step int, note string, completedAt *timestamp.Time) error {
	r.lastUserID = userID
	r.lastGoalID = goalID
	r.lastStep = step
	r.lastNote = note
	r.lastCompleted = completedAt

	return r.updateErr
}

type fakeFileRepo struct {
	files          map[string]*model.File
	fileByTypeErr  error
	byIDErr        error
	allFilesErr    error
	deleteErr      error
	replaceErr     error
	replaced       *model.File
	deletedUserID  string
	deletedFileID  string
	lastByIDUserID string
	lastByIDFileID string
}

func newFakeFileRepo() *fakeFileRepo {
	return &fakeFileRepo{files: map[string]*model.File{}}
}

func (r *fakeFileRepo) ByID(_ context.Context, userID, id string) (*model.File, error) {
	r.lastByIDUserID = userID
	r.lastByIDFileID = id
	if r.byIDErr != nil {
		return nil, r.byIDErr
	}

	file, ok := r.files[id]
	if !ok || file.UserID != userID {
		return nil, repository.ErrFileNotFound
	}

	return cloneFile(file), nil
}

func (r *fakeFileRepo) FileByType(_ context.Context, userID, ownerType, ownerID string, fileType model.FileType) (*model.File, error) {
	if r.fileByTypeErr != nil {
		return nil, r.fileByTypeErr
	}

	for _, file := range r.files {
		if file.UserID == userID && file.OwnerType == ownerType && file.OwnerID == ownerID && file.Type == fileType {
			return cloneFile(file), nil
		}
	}

	return nil, repository.ErrFileNotFound
}

func (r *fakeFileRepo) AllUserFiles(_ context.Context, userID string) ([]*model.File, error) {
	if r.allFilesErr != nil {
		return nil, r.allFilesErr
	}

	var files []*model.File
	for _, file := range r.files {
		if file.UserID == userID {
			files = append(files, cloneFile(file))
		}
	}

	return files, nil
}

func (r *fakeFileRepo) Delete(_ context.Context, userID, id string) error {
	r.deletedUserID = userID
	r.deletedFileID = id
	if r.deleteErr != nil {
		return r.deleteErr
	}

	delete(r.files, id)

	return nil
}

func (r *fakeFileRepo) ReplaceAvatar(_ context.Context, file *model.File) (*model.File, error) {
	r.replaced = cloneFile(file)
	if r.replaceErr != nil {
		return nil, r.replaceErr
	}

	var previous *model.File
	for id, existing := range r.files {
		if existing.UserID == file.UserID && existing.OwnerType == file.OwnerType && existing.OwnerID == file.OwnerID && existing.Type == model.FileTypeAvatar {
			previous = cloneFile(existing)
			delete(r.files, id)
		}
	}

	r.files[file.ID] = cloneFile(file)

	return previous, nil
}

type fakeStorage struct {
	putErr      error
	getErr      error
	deleteErr   error
	putKey      string
	putBody     []byte
	putOptions  storage.PutObjectOptions
	deletedKeys []string
	object      *storage.Object
}

func (s *fakeStorage) PutObject(_ context.Context, key string, body io.Reader, opts storage.PutObjectOptions) error {
	s.putKey = key
	s.putOptions = opts
	content, _ := io.ReadAll(body)
	s.putBody = content

	return s.putErr
}

func (s *fakeStorage) GetObject(context.Context, string) (*storage.Object, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}

	if s.object == nil {
		return nil, errMissingObject
	}

	return s.object, nil
}

func (s *fakeStorage) DeleteObject(_ context.Context, key string) error {
	s.deletedKeys = append(s.deletedKeys, key)

	return s.deleteErr
}

type readSeekCloser struct {
	*bytes.Reader
}

func (r readSeekCloser) Close() error {
	return nil
}

func validPNGMultipartFile(t *testing.T) (multipart.File, *multipart.FileHeader) {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}

	return readSeekCloser{Reader: bytes.NewReader(buf.Bytes())}, &multipart.FileHeader{Filename: "avatar.png"}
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

func cloneProfile(profile *model.Profile) *model.Profile {
	if profile == nil {
		return nil
	}

	cloned := *profile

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

func cloneSubscription(subscription *model.Subscription) *model.Subscription {
	if subscription == nil {
		return nil
	}

	cloned := *subscription

	return &cloned
}

func cloneGoal(goal *model.Goal) *model.Goal {
	if goal == nil {
		return nil
	}

	cloned := *goal

	return &cloned
}

func cloneGoalEntry(entry *model.GoalEntry) *model.GoalEntry {
	if entry == nil {
		return nil
	}

	cloned := *entry

	return &cloned
}

func cloneFile(file *model.File) *model.File {
	if file == nil {
		return nil
	}

	cloned := *file

	return &cloned
}

func cloneAccountDeletionData(data *repository.AccountDeletionData) *repository.AccountDeletionData {
	if data == nil {
		return nil
	}

	cloned := *data
	cloned.CleanupJobs = make([]*model.ObjectCleanupJob, 0, len(data.CleanupJobs))
	for _, job := range data.CleanupJobs {
		clonedJob := *job
		cloned.CleanupJobs = append(cloned.CleanupJobs, &clonedJob)
	}

	return &cloned
}
