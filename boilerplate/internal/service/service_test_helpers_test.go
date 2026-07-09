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
	errDeleteFailed          = errors.New("delete failed")
	errMissingObject         = errors.New("missing object")
)

func newAuthServiceFixture(t *testing.T) *authServiceFixture {
	t.Helper()

	fixture := &authServiceFixture{
		authRepo:         newFakeAuthRepo(),
		userRepo:         newFakeUserRepo(),
		userEmailRepo:    newFakeUserEmailRepo(),
		identityRepo:     newFakeAuthIdentityRepo(),
		profileRepo:      newFakeProfileRepo(),
		tokenRepo:        newFakeTokenRepo(),
		sessionRepo:      newFakeSessionRepo(),
		loginAttemptRepo: newFakeLoginAttemptRepo(),
		email:            &fakeEmailService{},
	}
	fixture.userEmailRepo.userRepo = fixture.userRepo
	fixture.authRepo.identityRepo = fixture.identityRepo
	fixture.authRepo.userEmailRepo = fixture.userEmailRepo
	fixture.authRepo.userRepo = fixture.userRepo
	fixture.authRepo.tokenRepo = fixture.tokenRepo
	fixture.authRepo.profileRepo = fixture.profileRepo
	fixture.authRepo.loginAttemptRepo = fixture.loginAttemptRepo
	fixture.loginAttemptRepo.sessionRepo = fixture.sessionRepo
	fixture.service = service.NewAuthService(
		fixture.authRepo,
		fixture.userRepo,
		fixture.userEmailRepo,
		fixture.identityRepo,
		fixture.profileRepo,
		fixture.tokenRepo,
		fixture.sessionRepo,
		fixture.loginAttemptRepo,
		fixture.email,
		24*time.Hour,
		time.Hour,
	)

	return fixture
}

type authServiceFixture struct {
	service          *service.AuthService
	authRepo         *fakeAuthRepo
	userRepo         *fakeUserRepo
	userEmailRepo    *fakeUserEmailRepo
	identityRepo     *fakeAuthIdentityRepo
	profileRepo      *fakeProfileRepo
	tokenRepo        *fakeTokenRepo
	sessionRepo      *fakeSessionRepo
	loginAttemptRepo *fakeLoginAttemptRepo
	email            *fakeEmailService
}

type fakeUserRepo struct {
	users                  map[string]*model.User
	loginEmailOwners       map[string]string
	byIDErr                error
	byLoginEmailErr        error
	updateErr              error
	deleteErr              error
	setPasswordErr         error
	removePasswordErr      error
	deleteAccountErr       error
	accountDeletion        *repository.AccountDeletionData
	lastByLoginEmail       string
	deletedID              string
	setPasswordUserID      string
	setPasswordHash        string
	removePasswordUserID   string
	deleteAccountUserID    string
	deleteAccountCheckedAt timestamp.Time
}

type fakeUserEmailRepo struct {
	userRepo      *fakeUserRepo
	emails        map[string]*model.UserEmail
	byEmailErr    error
	claimErr      error
	lastByEmail   string
	lastClaimed   *model.UserEmail
	claimedEmails []*model.UserEmail
}

func newFakeUserEmailRepo() *fakeUserEmailRepo {
	return &fakeUserEmailRepo{emails: map[string]*model.UserEmail{}}
}

func (r *fakeUserEmailRepo) ByEmail(_ context.Context, email string) (*model.UserEmail, error) {
	r.lastByEmail = email
	if r.byEmailErr != nil {
		return nil, r.byEmailErr
	}

	userEmail, ok := r.emails[email]
	if !ok {
		if r.userRepo != nil {
			for _, user := range r.userRepo.users {
				if user.PrimaryEmail == email {
					return &model.UserEmail{
						ID:        "primary-" + user.ID,
						UserID:    user.ID,
						Email:     user.PrimaryEmail,
						CreatedAt: user.CreatedAt,
						UpdatedAt: user.CreatedAt,
					}, nil
				}
			}
		}

		return nil, repository.ErrUserEmailNotFound
	}

	return cloneUserEmail(userEmail), nil
}

func (r *fakeUserEmailRepo) ClaimEmail(_ context.Context, userID, email string, now timestamp.Time) (*model.UserEmail, error) {
	if r.claimErr != nil {
		return nil, r.claimErr
	}

	if existing, ok := r.emails[email]; ok && existing.UserID != userID {
		return nil, repository.ErrDuplicateUserEmail
	}

	userEmail, ok := r.emails[email]
	if !ok {
		userEmail = &model.UserEmail{
			ID:        fmt.Sprintf("user-email-%d", len(r.emails)+1),
			UserID:    userID,
			Email:     email,
			CreatedAt: now,
		}
	}

	userEmail.UpdatedAt = now

	if err := r.add(userEmail); err != nil {
		return nil, err
	}
	r.lastClaimed = cloneUserEmail(userEmail)
	r.claimedEmails = append(r.claimedEmails, cloneUserEmail(userEmail))

	return cloneUserEmail(userEmail), nil
}

func (r *fakeUserEmailRepo) add(email *model.UserEmail) error {
	if existing, ok := r.emails[email.Email]; ok && existing.UserID != email.UserID {
		return repository.ErrDuplicateUserEmail
	}

	r.emails[email.Email] = cloneUserEmail(email)

	return nil
}

func newFakeUserRepo() *fakeUserRepo {
	return &fakeUserRepo{
		users:            map[string]*model.User{},
		loginEmailOwners: map[string]string{},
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

func (r *fakeUserRepo) ByLoginEmail(_ context.Context, email string) (*model.User, error) {
	r.lastByLoginEmail = email
	if r.byLoginEmailErr != nil {
		return nil, r.byLoginEmailErr
	}

	if userID, ok := r.loginEmailOwners[email]; ok {
		user, ok := r.users[userID]
		if !ok {
			return nil, repository.ErrUserNotFound
		}

		return cloneUser(user), nil
	}

	for _, user := range r.users {
		if user.PrimaryEmail == email {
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
		Email:       user.PrimaryEmail,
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
		if session.UserID == userID && session.RevokedAt == nil && session.ExpiresAt.After(now.Time) {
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

func (r *fakeSessionRepo) Revoke(_ context.Context, id string, revokedAt timestamp.Time) error {
	if r.revokeErr != nil {
		return r.revokeErr
	}

	session, ok := r.sessionsByID[id]
	if !ok {
		return repository.ErrSessionNotFound
	}

	session.RevokedAt = &revokedAt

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

type fakeTokenRepo struct {
	tokens      []*model.Token
	createErr   error
	consumeErr  error
	deleteErr   error
	replaceErr  error
	deleted     []tokenDeleteCall
	consumed    []tokenConsumeCall
	replaced    []string
	createdHash string
}

type tokenDeleteCall struct {
	userID    string
	tokenType model.TokenType
}

type tokenConsumeCall struct {
	tokenHash    string
	expectedType model.TokenType
}

func newFakeTokenRepo() *fakeTokenRepo {
	return &fakeTokenRepo{}
}

func (r *fakeTokenRepo) Create(_ context.Context, token *model.Token) error {
	if r.createErr != nil {
		return r.createErr
	}

	tokenCopy := cloneToken(token)
	r.tokens = append(r.tokens, tokenCopy)
	r.createdHash = token.TokenHash

	return nil
}

func (r *fakeTokenRepo) ConsumeToken(_ context.Context, tokenHash string, expectedType model.TokenType) (*model.Token, error) {
	r.consumed = append(r.consumed, tokenConsumeCall{tokenHash: tokenHash, expectedType: expectedType})
	if r.consumeErr != nil {
		return nil, r.consumeErr
	}

	now := time.Now()
	for _, token := range r.tokens {
		if token.TokenHash == tokenHash && token.Type == expectedType && token.UsedAt == nil && token.ExpiresAt.After(now) {
			token.UsedAt = timestamp.Ptr(now)

			return cloneToken(token), nil
		}
	}

	return nil, repository.ErrTokenNotFound
}

func (r *fakeTokenRepo) DeleteByUserAndType(_ context.Context, userID string, tokenType model.TokenType) error {
	r.deleted = append(r.deleted, tokenDeleteCall{userID: userID, tokenType: tokenType})
	if r.deleteErr != nil {
		return r.deleteErr
	}

	filtered := r.tokens[:0]
	for _, token := range r.tokens {
		if token.UserID == userID && token.Type == tokenType && token.UsedAt == nil {
			continue
		}
		filtered = append(filtered, token)
	}
	r.tokens = filtered

	return nil
}

func (r *fakeTokenRepo) ReplaceByUserAndType(_ context.Context, token *model.Token) error {
	if r.replaceErr != nil {
		return r.replaceErr
	}

	filtered := r.tokens[:0]
	for _, existing := range r.tokens {
		if existing.UserID == token.UserID && existing.Type == token.Type && existing.UsedAt == nil {
			continue
		}
		filtered = append(filtered, existing)
	}
	filtered = append(filtered, cloneToken(token))
	r.tokens = filtered
	r.replaced = append(r.replaced, token.TokenHash)
	r.createdHash = token.TokenHash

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
	consumeGrantErr               error
	updatePasswordErr             error
	completePasswordResetErr      error
	completePasswordResetUser     string
	completedOnboardingUserID     string
	completedOnboardingName       string
	completedOnboardingAt         timestamp.Time
	provisionedUser               *model.User
	provisionedPrimaryEmail       *model.UserEmail
	provisionedProfile            *model.Profile
	provisionedSubscription       *model.Subscription
	provisionedIdentity           *model.AuthIdentity
	connectedIdentity             *model.AuthIdentity
	connectedEmail                *model.UserEmail
	requestedEmailChangeUserID    string
	requestedEmailChangeSessionID string
	requestedEmailChangeEmail     string
	requestedEmailChangeHash      string
	oauthIdentityUsedID           string
	oauthIdentityUsedEmail        string
	oauthIdentityUsedEmailOK      bool
	userRepo                      *fakeUserRepo
	userEmailRepo                 *fakeUserEmailRepo
	tokenRepo                     *fakeTokenRepo
	profileRepo                   *fakeProfileRepo
	loginAttemptRepo              *fakeLoginAttemptRepo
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

func (r *fakeAuthRepo) ApproveMagicLinkAndProvisionAccount(
	ctx context.Context,
	magicTokenHash string,
	user *model.User,
	primaryEmail *model.UserEmail,
	profile *model.Profile,
	subscription *model.Subscription,
	approvedAt timestamp.Time,
) (string, error) {
	if r.provisionErr != nil {
		return "", r.provisionErr
	}

	if r.loginAttemptRepo == nil {
		return "", repository.ErrLoginAttemptNotFound
	}

	var attempt *model.LoginAttempt
	for _, candidate := range r.loginAttemptRepo.attempts {
		if candidate.MagicTokenHash == magicTokenHash &&
			candidate.Purpose == model.LoginAttemptPurposeSignIn &&
			candidate.Status == model.LoginAttemptStatusPending &&
			candidate.ExpiresAt.After(approvedAt.Time) {
			attempt = candidate

			break
		}
	}
	if attempt == nil {
		return "", repository.ErrLoginAttemptNotFound
	}

	attempt.Status = model.LoginAttemptStatusApproved
	attempt.ApprovedAt = &approvedAt

	if attempt.UserID != nil {
		return *attempt.UserID, nil
	}

	if r.userRepo != nil {
		if existing, err := r.userRepo.ByLoginEmail(ctx, attempt.Email); err == nil {
			attempt.UserID = &existing.ID

			return existing.ID, nil
		} else if !errors.Is(err, repository.ErrUserNotFound) {
			return "", err
		}
	}

	user.PrimaryEmail = attempt.Email
	primaryEmail.Email = attempt.Email
	r.provisionedUser = cloneUser(user)
	r.provisionedPrimaryEmail = cloneUserEmail(primaryEmail)
	r.provisionedProfile = cloneProfile(profile)
	r.provisionedSubscription = cloneSubscription(subscription)

	if r.userRepo != nil {
		r.userRepo.users[user.ID] = cloneUser(user)
	}
	if r.userEmailRepo != nil {
		if err := r.userEmailRepo.add(primaryEmail); err != nil {
			return "", err
		}
	}
	if r.profileRepo != nil {
		r.profileRepo.profiles[profile.UserID] = cloneProfile(profile)
	}

	attempt.UserID = &user.ID

	return user.ID, nil
}

func (r *fakeAuthRepo) ProvisionOAuthAccount(_ context.Context, user *model.User, primaryEmail *model.UserEmail, profile *model.Profile, subscription *model.Subscription, identity *model.AuthIdentity) error {
	if r.provisionOAuthErr != nil {
		return r.provisionOAuthErr
	}

	r.provisionedUser = cloneUser(user)
	r.provisionedPrimaryEmail = cloneUserEmail(primaryEmail)
	r.provisionedProfile = cloneProfile(profile)
	r.provisionedSubscription = cloneSubscription(subscription)
	r.provisionedIdentity = cloneAuthIdentity(identity)

	return nil
}

func (r *fakeAuthRepo) ConnectOAuthIdentity(_ context.Context, identity *model.AuthIdentity, email *model.UserEmail) error {
	if r.connectOAuthErr != nil {
		return r.connectOAuthErr
	}

	r.connectedIdentity = cloneAuthIdentity(identity)
	r.connectedEmail = cloneUserEmail(email)
	if r.identityRepo != nil {
		if err := r.identityRepo.add(identity); err != nil {
			return err
		}
	}
	if r.userEmailRepo != nil && email != nil {
		if err := r.userEmailRepo.add(email); err != nil {
			return err
		}
	}

	return nil
}

func (r *fakeAuthRepo) RequestEmailChange(ctx context.Context, userID, sessionID, newEmail, tokenHash string, expiresAt, now timestamp.Time) (*repository.EmailChangeRequest, error) {
	if r.requestEmailChangeErr != nil {
		return nil, r.requestEmailChangeErr
	}

	if r.userRepo == nil || r.tokenRepo == nil || r.userEmailRepo == nil {
		return nil, repository.ErrUserNotFound
	}

	user, ok := r.userRepo.users[userID]
	if !ok {
		return nil, repository.ErrUserNotFound
	}
	if user.PrimaryEmail == newEmail {
		return nil, repository.ErrEmailAlreadySet
	}
	existing, err := r.userEmailRepo.ByEmail(ctx, newEmail)
	switch {
	case err == nil && existing.UserID != userID:
		return nil, repository.ErrDuplicateUserEmail
	case err == nil:
		// Same-user aliases can be promoted to primary after verification.
	case errors.Is(err, repository.ErrUserEmailNotFound):
		// Unclaimed email; verification will claim it if it is still available.
	case err != nil:
		return nil, err
	}

	filtered := r.tokenRepo.tokens[:0]
	for _, token := range r.tokenRepo.tokens {
		if token.UserID == userID && token.Type == model.TokenTypeEmailChange && token.UsedAt == nil {
			continue
		}
		filtered = append(filtered, token)
	}
	filtered = append(filtered, &model.Token{
		ID:        fmt.Sprintf("email-change-token-%d", len(filtered)+1),
		UserID:    userID,
		SessionID: &sessionID,
		Type:      model.TokenTypeEmailChange,
		TokenHash: tokenHash,
		ExpiresAt: expiresAt,
		CreatedAt: now,
	})
	r.tokenRepo.tokens = filtered
	r.tokenRepo.createdHash = tokenHash

	oldEmail := user.PrimaryEmail
	user.PendingEmail = &newEmail
	r.requestedEmailChangeUserID = userID
	r.requestedEmailChangeSessionID = sessionID
	r.requestedEmailChangeEmail = newEmail
	r.requestedEmailChangeHash = tokenHash

	displayName := "User"
	if r.profileRepo != nil {
		if profile, ok := r.profileRepo.profiles[userID]; ok && profile.Name != "" {
			displayName = profile.Name
		}
	}

	return &repository.EmailChangeRequest{OldEmail: oldEmail, DisplayName: displayName}, nil
}

func (r *fakeAuthRepo) CompleteEmailChange(_ context.Context, userID, sessionID, tokenHash string, now timestamp.Time) (*model.User, error) {
	if r.completeEmailChangeErr != nil {
		return nil, r.completeEmailChangeErr
	}

	if r.tokenRepo == nil || r.userRepo == nil || r.userEmailRepo == nil {
		return nil, repository.ErrTokenNotFound
	}

	var token *model.Token
	for _, candidate := range r.tokenRepo.tokens {
		if candidate.TokenHash == tokenHash &&
			candidate.Type == model.TokenTypeEmailChange &&
			candidate.UserID == userID &&
			candidate.SessionID != nil &&
			*candidate.SessionID == sessionID &&
			candidate.UsedAt == nil &&
			candidate.ExpiresAt.After(now.Time) {
			token = candidate

			break
		}
	}
	if token == nil {
		for _, candidate := range r.tokenRepo.tokens {
			if candidate.TokenHash == tokenHash &&
				candidate.Type == model.TokenTypeEmailChange &&
				candidate.UserID == userID &&
				candidate.SessionID != nil &&
				*candidate.SessionID != sessionID &&
				candidate.UsedAt == nil &&
				candidate.ExpiresAt.After(now.Time) {
				return nil, repository.ErrEmailChangeSessionMismatch
			}
		}

		return nil, repository.ErrTokenNotFound
	}

	user, ok := r.userRepo.users[token.UserID]
	if !ok {
		return nil, repository.ErrUserNotFound
	}
	if user.PendingEmail == nil || *user.PendingEmail == "" {
		return nil, repository.ErrPendingEmailMissing
	}

	pendingEmail := *user.PendingEmail
	existing, ok := r.userEmailRepo.emails[pendingEmail]
	if ok && existing.UserID != user.ID {
		return nil, repository.ErrDuplicateUserEmail
	}

	token.UsedAt = &now
	if !ok {
		if err := r.userEmailRepo.add(&model.UserEmail{
			ID:        fmt.Sprintf("user-email-%d", len(r.userEmailRepo.emails)+1),
			UserID:    user.ID,
			Email:     pendingEmail,
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			return nil, err
		}
	}

	user.PrimaryEmail = pendingEmail
	user.PendingEmail = nil

	return cloneUser(user), nil
}

func (r *fakeAuthRepo) MarkOAuthIdentityUsed(_ context.Context, identityID, userID, verifiedProviderEmail string, now timestamp.Time) (bool, error) {
	if r.markOAuthIdentityUsedErr != nil {
		return false, r.markOAuthIdentityUsedErr
	}
	if r.identityRepo == nil {
		return false, repository.ErrAuthIdentityNotFound
	}

	identity, ok := r.identityRepo.identities[identityID]
	if !ok || identity.UserID != userID {
		return false, repository.ErrAuthIdentityNotFound
	}

	useProviderEmail := verifiedProviderEmail != ""
	if useProviderEmail && r.userEmailRepo != nil {
		if existing, ok := r.userEmailRepo.emails[verifiedProviderEmail]; ok && existing.UserID != userID {
			useProviderEmail = false
		} else if !ok {
			if err := r.userEmailRepo.add(&model.UserEmail{
				ID:        fmt.Sprintf("oauth-email-%d", len(r.userEmailRepo.emails)+1),
				UserID:    userID,
				Email:     verifiedProviderEmail,
				CreatedAt: now,
				UpdatedAt: now,
			}); err != nil {
				return false, err
			}
		}
	}

	if useProviderEmail {
		identity.ProviderEmail = verifiedProviderEmail
	}
	identity.UpdatedAt = now
	identity.LastUsedAt = &now
	r.identityRepo.markedID = identityID
	r.oauthIdentityUsedID = identityID
	r.oauthIdentityUsedEmail = verifiedProviderEmail
	r.oauthIdentityUsedEmailOK = useProviderEmail

	return useProviderEmail, nil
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

func (r *fakeAuthRepo) ConsumeTokenAndCreateAuthGrant(_ context.Context, _ string, _ model.TokenType, grant *model.AuthGrant, _ timestamp.Time) error {
	if r.consumeGrantErr != nil {
		return r.consumeGrantErr
	}

	grant.UserID = serviceTestUserID
	r.grant = cloneAuthGrant(grant)

	return nil
}

func (r *fakeAuthRepo) UpdatePasswordAndRevokeOtherSessions(
	_ context.Context,
	userID, currentSessionID, expectedPasswordHash, newPasswordHash string,
	_ timestamp.Time,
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

func (r *fakeAuthRepo) SetPasswordIfUnsetAndInvalidateRecovery(ctx context.Context, userID, passwordHash string, _ timestamp.Time) (*model.User, error) {
	return r.userRepo.SetPasswordIfUnset(ctx, userID, passwordHash)
}

func (r *fakeAuthRepo) RemovePasswordIfSetAndInvalidateRecovery(ctx context.Context, userID string, _ timestamp.Time) (*model.User, error) {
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

type fakeLoginAttemptRepo struct {
	attempts         map[string]*model.LoginAttempt
	sessionRepo      *fakeSessionRepo
	replaceErr       error
	byIDErr          error
	approveErr       error
	completeErr      error
	approvedHash     string
	approvedPurpose  model.LoginAttemptPurpose
	completedID      string
	completedSecret  string
	completedPurpose model.LoginAttemptPurpose
}

func newFakeLoginAttemptRepo() *fakeLoginAttemptRepo {
	return &fakeLoginAttemptRepo{attempts: map[string]*model.LoginAttempt{}}
}

func (r *fakeLoginAttemptRepo) Replace(_ context.Context, attempt *model.LoginAttempt) error {
	if r.replaceErr != nil {
		return r.replaceErr
	}

	if attempt.ID == "" {
		attempt.ID = fmt.Sprintf("login-attempt-%d", len(r.attempts)+1)
	}

	for id, existing := range r.attempts {
		if existing.Email == attempt.Email && existing.Purpose == attempt.Purpose {
			delete(r.attempts, id)

			break
		}
	}

	r.attempts[attempt.ID] = cloneLoginAttempt(attempt)

	return nil
}

func (r *fakeLoginAttemptRepo) ByIDAndSecretHash(_ context.Context, id, secretHash string) (*model.LoginAttempt, error) {
	if r.byIDErr != nil {
		return nil, r.byIDErr
	}

	attempt, ok := r.attempts[id]
	if !ok || attempt.SecretHash != secretHash {
		return nil, repository.ErrLoginAttemptNotFound
	}

	return cloneLoginAttempt(attempt), nil
}

func (r *fakeLoginAttemptRepo) ApproveByMagicTokenHash(_ context.Context, magicTokenHash string, purpose model.LoginAttemptPurpose, approvedAt timestamp.Time) (*model.LoginAttempt, error) {
	r.approvedHash = magicTokenHash
	r.approvedPurpose = purpose
	if r.approveErr != nil {
		return nil, r.approveErr
	}

	for _, attempt := range r.attempts {
		if attempt.MagicTokenHash == magicTokenHash && attempt.Purpose == purpose && attempt.Status == model.LoginAttemptStatusPending && attempt.ExpiresAt.After(approvedAt.Time) {
			attempt.Status = model.LoginAttemptStatusApproved
			attempt.ApprovedAt = &approvedAt

			return cloneLoginAttempt(attempt), nil
		}
	}

	return nil, repository.ErrLoginAttemptNotFound
}

func (r *fakeLoginAttemptRepo) Complete(_ context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, completedAt timestamp.Time) (*model.LoginAttempt, error) {
	r.completedID = id
	r.completedSecret = secretHash
	r.completedPurpose = purpose
	if r.completeErr != nil {
		return nil, r.completeErr
	}

	attempt, ok := r.attempts[id]
	if !ok || attempt.SecretHash != secretHash || attempt.Purpose != purpose || attempt.Status != model.LoginAttemptStatusApproved || !attempt.ExpiresAt.After(completedAt.Time) {
		return nil, repository.ErrLoginAttemptNotFound
	}

	attempt.Status = model.LoginAttemptStatusCompleted
	attempt.CompletedAt = &completedAt

	return cloneLoginAttempt(attempt), nil
}

func (r *fakeLoginAttemptRepo) CompleteForSessionAndRefreshRecentAuth(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, userID, sessionID string, completedAt timestamp.Time) (*model.LoginAttempt, error) {
	r.completedID = id
	r.completedSecret = secretHash
	r.completedPurpose = purpose
	if r.completeErr != nil {
		return nil, r.completeErr
	}

	attempt, ok := r.attempts[id]
	if !ok ||
		attempt.SecretHash != secretHash ||
		attempt.Purpose != purpose ||
		attempt.UserID == nil ||
		*attempt.UserID != userID ||
		attempt.SessionID == nil ||
		*attempt.SessionID != sessionID ||
		attempt.Status != model.LoginAttemptStatusApproved ||
		!attempt.ExpiresAt.After(completedAt.Time) {
		return nil, repository.ErrLoginAttemptNotFound
	}

	if r.sessionRepo != nil {
		if err := r.sessionRepo.UpdateRecentAuthVerifiedAt(ctx, sessionID, userID, completedAt); err != nil {
			return nil, repository.ErrLoginAttemptNotFound
		}
	}

	attempt.Status = model.LoginAttemptStatusCompleted
	attempt.CompletedAt = &completedAt

	return cloneLoginAttempt(attempt), nil
}

type fakeEmailService struct {
	forgotPasswordEmails      []emailTokenCall
	magicLinkEmails           []emailTokenCall
	recentAuthMagicLinkEmails []emailTokenCall
	welcomeEmails             []emailNameCall
	emailVerifications        []emailVerificationCall
	emailNotifications        []emailChangeNotificationCall
	oauthConnected            []oauthNotificationCall
	oauthDisconnected         []oauthNotificationCall
	accountDeleted            []emailNameCall
	err                       error
	notificationErr           error
}

type emailTokenCall struct {
	email string
	token string
}

type emailNameCall struct {
	email string
	name  string
}

type emailVerificationCall struct {
	newEmail string
	token    string
	userName string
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

func (s *fakeEmailService) SendForgotPasswordEmail(_ context.Context, email, token string) error {
	s.forgotPasswordEmails = append(s.forgotPasswordEmails, emailTokenCall{email: email, token: token})

	return s.err
}

func (s *fakeEmailService) SendMagicLinkEmail(_ context.Context, email, token string) error {
	s.magicLinkEmails = append(s.magicLinkEmails, emailTokenCall{email: email, token: token})

	return s.err
}

func (s *fakeEmailService) SendRecentAuthMagicLinkEmail(_ context.Context, email, token string) error {
	s.recentAuthMagicLinkEmails = append(s.recentAuthMagicLinkEmails, emailTokenCall{email: email, token: token})

	return s.err
}

func (s *fakeEmailService) SendWelcomeEmail(_ context.Context, email, name string) error {
	s.welcomeEmails = append(s.welcomeEmails, emailNameCall{email: email, name: name})

	return s.notificationErr
}

func (s *fakeEmailService) SendEmailChangeVerification(_ context.Context, newEmail, token, userName string) error {
	s.emailVerifications = append(s.emailVerifications, emailVerificationCall{newEmail: newEmail, token: token, userName: userName})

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
	sub    *model.Subscription
	err    error
	userID string
}

func (r *fakeSubscriptionReader) Subscription(_ context.Context, userID string) (*model.Subscription, error) {
	r.userID = userID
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
	err                     error
	updateErr               error
	recordApplied           bool
	recordErr               error
	reconcileApplied        bool
	reconcileErr            error
	applyApplied            bool
	applyErr                error
	updated                 *model.Subscription
	lastByIDUserID          string
	lastByIDSubscriptionID  string
	lastProvider            model.SubscriptionProvider
	lastProviderSubID       string
	lastProviderCustomerID  string
	lastEvent               model.ProviderEvent
	lastEventSubscriptionID string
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

func (r *fakeSubscriptionRepo) Update(_ context.Context, sub *model.Subscription) error {
	if r.updateErr != nil {
		return r.updateErr
	}

	r.updated = cloneSubscription(sub)

	return nil
}

func (r *fakeSubscriptionRepo) RecordProviderEvent(_ context.Context, event model.ProviderEvent, subscriptionID string) (bool, error) {
	r.lastEvent = event
	r.lastEventSubscriptionID = subscriptionID

	return r.recordApplied, r.recordErr
}

func (r *fakeSubscriptionRepo) ReconcileProviderIdentifiers(
	_ context.Context,
	event model.ProviderEvent,
	subscriptionID, providerCustomerID, providerSubscriptionID string,
) (bool, error) {
	r.lastEvent = event
	r.lastEventSubscriptionID = subscriptionID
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

type fakeGoalRepo struct {
	goals                 map[string]*model.Goal
	count                 int
	err                   error
	countErr              error
	createErr             error
	updateErr             error
	deleteErr             error
	completeErr           error
	uncompleteErr         error
	lastUserID            string
	lastGoalID            string
	lastSort              string
	lastLimit             int
	lastOffset            int
	lastCreated           *model.Goal
	lastEntryCount        int
	lastUpdated           *model.Goal
	lastDeletedUserID     string
	lastDeletedGoalID     string
	lastCompletedUserID   string
	lastCompletedGoalID   string
	lastCompletedStep     int
	lastCompletedTotal    int
	lastUncompletedUserID string
	lastUncompletedGoalID string
	lastUncompletedStep   int
}

func newFakeGoalRepo() *fakeGoalRepo {
	return &fakeGoalRepo{goals: map[string]*model.Goal{}}
}

func (r *fakeGoalRepo) Create(_ context.Context, goal *model.Goal) error {
	if r.createErr != nil {
		return r.createErr
	}

	r.goals[goal.ID] = cloneGoal(goal)

	return nil
}

func (r *fakeGoalRepo) CreateWithEntries(_ context.Context, goal *model.Goal, entryCount int) error {
	r.lastCreated = cloneGoal(goal)
	r.lastEntryCount = entryCount
	if r.createErr != nil {
		return r.createErr
	}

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

func (r *fakeGoalRepo) CountUserGoals(_ context.Context, userID string) (int, error) {
	r.lastUserID = userID
	if r.countErr != nil {
		return 0, r.countErr
	}

	return r.count, nil
}

func (r *fakeGoalRepo) Update(_ context.Context, goal *model.Goal) (*model.Goal, error) {
	r.lastUpdated = cloneGoal(goal)
	if r.updateErr != nil {
		return nil, r.updateErr
	}

	r.goals[goal.ID] = cloneGoal(goal)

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

func (r *fakeFileRepo) ReplaceAvatar(_ context.Context, file *model.File) error {
	r.replaced = cloneFile(file)
	if r.replaceErr != nil {
		return r.replaceErr
	}

	r.files[file.ID] = cloneFile(file)

	return nil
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
		ID:           id,
		PrimaryEmail: email,
		CreatedAt:    timestamp.From(time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)),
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

func cloneUserEmail(email *model.UserEmail) *model.UserEmail {
	if email == nil {
		return nil
	}

	cloned := *email

	return &cloned
}

func cloneSession(session *model.Session) *model.Session {
	if session == nil {
		return nil
	}

	cloned := *session

	return &cloned
}

func cloneToken(token *model.Token) *model.Token {
	if token == nil {
		return nil
	}

	cloned := *token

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

func cloneLoginAttempt(attempt *model.LoginAttempt) *model.LoginAttempt {
	if attempt == nil {
		return nil
	}

	cloned := *attempt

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
	cloned.Files = make([]*model.File, 0, len(data.Files))
	for _, file := range data.Files {
		cloned.Files = append(cloned.Files, cloneFile(file))
	}

	return &cloned
}
