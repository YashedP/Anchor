package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrInvalidCredentials         = errors.New("invalid email or password")
	ErrEmailAlreadyExists         = errors.New("email already exists")
	ErrEmailAlreadySet            = errors.New("email already set")
	ErrEmailNotVerified           = errors.New("email not verified")
	ErrInvalidEmail               = errors.New("invalid email address")
	ErrLoginAttemptMissing        = errors.New("login attempt not found")
	ErrPasswordlessAccount        = errors.New("account uses passwordless login")
	ErrInvalidToken               = errors.New("invalid token type")
	ErrInvalidVerifyToken         = errors.New("invalid or expired verification link")
	ErrInvalidMagicLink           = errors.New("invalid or expired magic link")
	ErrEmailChangeSessionRequired = errors.New("email change requires original browser session")
	ErrPendingEmailMissing        = errors.New("no pending email change found")
	ErrPasswordAlreadySet         = errors.New("password already set")
	ErrAlreadyPasswordless        = errors.New("account is already passwordless")

	ErrOAuthIdentityNotLinked            = errors.New("oauth identity not linked")
	ErrOAuthIdentityAlreadyLinked        = errors.New("oauth identity already linked")
	ErrOAuthProviderAlreadyConnected     = errors.New("oauth provider already connected")
	ErrRecentAuthRequired                = errors.New("recent auth required")
	ErrUnsupportedOAuthProvider          = errors.New("unsupported oauth provider")
	ErrEmailAlreadyLinked                = errors.New("email already linked")
	ErrForgotPasswordUserNotFound        = errors.New("forgot password user not found")
	ErrForgotPasswordPasswordlessAccount = errors.New("forgot password account is passwordless")
	ErrForgotPasswordDelivery            = errors.New("forgot password email delivery failed")
)

const (
	sessionTokenBytes             = 32
	authLinkTokenLength           = sessionTokenBytes * 2
	passwordResetGrantExpiry      = 10 * time.Minute
	recentAuthWindow              = 15 * time.Minute
	sessionLastSeenUpdateInterval = time.Hour
)

const dummyPasswordHash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy" //nolint:gosec // Public fixed hash equalizes nonexistent-account password checks.

type MagicLinkStart struct {
	LoginAttemptID     string
	LoginAttemptSecret string
	ExpiresAt          timestamp.Time
}

type LoginAttemptCompletion struct {
	Purpose model.LoginAttemptPurpose
	UserID  string
}

type PasswordResetStart struct {
	GrantSecret string
	ExpiresAt   timestamp.Time
}

type SessionRequestInfo struct {
	UserAgent string
	IPAddress string
}

type SessionStart struct {
	Token   string
	Session *model.Session
}

type PasswordResetCompletion struct {
	UserID       string
	SessionStart *SessionStart
}

type OAuthIdentityInput struct {
	Provider              model.OAuthProvider
	ProviderSubject       string
	ProviderEmail         string
	ProviderEmailVerified bool
}

type AuthService struct {
	authRepository         repository.AuthRepository
	userRepository         repository.UserRepository
	userEmailRepository    repository.UserEmailRepository
	authIdentityRepository repository.AuthIdentityRepository
	profileRepository      repository.ProfileRepository
	tokenRepository        repository.TokenRepository
	sessionRepository      repository.SessionRepository
	loginAttemptRepository repository.LoginAttemptRepository
	emailService           authEmailService
	sessionExpiry          time.Duration
	emailTokenExpiry       time.Duration
}

type authEmailService interface {
	SendForgotPasswordEmail(ctx context.Context, email, token string) error
	SendMagicLinkEmail(ctx context.Context, email, token string) error
	SendRecentAuthMagicLinkEmail(ctx context.Context, email, token string) error
	SendWelcomeEmail(ctx context.Context, email, name string) error
	SendEmailChangeVerification(ctx context.Context, newEmail, token, userName string) error
	SendEmailChangeNotification(ctx context.Context, oldEmail, newEmail, userName string) error
	SendOAuthIdentityConnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error
	SendOAuthIdentityDisconnectedEmail(ctx context.Context, email, provider, providerEmail, userName string) error
}

var _ authEmailService = email.EmailService(nil)

func NewAuthService(
	authRepository repository.AuthRepository,
	userRepository repository.UserRepository,
	userEmailRepository repository.UserEmailRepository,
	authIdentityRepository repository.AuthIdentityRepository,
	profileRepository repository.ProfileRepository,
	tokenRepository repository.TokenRepository,
	sessionRepository repository.SessionRepository,
	loginAttemptRepository repository.LoginAttemptRepository,
	emailService authEmailService,
	sessionExpiry time.Duration,
	emailTokenExpiry time.Duration,
) *AuthService {
	return &AuthService{
		authRepository:         authRepository,
		userRepository:         userRepository,
		userEmailRepository:    userEmailRepository,
		authIdentityRepository: authIdentityRepository,
		profileRepository:      profileRepository,
		tokenRepository:        tokenRepository,
		sessionRepository:      sessionRepository,
		loginAttemptRepository: loginAttemptRepository,
		emailService:           emailService,
		sessionExpiry:          sessionExpiry,
		emailTokenExpiry:       emailTokenExpiry,
	}
}

func (s *AuthService) Login(ctx context.Context, email, password string) (*model.User, error) {
	email = strings.TrimSpace(strings.ToLower(email))

	user, err := s.userRepository.ByLoginEmail(ctx, email)

	passwordHash := dummyPasswordHash
	if err == nil && user.HasPasswordConfigured() {
		passwordHash = *user.PasswordHash
	}

	passwordErr := s.ComparePassword(password, passwordHash)

	if err != nil {
		if errors.Is(err, repository.ErrUserNotFound) {
			return nil, fmt.Errorf("invalid credentials: %w", ErrInvalidCredentials)
		}

		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return nil, ErrPasswordlessAccount
	}

	if passwordErr != nil {
		return nil, fmt.Errorf("invalid credentials: %w", ErrInvalidCredentials)
	}

	return user, nil
}

func (s *AuthService) ConfirmRecentAuthPassword(ctx context.Context, userID, sessionID, password string) error {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return fmt.Errorf("load recent auth password user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return ErrPasswordlessAccount
	}

	if err := s.ComparePassword(password, *user.PasswordHash); err != nil {
		return fmt.Errorf("invalid recent auth password: %w", ErrInvalidCredentials)
	}

	return s.refreshRecentAuth(ctx, userID, sessionID)
}

func (s *AuthService) HashPassword(password string) (string, error) {
	hashedBytes, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}

	return string(hashedBytes), nil
}

func (s *AuthService) ComparePassword(password, hash string) error {
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return fmt.Errorf("compare password hash: %w", err)
	}

	return nil
}

func (s *AuthService) GenerateToken() (string, error) {
	bytes := make([]byte, sessionTokenBytes)

	_, err := rand.Read(bytes)
	if err != nil {
		return "", fmt.Errorf("generate token bytes: %w", err)
	}

	return hex.EncodeToString(bytes), nil
}

func IsAuthLinkTokenFormat(token string) bool {
	if len(token) != authLinkTokenLength {
		return false
	}

	for _, char := range token {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}

	return true
}

func (s *AuthService) CreateSession(ctx context.Context, userID string, info SessionRequestInfo) (*SessionStart, error) {
	start, err := s.newSession(userID, info)
	if err != nil {
		return nil, err
	}

	if err := s.sessionRepository.Create(ctx, start.Session); err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}

	return start, nil
}

//nolint:funcorder // Kept beside CreateSession because both construct the same session state.
func (s *AuthService) newSession(userID string, info SessionRequestInfo) (*SessionStart, error) {
	token, err := generateSessionToken()
	if err != nil {
		return nil, err
	}

	now := timestamp.Now()

	session := &model.Session{
		ID:                   uuid.New().String(),
		UserID:               userID,
		TokenHash:            hashOpaqueToken(token),
		UserAgent:            info.UserAgent,
		IPAddress:            info.IPAddress,
		ExpiresAt:            now.Add(s.sessionExpiry),
		CreatedAt:            now,
		LastSeenAt:           now,
		RecentAuthVerifiedAt: now,
	}

	return &SessionStart{Token: token, Session: session}, nil
}

func (s *AuthService) VerifySession(ctx context.Context, token string) (*model.Session, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != sessionTokenBytes {
		return nil, repository.ErrSessionNotFound
	}

	session, err := s.sessionRepository.ByTokenHash(ctx, hashOpaqueToken(token))
	if err != nil {
		return nil, fmt.Errorf("get session by token hash: %w", err)
	}

	now := timestamp.Now()
	if !session.IsActive(now.Time) {
		return nil, repository.ErrSessionNotFound
	}

	staleBefore := now.Add(-sessionLastSeenUpdateInterval)
	if session.LastSeenAt.Before(staleBefore.Time) {
		updated, err := s.sessionRepository.UpdateLastSeenIfStale(ctx, session.ID, now, staleBefore)
		if err != nil {
			slog.WarnContext(ctx, "failed to update session last seen", "error", err, "session_id", session.ID)
		} else if updated {
			session.LastSeenAt = now
		}
	}

	return session, nil
}

func (s *AuthService) ListUserSessions(ctx context.Context, userID string) ([]*model.Session, error) {
	sessions, err := s.sessionRepository.ListActiveByUser(ctx, userID, timestamp.Now())
	if err != nil {
		return nil, fmt.Errorf("list user sessions: %w", err)
	}

	return sessions, nil
}

func (s *AuthService) DeleteUserSession(ctx context.Context, userID, sessionID string) error {
	if err := s.sessionRepository.DeleteByIDAndUser(ctx, sessionID, userID); err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return repository.ErrSessionNotFound
		}

		return fmt.Errorf("delete user session: %w", err)
	}

	return nil
}

func generateSessionToken() (string, error) {
	bytes := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate session token bytes: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(bytes), nil
}

func hashOpaqueToken(token string) string {
	hash := sha256.Sum256([]byte(token))

	return hex.EncodeToString(hash[:])
}

func hashLoginSecret(secret string) string {
	return hashOpaqueToken(secret)
}

func hashMagicToken(token string) string {
	return hashOpaqueToken(token)
}

func (s *AuthService) RequestEmailChange(ctx context.Context, userID, sessionID, newEmail string) error {
	verificationToken, err := s.GenerateToken()
	if err != nil {
		return fmt.Errorf("generate email change token: %w", err)
	}

	now := timestamp.Now()

	request, err := s.authRepository.RequestEmailChange(
		ctx,
		userID,
		sessionID,
		newEmail,
		hashOpaqueToken(verificationToken),
		now.Add(s.emailTokenExpiry),
		now,
	)
	switch {
	case err == nil:
		// Continue to side effects after the DB state commits.
	case errors.Is(err, repository.ErrEmailAlreadySet):
		return ErrEmailAlreadySet
	case errors.Is(err, repository.ErrDuplicateUserEmail),
		errors.Is(err, repository.ErrDuplicateEmail):
		return fmt.Errorf("email already in use: %w", ErrEmailAlreadyExists)
	default:
		return fmt.Errorf("request email change: %w", err)
	}

	err = s.emailService.SendEmailChangeVerification(ctx, newEmail, verificationToken, request.DisplayName)
	if err != nil {
		return fmt.Errorf("failed to send verification email: %w", err)
	}

	err = s.emailService.SendEmailChangeNotification(ctx, request.OldEmail, newEmail, request.DisplayName)
	if err != nil {
		// Log error but don't fail the request
		slog.WarnContext(ctx, "failed to send email change notification", "error", err, "user_id", userID)
	}

	return nil
}

// VerifyEmailChange completes the email change after verification
func (s *AuthService) VerifyEmailChange(ctx context.Context, userID, sessionID, token string) (*model.User, error) {
	user, err := s.authRepository.CompleteEmailChange(ctx, userID, sessionID, hashOpaqueToken(token), timestamp.Now())
	switch {
	case err == nil:
		return user, nil
	case errors.Is(err, repository.ErrEmailChangeSessionMismatch):
		return nil, ErrEmailChangeSessionRequired
	case errors.Is(err, repository.ErrTokenNotFound):
		return nil, ErrInvalidVerifyToken
	case errors.Is(err, repository.ErrPendingEmailMissing):
		return nil, ErrPendingEmailMissing
	case errors.Is(err, repository.ErrDuplicateUserEmail),
		errors.Is(err, repository.ErrDuplicateEmail):
		return nil, fmt.Errorf("email already in use: %w", ErrEmailAlreadyExists)
	default:
		return nil, fmt.Errorf("complete email change: %w", err)
	}
}

func (s *AuthService) SetPassword(ctx context.Context, userID, newPassword string) error {
	hashedPassword, err := s.HashPassword(newPassword)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}

	if _, err := s.authRepository.SetPasswordIfUnsetAndInvalidateRecovery(ctx, userID, hashedPassword, timestamp.Now()); err != nil {
		if errors.Is(err, repository.ErrPasswordAlreadySet) {
			return ErrPasswordAlreadySet
		}

		return fmt.Errorf("failed to set password: %w", err)
	}

	slog.InfoContext(ctx, "password set for passwordless account", "user_id", userID)

	return nil
}

func (s *AuthService) RemovePassword(ctx context.Context, userID string) (*model.User, error) {
	user, err := s.authRepository.RemovePasswordIfSetAndInvalidateRecovery(ctx, userID, timestamp.Now())
	if err != nil {
		if errors.Is(err, repository.ErrPasswordNotSet) {
			return nil, ErrAlreadyPasswordless
		}

		return nil, fmt.Errorf("failed to remove password: %w", err)
	}

	slog.InfoContext(ctx, "password removed, account is now passwordless", "user_id", userID)

	return user, nil
}

// SendMagicLink creates a browser-bound attempt without provisioning an
// account. Unknown emails become users only after the link is verified.
func (s *AuthService) SendMagicLink(ctx context.Context, email string) (*MagicLinkStart, error) {
	var userID *string

	user, err := s.userRepository.ByLoginEmail(ctx, email)
	switch {
	case err == nil:
		userID = &user.ID
	case errors.Is(err, repository.ErrUserNotFound):
		// Leave userID nil. The verified callback provisions a new account if
		// the email is still unclaimed when the user opens the link.
	default:
		return nil, fmt.Errorf("lookup magic link email owner: %w", err)
	}

	magicToken, err := s.GenerateToken()
	if err != nil {
		return nil, fmt.Errorf("failed to generate token: %w", err)
	}

	expiresAt := timestamp.Now().Add(s.emailTokenExpiry)

	loginAttemptSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("failed to generate login attempt secret: %w", err)
	}

	loginAttempt := &model.LoginAttempt{
		UserID:         userID,
		Email:          email,
		Purpose:        model.LoginAttemptPurposeSignIn,
		SecretHash:     hashLoginSecret(loginAttemptSecret),
		MagicTokenHash: hashMagicToken(magicToken),
		Status:         model.LoginAttemptStatusPending,
		ExpiresAt:      expiresAt,
	}
	if err := s.loginAttemptRepository.Replace(ctx, loginAttempt); err != nil {
		return nil, fmt.Errorf("replace login attempt: %w", err)
	}

	if err := s.emailService.SendMagicLinkEmail(ctx, email, magicToken); err != nil {
		slog.ErrorContext(ctx, "failed to send magic link email", "error", err, "email", email)

		return nil, fmt.Errorf("failed to send email: %w", err)
	}

	slog.InfoContext(ctx, "magic link sent", "email", email, "login_attempt_id", loginAttempt.ID)

	return &MagicLinkStart{
		LoginAttemptID:     loginAttempt.ID,
		LoginAttemptSecret: loginAttemptSecret,
		ExpiresAt:          expiresAt,
	}, nil
}

func (s *AuthService) SendRecentAuthMagicLink(ctx context.Context, userID, sessionID string) (*MagicLinkStart, error) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load recent auth magic link user: %w", err)
	}

	magicToken, err := s.GenerateToken()
	if err != nil {
		return nil, fmt.Errorf("generate recent auth magic link token: %w", err)
	}

	expiresAt := timestamp.Now().Add(s.emailTokenExpiry)

	loginAttemptSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate recent auth login attempt secret: %w", err)
	}

	loginAttempt := &model.LoginAttempt{
		UserID:         &user.ID,
		SessionID:      &sessionID,
		Email:          user.PrimaryEmail,
		Purpose:        model.LoginAttemptPurposeRecentAuth,
		SecretHash:     hashLoginSecret(loginAttemptSecret),
		MagicTokenHash: hashMagicToken(magicToken),
		Status:         model.LoginAttemptStatusPending,
		ExpiresAt:      expiresAt,
	}
	if err := s.loginAttemptRepository.Replace(ctx, loginAttempt); err != nil {
		return nil, fmt.Errorf("replace recent auth login attempt: %w", err)
	}

	if err := s.emailService.SendRecentAuthMagicLinkEmail(ctx, user.PrimaryEmail, magicToken); err != nil {
		return nil, fmt.Errorf("send recent auth magic link email: %w", err)
	}

	slog.InfoContext(ctx, "recent auth magic link sent", "user_id", user.ID, "login_attempt_id", loginAttempt.ID)

	return &MagicLinkStart{
		LoginAttemptID:     loginAttempt.ID,
		LoginAttemptSecret: loginAttemptSecret,
		ExpiresAt:          expiresAt,
	}, nil
}

// SendForgotPasswordLink sends a purpose-bound password recovery link.
func (s *AuthService) SendForgotPasswordLink(ctx context.Context, email string) error {
	user, err := s.userRepository.ByLoginEmail(ctx, email)
	// Spend the same password-hash cost for every syntactically valid request.
	_ = s.ComparePassword("forgot-password-probe", dummyPasswordHash)

	if err != nil {
		if errors.Is(err, repository.ErrUserNotFound) {
			return fmt.Errorf("forgot password user not found: %w", ErrForgotPasswordUserNotFound)
		}

		return fmt.Errorf("failed to get forgot password user: %w", err)
	}

	// Only works if user has a password
	if !user.HasPasswordConfigured() {
		return fmt.Errorf("forgot password passwordless account: %w", ErrForgotPasswordPasswordlessAccount)
	}

	resetToken, err := s.GenerateToken()
	if err != nil {
		return fmt.Errorf("failed to generate token: %w", err)
	}

	// Save token to database
	token := &model.Token{
		UserID:    user.ID,
		Type:      model.TokenTypeForgotPassword,
		TokenHash: hashOpaqueToken(resetToken),
		ExpiresAt: timestamp.Now().Add(s.emailTokenExpiry),
	}

	if err := s.tokenRepository.ReplaceByUserAndType(ctx, token); err != nil {
		return fmt.Errorf("replace forgot password token: %w", err)
	}

	// Send forgot password email (different template)
	err = s.emailService.SendForgotPasswordEmail(ctx, email, resetToken)
	if err != nil {
		slog.ErrorContext(ctx, "failed to send forgot password email", "error", err)

		return fmt.Errorf("%w: %w", ErrForgotPasswordDelivery, err)
	}

	slog.InfoContext(ctx, "forgot password link sent", "email", email)

	return nil
}

// VerifyMagicLink verifies the magic link and provisions a new account only
// after mailbox ownership has been proven.
func (s *AuthService) VerifyMagicLink(ctx context.Context, token string) (*model.User, error) {
	now := timestamp.Now()
	userID := uuid.New().String()
	// These are candidate rows. The auth repository uses them only when the
	// approved magic-link attempt still belongs to a new, unclaimed email.
	user := &model.User{
		ID:        userID,
		CreatedAt: now,
	}
	primaryEmail := newUserEmail(userID, "", now)
	profile := &model.Profile{
		ID:        uuid.New().String(),
		UserID:    userID,
		Name:      "",
		CreatedAt: now,
		UpdatedAt: now,
	}
	subscription := newFreeSubscription(userID, now)

	approvedUserID, err := s.authRepository.ApproveMagicLinkAndProvisionAccount(
		ctx,
		hashMagicToken(token),
		user,
		primaryEmail,
		profile,
		subscription,
		now,
	)
	if errors.Is(err, repository.ErrDuplicateEmail) || errors.Is(err, repository.ErrDuplicateUserEmail) {
		// A concurrent request may have claimed the same email between lookup
		// and insert. Retrying lets the repository rebind to the new owner.
		approvedUserID, err = s.authRepository.ApproveMagicLinkAndProvisionAccount(
			ctx,
			hashMagicToken(token),
			user,
			primaryEmail,
			profile,
			subscription,
			now,
		)
	}

	if err != nil {
		if errors.Is(err, repository.ErrLoginAttemptNotFound) {
			return nil, ErrInvalidMagicLink
		}

		return nil, fmt.Errorf("approve magic link and provision account: %w", err)
	}

	user, err = s.userRepository.ByID(ctx, approvedUserID)
	if err != nil {
		return nil, fmt.Errorf("load verified magic link user: %w", err)
	}

	slog.InfoContext(ctx, "user authenticated via magic link", "user_id", user.ID, "email", user.PrimaryEmail)

	return user, nil
}

func (s *AuthService) CompleteRecentAuthMagicLink(ctx context.Context, token string) error {
	attempt, err := s.loginAttemptRepository.ApproveByMagicTokenHash(
		ctx,
		hashMagicToken(token),
		model.LoginAttemptPurposeRecentAuth,
		timestamp.Now(),
	)
	if err != nil || attempt.UserID == nil {
		return ErrInvalidMagicLink
	}

	slog.InfoContext(ctx, "recent auth magic link approved", "user_id", *attempt.UserID)

	return nil
}

func (s *AuthService) LoginAttemptStatus(ctx context.Context, id, secret string) (model.LoginAttemptStatus, error) {
	if id == "" || secret == "" {
		return "", ErrLoginAttemptMissing
	}

	attempt, err := s.loginAttemptRepository.ByIDAndSecretHash(ctx, id, hashLoginSecret(secret))
	if err != nil {
		if errors.Is(err, repository.ErrLoginAttemptNotFound) {
			return "", ErrLoginAttemptMissing
		}

		return "", fmt.Errorf("get login attempt status: %w", err)
	}

	return attempt.EffectiveStatus(time.Now()), nil
}

func (s *AuthService) CompleteLoginAttempt(ctx context.Context, id, secret, currentUserID, currentSessionID string) (*LoginAttemptCompletion, error) {
	if id == "" || secret == "" {
		return nil, ErrLoginAttemptMissing
	}

	secretHash := hashLoginSecret(secret)

	attempt, err := s.loginAttemptRepository.ByIDAndSecretHash(ctx, id, secretHash)
	if err != nil {
		if errors.Is(err, repository.ErrLoginAttemptNotFound) {
			return nil, ErrLoginAttemptMissing
		}

		return nil, fmt.Errorf("load login attempt for completion: %w", err)
	}

	switch attempt.Purpose {
	case model.LoginAttemptPurposeSignIn:
		// Sign-in attempts turn the approved browser handoff into a session.
		completed, err := s.loginAttemptRepository.Complete(ctx, id, secretHash, model.LoginAttemptPurposeSignIn, timestamp.Now())
		if err != nil {
			if errors.Is(err, repository.ErrLoginAttemptNotFound) {
				return nil, ErrLoginAttemptMissing
			}

			return nil, fmt.Errorf("complete login attempt: %w", err)
		}

		if completed.UserID == nil {
			return nil, ErrLoginAttemptMissing
		}

		return &LoginAttemptCompletion{Purpose: completed.Purpose, UserID: *completed.UserID}, nil
	case model.LoginAttemptPurposeRecentAuth:
		// Recent-auth attempts are completed by an already-authenticated
		// browser; they refresh that session instead of creating a new one.
		if currentUserID == "" || currentSessionID == "" {
			return nil, ErrLoginAttemptMissing
		}

		completed, err := s.loginAttemptRepository.CompleteForSessionAndRefreshRecentAuth(ctx, id, secretHash, model.LoginAttemptPurposeRecentAuth, currentUserID, currentSessionID, timestamp.Now())
		if err != nil {
			if errors.Is(err, repository.ErrLoginAttemptNotFound) {
				return nil, ErrLoginAttemptMissing
			}

			return nil, fmt.Errorf("complete recent auth login attempt: %w", err)
		}

		if completed.UserID == nil {
			return nil, ErrLoginAttemptMissing
		}

		return &LoginAttemptCompletion{Purpose: completed.Purpose, UserID: *completed.UserID}, nil
	default:
		return nil, ErrLoginAttemptMissing
	}
}

// CompleteOnboarding sets onboarding account state and the user's display name atomically.
func (s *AuthService) CompleteOnboarding(ctx context.Context, userID, name string) error {
	primaryEmail, err := s.authRepository.CompleteOnboarding(ctx, userID, name, timestamp.Now())
	if err != nil {
		return fmt.Errorf("complete onboarding: %w", err)
	}

	err = s.emailService.SendWelcomeEmail(ctx, primaryEmail, name)
	if err != nil {
		slog.WarnContext(ctx, "failed to send welcome email", "error", err, "email", primaryEmail)
	}

	slog.InfoContext(ctx, "onboarding completed", "user_id", userID, "name", name)

	return nil
}

func (s *AuthService) AuthenticateOAuth(ctx context.Context, input OAuthIdentityInput) (*model.User, error) {
	if err := validateOAuthIdentityForExistingUse(input); err != nil {
		return nil, err
	}

	now := timestamp.Now()

	identity, err := s.authIdentityRepository.ByProviderSubject(ctx, input.Provider, input.ProviderSubject)
	switch {
	case err == nil:
		if err := s.markOAuthIdentityUsed(ctx, identity, input, now); err != nil {
			return nil, fmt.Errorf("update oauth identity use: %w", err)
		}

		user, err := s.userRepository.ByID(ctx, identity.UserID)
		if err != nil {
			return nil, fmt.Errorf("load oauth identity user: %w", err)
		}

		slog.InfoContext(ctx, "user authenticated via OAuth identity", "user_id", user.ID, "provider", input.Provider)

		return user, nil
	case errors.Is(err, repository.ErrAuthIdentityNotFound):
		// Continue; unknown provider subject may create a new OAuth account.
	default:
		return nil, fmt.Errorf("lookup oauth identity: %w", err)
	}

	if err := validateOAuthIdentityForCreateOrLink(input); err != nil {
		return nil, err
	}

	_, err = s.userRepository.ByLoginEmail(ctx, input.ProviderEmail)
	switch {
	case err == nil:
		return nil, ErrOAuthIdentityNotLinked
	case errors.Is(err, repository.ErrUserNotFound):
		// Continue; no existing account owns this email.
	default:
		return nil, fmt.Errorf("lookup oauth email user: %w", err)
	}

	userID := uuid.New().String()
	user := &model.User{
		ID:           userID,
		PrimaryEmail: input.ProviderEmail,
		CreatedAt:    now,
	}
	primaryEmail := newUserEmail(userID, input.ProviderEmail, now)
	profile := &model.Profile{
		ID:        uuid.New().String(),
		UserID:    userID,
		Name:      "",
		CreatedAt: now,
		UpdatedAt: now,
	}
	subscription := newFreeSubscription(userID, now)
	identity = &model.AuthIdentity{
		ID:              uuid.New().String(),
		UserID:          userID,
		Provider:        input.Provider,
		ProviderSubject: input.ProviderSubject,
		ProviderEmail:   input.ProviderEmail,
		CreatedAt:       now,
		UpdatedAt:       now,
		LastUsedAt:      &now,
	}

	if err := s.authRepository.ProvisionOAuthAccount(ctx, user, primaryEmail, profile, subscription, identity); err != nil {
		switch {
		case errors.Is(err, repository.ErrDuplicateEmail),
			errors.Is(err, repository.ErrDuplicateUserEmail):
			return nil, ErrOAuthIdentityNotLinked
		case errors.Is(err, repository.ErrDuplicateAuthIdentityProviderSubject):
			return nil, ErrOAuthIdentityAlreadyLinked
		case errors.Is(err, repository.ErrDuplicateAuthIdentityUserProvider):
			return nil, ErrOAuthProviderAlreadyConnected
		default:
			return nil, fmt.Errorf("provision oauth account: %w", err)
		}
	}

	slog.InfoContext(ctx, "new OAuth user created", "email", input.ProviderEmail, "user_id", userID, "provider", input.Provider)

	return user, nil
}

func (s *AuthService) ConnectOAuthIdentity(ctx context.Context, userID, sessionID string, input OAuthIdentityInput) error {
	if err := validateOAuthIdentityForCreateOrLink(input); err != nil {
		return err
	}

	if err := s.RequireRecentAuth(ctx, sessionID); err != nil {
		return err
	}

	existingForSubject, err := s.authIdentityRepository.ByProviderSubject(ctx, input.Provider, input.ProviderSubject)
	switch {
	case err == nil && existingForSubject.UserID == userID:
		return ErrOAuthProviderAlreadyConnected
	case err == nil:
		return ErrOAuthIdentityAlreadyLinked
	case errors.Is(err, repository.ErrAuthIdentityNotFound):
		// Continue; this provider subject is available to connect.
	default:
		return fmt.Errorf("lookup oauth identity for connect: %w", err)
	}

	_, err = s.authIdentityRepository.ByUserProvider(ctx, userID, input.Provider)
	switch {
	case err == nil:
		return ErrOAuthProviderAlreadyConnected
	case errors.Is(err, repository.ErrAuthIdentityNotFound):
		// Continue; this user does not already have this provider connected.
	default:
		return fmt.Errorf("lookup user oauth provider: %w", err)
	}

	now := timestamp.Now()

	if err := s.validateOAuthProviderEmailOwnership(ctx, userID, input); err != nil {
		return err
	}

	identity := &model.AuthIdentity{
		ID:              uuid.New().String(),
		UserID:          userID,
		Provider:        input.Provider,
		ProviderSubject: input.ProviderSubject,
		ProviderEmail:   input.ProviderEmail,
		CreatedAt:       now,
		UpdatedAt:       now,
		LastUsedAt:      &now,
	}

	if err := s.authRepository.ConnectOAuthIdentity(ctx, identity, nil); err != nil {
		switch {
		case errors.Is(err, repository.ErrDuplicateAuthIdentityProviderSubject):
			return ErrOAuthIdentityAlreadyLinked
		case errors.Is(err, repository.ErrDuplicateAuthIdentityUserProvider):
			return ErrOAuthProviderAlreadyConnected
		case errors.Is(err, repository.ErrDuplicateUserEmail):
			return ErrEmailAlreadyLinked
		default:
			return fmt.Errorf("create oauth identity: %w", err)
		}
	}

	s.notifyOAuthIdentityConnected(ctx, userID, input.Provider, input.ProviderEmail)
	slog.InfoContext(ctx, "oauth identity connected", "user_id", userID, "provider", input.Provider)

	return nil
}

func (s *AuthService) DisconnectOAuthIdentity(ctx context.Context, userID string, provider model.OAuthProvider) error {
	identity, err := s.authIdentityRepository.ByUserProvider(ctx, userID, provider)
	if err != nil {
		if errors.Is(err, repository.ErrAuthIdentityNotFound) {
			return nil
		}

		return fmt.Errorf("load oauth identity for disconnect: %w", err)
	}

	if err := s.authIdentityRepository.DeleteByUserProvider(ctx, userID, provider); err != nil {
		if errors.Is(err, repository.ErrAuthIdentityNotFound) {
			return nil
		}

		return fmt.Errorf("disconnect oauth identity: %w", err)
	}

	s.notifyOAuthIdentityDisconnected(ctx, userID, provider, identity.ProviderEmail)
	slog.InfoContext(ctx, "oauth identity disconnected", "user_id", userID, "provider", provider)

	return nil
}

func (s *AuthService) StartRecentAuthOAuth(ctx context.Context, userID string, provider model.OAuthProvider) error {
	if _, err := s.authIdentityRepository.ByUserProvider(ctx, userID, provider); err != nil {
		if errors.Is(err, repository.ErrAuthIdentityNotFound) {
			return ErrOAuthIdentityNotLinked
		}

		return fmt.Errorf("load recent auth oauth identity: %w", err)
	}

	return nil
}

func (s *AuthService) CompleteRecentAuthOAuth(ctx context.Context, userID, sessionID string, input OAuthIdentityInput) error {
	if err := validateOAuthIdentityForExistingUse(input); err != nil {
		return err
	}

	identity, err := s.authIdentityRepository.ByProviderSubject(ctx, input.Provider, input.ProviderSubject)
	switch {
	case err == nil && identity.UserID != userID:
		return ErrOAuthIdentityNotLinked
	case errors.Is(err, repository.ErrAuthIdentityNotFound):
		return ErrOAuthIdentityNotLinked
	case err != nil:
		return fmt.Errorf("load recent auth oauth identity by subject: %w", err)
	}

	now := timestamp.Now()
	if err := s.markOAuthIdentityUsed(ctx, identity, input, now); err != nil {
		return fmt.Errorf("mark recent auth oauth identity used: %w", err)
	}

	if err := s.refreshRecentAuth(ctx, userID, sessionID); err != nil {
		return fmt.Errorf("refresh recent auth after oauth: %w", err)
	}

	slog.InfoContext(ctx, "recent auth confirmed via oauth", "user_id", userID, "provider", input.Provider)

	return nil
}

func (s *AuthService) SignInMethods(ctx context.Context, userID string) (*model.SignInMethods, error) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load sign-in methods user: %w", err)
	}

	identities, err := s.authIdentityRepository.ListByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load sign-in method oauth identities: %w", err)
	}

	return &model.SignInMethods{
		Password: model.PasswordSignInMethod{Enabled: user.HasPasswordConfigured()},
		MagicLink: model.MagicLinkSignInMethod{
			Email: user.PrimaryEmail,
		},
		OAuthIdentities: identities,
	}, nil
}

func (s *AuthService) RequireRecentAuth(ctx context.Context, sessionID string) error {
	if ctxkeys.Get(ctx, ctxkeys.RecentAuthVerified) {
		return nil
	}

	if sessionID == "" {
		return ErrRecentAuthRequired
	}

	session, err := s.sessionRepository.ByID(ctx, sessionID)
	if err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return ErrRecentAuthRequired
		}

		return fmt.Errorf("load recent auth session: %w", err)
	}

	expiresAt := session.RecentAuthVerifiedAt.Add(recentAuthWindow)
	if !timestamp.Now().Before(expiresAt.Time) {
		return ErrRecentAuthRequired
	}

	return nil
}

func (s *AuthService) RecentAuthState(ctx context.Context, sessionID string) (*model.RecentAuthState, error) {
	if sessionID == "" {
		return &model.RecentAuthState{}, nil
	}

	session, err := s.sessionRepository.ByID(ctx, sessionID)
	if err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return &model.RecentAuthState{}, nil
		}

		return nil, fmt.Errorf("load recent auth session: %w", err)
	}

	expiresAt := session.RecentAuthVerifiedAt.Add(recentAuthWindow)

	return &model.RecentAuthState{
		Verified:  timestamp.Now().Before(expiresAt.Time),
		ExpiresAt: &expiresAt,
	}, nil
}

//nolint:funcorder // Shared recent-auth mutation helper stays next to recent-auth readers.
func (s *AuthService) refreshRecentAuth(ctx context.Context, userID, sessionID string) error {
	now := timestamp.Now()
	if err := s.sessionRepository.UpdateRecentAuthVerifiedAt(ctx, sessionID, userID, now); err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return ErrRecentAuthRequired
		}

		return fmt.Errorf("update recent auth verified at: %w", err)
	}

	return nil
}

//nolint:funcorder // OAuth helpers stay beside the OAuth workflows they support.
func (s *AuthService) markOAuthIdentityUsed(ctx context.Context, identity *model.AuthIdentity, input OAuthIdentityInput, now timestamp.Time) error {
	verifiedProviderEmail := ""
	if input.ProviderEmailVerified {
		verifiedProviderEmail = input.ProviderEmail
	}

	usedProviderEmail, err := s.authRepository.MarkOAuthIdentityUsed(ctx, identity.ID, identity.UserID, verifiedProviderEmail, now)
	if err != nil {
		return fmt.Errorf("mark oauth identity used: %w", err)
	}

	if verifiedProviderEmail != "" && !usedProviderEmail {
		slog.WarnContext(ctx, "oauth provider email already belongs to another account", "user_id", identity.UserID, "provider", input.Provider)
	}

	return nil
}

//nolint:funcorder // OAuth helpers stay beside the OAuth workflows they support.
func (s *AuthService) validateOAuthProviderEmailOwnership(
	ctx context.Context,
	userID string,
	input OAuthIdentityInput,
) error {
	existing, err := s.userRepository.ByLoginEmail(ctx, input.ProviderEmail)
	switch {
	case err == nil && existing.ID != userID:
		return ErrEmailAlreadyLinked
	case err == nil:
		return nil
	case errors.Is(err, repository.ErrUserNotFound):
		return nil
	default:
		return fmt.Errorf("lookup oauth provider email owner: %w", err)
	}
}

func newUserEmail(
	userID, email string,
	now timestamp.Time,
) *model.UserEmail {
	return &model.UserEmail{
		ID:        uuid.New().String(),
		UserID:    userID,
		Email:     email,
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func validateOAuthIdentityForExistingUse(input OAuthIdentityInput) error {
	if input.ProviderSubject == "" {
		return ErrOAuthIdentityNotLinked
	}

	return nil
}

func validateOAuthIdentityForCreateOrLink(input OAuthIdentityInput) error {
	if err := validateOAuthIdentityForExistingUse(input); err != nil {
		return err
	}

	if !input.ProviderEmailVerified || input.ProviderEmail == "" {
		return ErrEmailNotVerified
	}

	return nil
}

//nolint:funcorder // Notification helpers stay beside auth-method workflows.
func (s *AuthService) notifyOAuthIdentityConnected(ctx context.Context, userID string, provider model.OAuthProvider, providerEmail string) {
	user, displayName, ok := s.notificationUser(ctx, userID)
	if !ok {
		return
	}

	if err := s.emailService.SendOAuthIdentityConnectedEmail(ctx, user.PrimaryEmail, string(provider), providerEmail, displayName); err != nil {
		slog.WarnContext(ctx, "failed to send oauth identity connected notification", "error", err, "user_id", userID, "provider", provider)
	}
}

//nolint:funcorder // Notification helpers stay beside auth-method guards.
func (s *AuthService) notifyOAuthIdentityDisconnected(ctx context.Context, userID string, provider model.OAuthProvider, providerEmail string) {
	user, displayName, ok := s.notificationUser(ctx, userID)
	if !ok {
		return
	}

	if err := s.emailService.SendOAuthIdentityDisconnectedEmail(ctx, user.PrimaryEmail, string(provider), providerEmail, displayName); err != nil {
		slog.WarnContext(ctx, "failed to send oauth identity disconnected notification", "error", err, "user_id", userID, "provider", provider)
	}
}

//nolint:funcorder // Notification helpers stay beside auth-method guards.
func (s *AuthService) notificationUser(ctx context.Context, userID string) (*model.User, string, bool) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		slog.WarnContext(ctx, "failed to load user for auth notification", "error", err, "user_id", userID)

		return nil, "", false
	}

	displayName := "User"

	profile, err := s.profileRepository.ByUserID(ctx, userID)
	if err != nil {
		slog.WarnContext(ctx, "failed to load profile for auth notification", "error", err, "user_id", userID)
	} else if name := strings.TrimSpace(profile.Name); name != "" {
		displayName = name
	}

	return user, displayName, true
}

func (s *AuthService) VerifyForgotPassword(ctx context.Context, token string) (*PasswordResetStart, error) {
	secret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate password reset grant: %w", err)
	}

	expiresAt := timestamp.Now().Add(passwordResetGrantExpiry)
	grant := &model.AuthGrant{
		ID:        uuid.New().String(),
		Type:      model.AuthGrantTypePasswordReset,
		TokenHash: hashOpaqueToken(secret),
		ExpiresAt: expiresAt,
		CreatedAt: timestamp.Now(),
	}

	if err := s.authRepository.ConsumeTokenAndCreateAuthGrant(
		ctx,
		hashOpaqueToken(token),
		model.TokenTypeForgotPassword,
		grant,
		grant.CreatedAt,
	); err != nil {
		if errors.Is(err, repository.ErrTokenNotFound) {
			return nil, ErrInvalidVerifyToken
		}

		return nil, fmt.Errorf("verify password reset token: %w", err)
	}

	return &PasswordResetStart{GrantSecret: secret, ExpiresAt: expiresAt}, nil
}

func (s *AuthService) ResetPassword(
	ctx context.Context,
	grantSecret, newPassword string,
	info SessionRequestInfo,
) (*PasswordResetCompletion, error) {
	passwordHash, err := s.HashPassword(newPassword)
	if err != nil {
		return nil, fmt.Errorf("hash recovered password: %w", err)
	}

	sessionStart, err := s.newSession("", info)
	if err != nil {
		return nil, err
	}

	userID, err := s.authRepository.CompletePasswordReset(
		ctx,
		hashOpaqueToken(grantSecret),
		passwordHash,
		sessionStart.Session,
		timestamp.Now(),
	)
	if err != nil {
		if errors.Is(err, repository.ErrAuthGrantNotFound) {
			return nil, ErrInvalidVerifyToken
		}

		return nil, fmt.Errorf("complete password reset: %w", err)
	}

	return &PasswordResetCompletion{UserID: userID, SessionStart: sessionStart}, nil
}
