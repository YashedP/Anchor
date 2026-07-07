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
	ErrInvalidCredentials  = errors.New("invalid email or password")
	ErrEmailAlreadyExists  = errors.New("email already exists")
	ErrEmailAlreadySet     = errors.New("email already set")
	ErrEmailNotVerified    = errors.New("email not verified")
	ErrInvalidEmail        = errors.New("invalid email address")
	ErrLoginAttemptMissing = errors.New("login attempt not found")
	ErrPasswordlessAccount = errors.New("account uses passwordless login")
	ErrInvalidToken        = errors.New("invalid token type")
	ErrInvalidVerifyToken  = errors.New("invalid or expired verification link")
	ErrInvalidMagicLink    = errors.New("invalid or expired magic link")
	ErrPendingEmailMissing = errors.New("no pending email change found")
	ErrPasswordAlreadySet  = errors.New("password already set")
	ErrAlreadyPasswordless = errors.New("account is already passwordless")

	ErrOAuthIdentityNotLinked            = errors.New("oauth identity not linked")
	ErrOAuthIdentityAlreadyLinked        = errors.New("oauth identity already linked")
	ErrOAuthProviderAlreadyConnected     = errors.New("oauth provider already connected")
	ErrLastSignInMethod                  = errors.New("last sign-in method")
	ErrRecentAuthRequired                = errors.New("recent auth required")
	ErrUnsupportedOAuthProvider          = errors.New("unsupported oauth provider")
	ErrForgotPasswordUserNotFound        = errors.New("forgot password user not found")
	ErrForgotPasswordPasswordlessAccount = errors.New("forgot password account is passwordless")
)

const (
	sessionTokenBytes             = 32
	passwordResetGrantExpiry      = 10 * time.Minute
	recentAuthWindow              = 15 * time.Minute
	sessionLastSeenUpdateInterval = time.Hour
)

type MagicLinkStart struct {
	LoginAttemptID     string
	LoginAttemptSecret string
	ExpiresAt          timestamp.Time
}

type LoginAttemptCompletion struct {
	Purpose string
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

type OnboardingCompletion struct {
	User    *model.User
	Profile *model.Profile
}

type OAuthIdentityInput struct {
	Provider              string
	ProviderSubject       string
	ProviderEmail         string
	ProviderEmailVerified bool
}

type AuthService struct {
	authRepository         repository.AuthRepository
	userRepository         repository.UserRepository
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

	user, err := s.userRepository.ByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, repository.ErrUserNotFound) {
			return nil, fmt.Errorf("invalid credentials: %w", ErrInvalidCredentials)
		}

		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return nil, ErrPasswordlessAccount
	}

	err = s.ComparePassword(password, *user.PasswordHash)
	if err != nil {
		return nil, fmt.Errorf("invalid credentials: %w", ErrInvalidCredentials)
	}

	if user.EmailVerifiedAt == nil {
		return nil, fmt.Errorf("email not verified: %w", ErrEmailNotVerified)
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

func (s *AuthService) RevokeSession(ctx context.Context, rawSessionToken string) error {
	if rawSessionToken == "" {
		return nil
	}

	if err := s.sessionRepository.RevokeByTokenHash(ctx, hashOpaqueToken(rawSessionToken), timestamp.Now()); err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return nil
		}

		return fmt.Errorf("revoke session: %w", err)
	}

	return nil
}

func (s *AuthService) ListUserSessions(ctx context.Context, userID string) ([]*model.Session, error) {
	sessions, err := s.sessionRepository.ListByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list user sessions: %w", err)
	}

	return sessions, nil
}

func (s *AuthService) RevokeUserSession(ctx context.Context, userID, sessionID string) error {
	if err := s.sessionRepository.RevokeByIDAndUser(ctx, sessionID, userID, timestamp.Now()); err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return repository.ErrSessionNotFound
		}

		return fmt.Errorf("revoke user session: %w", err)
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

func (s *AuthService) RequestEmailChange(ctx context.Context, user *model.User, newEmail string) (*model.User, error) {
	if user.Email == newEmail {
		return nil, ErrEmailAlreadySet
	}

	existingUser, err := s.userRepository.ByEmail(ctx, newEmail)
	if err != nil && !errors.Is(err, repository.ErrUserNotFound) {
		return nil, fmt.Errorf("failed to check email: %w", err)
	}

	if existingUser != nil {
		return nil, fmt.Errorf("email already in use: %w", ErrEmailAlreadyExists)
	}

	err = s.tokenRepository.DeleteByUserAndType(ctx, user.ID, model.TokenTypeEmailChange)
	if err != nil {
		slog.WarnContext(ctx, "failed to delete old email change tokens", "error", err, "user_id", user.ID)
	}

	user.PendingEmail = &newEmail

	err = s.userRepository.Update(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("failed to save pending email: %w", err)
	}

	verificationToken, err := s.GenerateToken()
	if err != nil {
		return nil, fmt.Errorf("generate email change token: %w", err)
	}

	token := &model.Token{
		UserID:    user.ID,
		Type:      model.TokenTypeEmailChange,
		TokenHash: hashOpaqueToken(verificationToken),
		ExpiresAt: timestamp.Now().Add(s.emailTokenExpiry),
	}

	err = s.tokenRepository.Create(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("create email change token: %w", err)
	}

	profile, err := s.profileRepository.ByUserID(ctx, user.ID)

	name := "User"
	if err == nil {
		name = profile.Name
	}

	err = s.emailService.SendEmailChangeVerification(ctx, newEmail, verificationToken, name)
	if err != nil {
		return nil, fmt.Errorf("failed to send verification email: %w", err)
	}

	err = s.emailService.SendEmailChangeNotification(ctx, user.Email, newEmail, name)
	if err != nil {
		// Log error but don't fail the request
		slog.WarnContext(ctx, "failed to send email change notification", "error", err, "user_id", user.ID)
	}

	return user, nil
}

// VerifyEmailChange completes the email change after verification
func (s *AuthService) VerifyEmailChange(ctx context.Context, token string) (*model.User, error) {
	// ConsumeToken atomically marks token as used (prevents race conditions)
	tokenModel, err := s.tokenRepository.ConsumeToken(ctx, hashOpaqueToken(token), model.TokenTypeEmailChange)
	if err != nil {
		return nil, ErrInvalidVerifyToken
	}

	user, err := s.userRepository.ByID(ctx, tokenModel.UserID)
	if err != nil {
		return nil, fmt.Errorf("get email change user: %w", err)
	}

	// Check if pending email exists
	if user.PendingEmail == nil || *user.PendingEmail == "" {
		return nil, ErrPendingEmailMissing
	}

	// Move pending email to email
	user.Email = *user.PendingEmail
	user.PendingEmail = nil

	err = s.userRepository.Update(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("failed to update email: %w", err)
	}

	return user, nil
}

func (s *AuthService) SetPassword(ctx context.Context, userID, newPassword string) (*model.User, error) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if user.HasPasswordConfigured() {
		return nil, ErrPasswordAlreadySet
	}

	hashedPassword, err := s.HashPassword(newPassword)
	if err != nil {
		return nil, fmt.Errorf("failed to hash password: %w", err)
	}

	user.PasswordHash = &hashedPassword

	err = s.userRepository.Update(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("failed to set password: %w", err)
	}

	slog.InfoContext(ctx, "password set for passwordless account", "user_id", userID)

	return user, nil
}

func (s *AuthService) RemovePassword(ctx context.Context, userID, sessionID string) (*model.User, error) {
	if err := s.RequireRecentAuth(ctx, sessionID); err != nil {
		return nil, err
	}

	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return nil, ErrAlreadyPasswordless
	}

	if err := s.ensureCanRemovePassword(ctx, user); err != nil {
		return nil, err
	}

	user.PasswordHash = nil

	err = s.userRepository.Update(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("failed to remove password: %w", err)
	}

	slog.InfoContext(ctx, "password removed, account is now passwordless", "user_id", userID)

	return user, nil
}

// SendMagicLink generates a magic link and sends it to the user's email
// SendMagicLink handles the combined login/signup flow
// If user exists → sends magic link for login
// If user is new → creates account and sends magic link for verification + first login
func (s *AuthService) SendMagicLink(ctx context.Context, email string) (*MagicLinkStart, error) {
	// Check if user exists
	user, err := s.userRepository.ByEmail(ctx, email)
	if err != nil {
		if !errors.Is(err, repository.ErrUserNotFound) {
			return nil, fmt.Errorf("failed to lookup magic link user: %w", err)
		}

		// User doesn't exist - create new passwordless account
		now := timestamp.Now()
		userID := uuid.New().String()

		user = &model.User{
			ID:        userID,
			Email:     email,
			CreatedAt: now,
			// password_hash is NULL for passwordless accounts
		}

		// Profile data is separate from onboarding state. users.onboarded_at stays
		// nil until CompleteOnboarding succeeds.
		profile := &model.Profile{
			ID:        uuid.New().String(),
			UserID:    userID,
			Name:      "",
			CreatedAt: now,
			UpdatedAt: now,
		}

		subscription := newFreeSubscription(userID, now)
		if err := s.authRepository.ProvisionAccount(ctx, user, profile, subscription); err != nil {
			return nil, fmt.Errorf("provision magic link account: %w", err)
		}

		slog.InfoContext(ctx, "new passwordless user created", "email", email, "user_id", userID)
	}

	err = s.tokenRepository.DeleteByUserAndType(ctx, user.ID, model.TokenTypeMagicLink)
	if err != nil {
		slog.WarnContext(ctx, "failed to delete old magic link tokens", "error", err, "user_id", user.ID)
	}

	// Generate magic link token
	magicToken, err := s.GenerateToken()
	if err != nil {
		return nil, fmt.Errorf("failed to generate token: %w", err)
	}

	expiresAt := timestamp.Now().Add(s.emailTokenExpiry)

	token := &model.Token{
		UserID:    user.ID,
		Type:      model.TokenTypeMagicLink,
		TokenHash: hashOpaqueToken(magicToken),
		ExpiresAt: expiresAt,
	}
	if err := s.tokenRepository.Create(ctx, token); err != nil {
		return nil, fmt.Errorf("failed to create token: %w", err)
	}

	if err := s.loginAttemptRepository.ExpirePendingForUser(ctx, user.ID, model.LoginAttemptPurposeSignIn); err != nil {
		slog.WarnContext(ctx, "failed to expire old login attempts", "error", err, "user_id", user.ID)
	}

	loginAttemptSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("failed to generate login attempt secret: %w", err)
	}

	loginAttempt := &model.LoginAttempt{
		UserID:         user.ID,
		Email:          user.Email,
		Purpose:        model.LoginAttemptPurposeSignIn,
		SecretHash:     hashLoginSecret(loginAttemptSecret),
		MagicTokenHash: hashMagicToken(magicToken),
		Status:         model.LoginAttemptStatusPending,
		ExpiresAt:      expiresAt,
	}
	if err := s.loginAttemptRepository.Create(ctx, loginAttempt); err != nil {
		return nil, fmt.Errorf("failed to create login attempt: %w", err)
	}

	if err := s.emailService.SendMagicLinkEmail(ctx, user.Email, magicToken); err != nil {
		slog.ErrorContext(ctx, "failed to send magic link email", "error", err, "email", user.Email)

		return nil, fmt.Errorf("failed to send email: %w", err)
	}

	slog.InfoContext(ctx, "magic link sent", "email", user.Email, "login_attempt_id", loginAttempt.ID)

	return &MagicLinkStart{
		LoginAttemptID:     loginAttempt.ID,
		LoginAttemptSecret: loginAttemptSecret,
		ExpiresAt:          expiresAt,
	}, nil
}

func (s *AuthService) SendRecentAuthMagicLink(ctx context.Context, userID, sessionID string) (*MagicLinkStart, error) {
	if userID == "" || sessionID == "" {
		return nil, ErrRecentAuthRequired
	}

	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load recent auth magic link user: %w", err)
	}

	if err := s.tokenRepository.DeleteByUserAndType(ctx, user.ID, model.TokenTypeRecentAuthMagicLink); err != nil {
		slog.WarnContext(ctx, "failed to delete old recent auth magic link tokens", "error", err, "user_id", user.ID)
	}

	magicToken, err := s.GenerateToken()
	if err != nil {
		return nil, fmt.Errorf("generate recent auth magic link token: %w", err)
	}

	expiresAt := timestamp.Now().Add(s.emailTokenExpiry)

	token := &model.Token{
		UserID:    user.ID,
		SessionID: &sessionID,
		Type:      model.TokenTypeRecentAuthMagicLink,
		TokenHash: hashOpaqueToken(magicToken),
		ExpiresAt: expiresAt,
	}
	if err := s.tokenRepository.Create(ctx, token); err != nil {
		return nil, fmt.Errorf("create recent auth magic link token: %w", err)
	}

	if err := s.loginAttemptRepository.ExpirePendingForUser(ctx, user.ID, model.LoginAttemptPurposeRecentAuth); err != nil {
		slog.WarnContext(ctx, "failed to expire old recent auth login attempts", "error", err, "user_id", user.ID)
	}

	loginAttemptSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate recent auth login attempt secret: %w", err)
	}

	loginAttempt := &model.LoginAttempt{
		UserID:         user.ID,
		SessionID:      &sessionID,
		Email:          user.Email,
		Purpose:        model.LoginAttemptPurposeRecentAuth,
		SecretHash:     hashLoginSecret(loginAttemptSecret),
		MagicTokenHash: hashMagicToken(magicToken),
		Status:         model.LoginAttemptStatusPending,
		ExpiresAt:      expiresAt,
	}
	if err := s.loginAttemptRepository.Create(ctx, loginAttempt); err != nil {
		return nil, fmt.Errorf("create recent auth login attempt: %w", err)
	}

	if err := s.emailService.SendRecentAuthMagicLinkEmail(ctx, user.Email, magicToken); err != nil {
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
	user, err := s.userRepository.ByEmail(ctx, email)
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

	err = s.tokenRepository.DeleteByUserAndType(ctx, user.ID, model.TokenTypeForgotPassword)
	if err != nil {
		slog.WarnContext(ctx, "failed to delete old tokens", "error", err, "user_id", user.ID)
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

	err = s.tokenRepository.Create(ctx, token)
	if err != nil {
		return fmt.Errorf("failed to create token: %w", err)
	}

	// Send forgot password email (different template)
	err = s.emailService.SendForgotPasswordEmail(ctx, user.Email, resetToken)
	if err != nil {
		slog.ErrorContext(ctx, "failed to send forgot password email", "error", err, "email", user.Email)

		return fmt.Errorf("failed to send email: %w", err)
	}

	slog.InfoContext(ctx, "forgot password link sent", "email", user.Email)

	return nil
}

// VerifyMagicLink verifies the magic link token and returns the authenticated user
func (s *AuthService) VerifyMagicLink(ctx context.Context, token string) (*model.User, error) {
	// ConsumeToken atomically marks token as used (prevents race conditions)
	tokenModel, err := s.tokenRepository.ConsumeToken(ctx, hashOpaqueToken(token), model.TokenTypeMagicLink)
	if err != nil {
		return nil, ErrInvalidMagicLink
	}

	// Get user
	user, err := s.userRepository.ByID(ctx, tokenModel.UserID)
	if err != nil {
		return nil, fmt.Errorf("user not found: %w", err)
	}

	// Auto-verify email if not already verified (important for passwordless registration)
	if user.EmailVerifiedAt == nil {
		now := timestamp.Now()
		user.EmailVerifiedAt = &now

		err = s.userRepository.Update(ctx, user)
		if err != nil {
			slog.WarnContext(ctx, "failed to verify email", "error", err, "user_id", user.ID)
		}
		// Note: Welcome email is sent after onboarding (when we have the user's name)
	}

	if _, err := s.loginAttemptRepository.ApproveByMagicTokenHash(ctx, hashMagicToken(token), model.LoginAttemptPurposeSignIn, timestamp.Now()); err != nil && !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		slog.WarnContext(ctx, "failed to approve login attempt", "error", err, "user_id", user.ID)
	}

	slog.InfoContext(ctx, "user authenticated via magic link", "user_id", user.ID, "email", user.Email)

	return user, nil
}

func (s *AuthService) CompleteRecentAuthMagicLink(ctx context.Context, token string) error {
	if token == "" {
		return ErrInvalidMagicLink
	}

	tokenModel, err := s.tokenRepository.ConsumeToken(ctx, hashOpaqueToken(token), model.TokenTypeRecentAuthMagicLink)
	if err != nil || tokenModel.SessionID == nil || *tokenModel.SessionID == "" {
		return ErrInvalidMagicLink
	}

	if _, err := s.loginAttemptRepository.ApproveByMagicTokenHashForSession(
		ctx,
		hashMagicToken(token),
		model.LoginAttemptPurposeRecentAuth,
		tokenModel.UserID,
		*tokenModel.SessionID,
		timestamp.Now(),
	); err != nil {
		return ErrInvalidMagicLink
	}

	slog.InfoContext(ctx, "recent auth magic link approved", "user_id", tokenModel.UserID)

	return nil
}

func (s *AuthService) LoginAttemptStatus(ctx context.Context, id, secret string) (string, error) {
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
		completed, err := s.loginAttemptRepository.Complete(ctx, id, secretHash, model.LoginAttemptPurposeSignIn, timestamp.Now())
		if err != nil {
			if errors.Is(err, repository.ErrLoginAttemptNotFound) {
				return nil, ErrLoginAttemptMissing
			}

			return nil, fmt.Errorf("complete login attempt: %w", err)
		}

		return &LoginAttemptCompletion{Purpose: completed.Purpose, UserID: completed.UserID}, nil
	case model.LoginAttemptPurposeRecentAuth:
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

		return &LoginAttemptCompletion{Purpose: completed.Purpose, UserID: completed.UserID}, nil
	default:
		return nil, ErrLoginAttemptMissing
	}
}

// CompleteOnboarding sets onboarding account state and the user's display name atomically.
func (s *AuthService) CompleteOnboarding(ctx context.Context, userID, name string) (*OnboardingCompletion, error) {
	user, profile, err := s.authRepository.CompleteOnboarding(ctx, userID, name, timestamp.Now())
	if err != nil {
		return nil, fmt.Errorf("complete onboarding: %w", err)
	}

	err = s.emailService.SendWelcomeEmail(ctx, user.Email, name)
	if err != nil {
		slog.WarnContext(ctx, "failed to send welcome email", "error", err, "email", user.Email)
	}

	slog.InfoContext(ctx, "onboarding completed", "user_id", userID, "name", name)

	return &OnboardingCompletion{User: user, Profile: profile}, nil
}

func (s *AuthService) AuthenticateOAuth(ctx context.Context, input OAuthIdentityInput) (*model.User, error) {
	if err := validateOAuthIdentityInput(input); err != nil {
		return nil, err
	}

	now := timestamp.Now()

	identity, err := s.authIdentityRepository.ByProviderSubject(ctx, input.Provider, input.ProviderSubject)
	switch {
	case err == nil:
		if err := s.authIdentityRepository.MarkUsed(ctx, identity.ID, input.ProviderEmail, input.ProviderEmailVerified, now); err != nil {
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

	_, err = s.userRepository.ByEmail(ctx, input.ProviderEmail)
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
		ID:              userID,
		Email:           input.ProviderEmail,
		EmailVerifiedAt: &now,
		CreatedAt:       now,
	}
	profile := &model.Profile{
		ID:        uuid.New().String(),
		UserID:    userID,
		Name:      "",
		CreatedAt: now,
		UpdatedAt: now,
	}
	subscription := newFreeSubscription(userID, now)
	identity = &model.AuthIdentity{
		ID:                    uuid.New().String(),
		UserID:                userID,
		Provider:              input.Provider,
		ProviderSubject:       input.ProviderSubject,
		ProviderEmail:         input.ProviderEmail,
		ProviderEmailVerified: input.ProviderEmailVerified,
		CreatedAt:             now,
		UpdatedAt:             now,
		LastUsedAt:            &now,
	}

	if err := s.authRepository.ProvisionOAuthAccount(ctx, user, profile, subscription, identity); err != nil {
		switch {
		case errors.Is(err, repository.ErrDuplicateEmail):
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
	if err := validateOAuthIdentityInput(input); err != nil {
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
	identity := &model.AuthIdentity{
		ID:                    uuid.New().String(),
		UserID:                userID,
		Provider:              input.Provider,
		ProviderSubject:       input.ProviderSubject,
		ProviderEmail:         input.ProviderEmail,
		ProviderEmailVerified: input.ProviderEmailVerified,
		CreatedAt:             now,
		UpdatedAt:             now,
		LastUsedAt:            &now,
	}

	if err := s.authIdentityRepository.Create(ctx, identity); err != nil {
		switch {
		case errors.Is(err, repository.ErrDuplicateAuthIdentityProviderSubject):
			return ErrOAuthIdentityAlreadyLinked
		case errors.Is(err, repository.ErrDuplicateAuthIdentityUserProvider):
			return ErrOAuthProviderAlreadyConnected
		default:
			return fmt.Errorf("create oauth identity: %w", err)
		}
	}

	s.notifyOAuthIdentityConnected(ctx, userID, input.Provider, input.ProviderEmail)
	slog.InfoContext(ctx, "oauth identity connected", "user_id", userID, "provider", input.Provider)

	return nil
}

func (s *AuthService) DisconnectOAuthIdentity(ctx context.Context, userID, sessionID, provider string) error {
	if !model.IsOAuthProvider(provider) {
		return ErrUnsupportedOAuthProvider
	}

	if err := s.RequireRecentAuth(ctx, sessionID); err != nil {
		return err
	}

	identity, err := s.authIdentityRepository.ByUserProvider(ctx, userID, provider)
	if err != nil {
		if errors.Is(err, repository.ErrAuthIdentityNotFound) {
			return nil
		}

		return fmt.Errorf("load oauth identity for disconnect: %w", err)
	}

	if err := s.ensureCanRemoveSignInMethod(ctx, userID, provider); err != nil {
		return err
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

func (s *AuthService) StartRecentAuthOAuth(ctx context.Context, userID, provider string) error {
	if !model.IsOAuthProvider(provider) {
		return ErrUnsupportedOAuthProvider
	}

	if _, err := s.authIdentityRepository.ByUserProvider(ctx, userID, provider); err != nil {
		if errors.Is(err, repository.ErrAuthIdentityNotFound) {
			return ErrOAuthIdentityNotLinked
		}

		return fmt.Errorf("load recent auth oauth identity: %w", err)
	}

	return nil
}

func (s *AuthService) CompleteRecentAuthOAuth(ctx context.Context, userID, sessionID string, input OAuthIdentityInput) error {
	if err := validateOAuthIdentityInput(input); err != nil {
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
	if err := s.authIdentityRepository.MarkUsed(ctx, identity.ID, input.ProviderEmail, input.ProviderEmailVerified, now); err != nil {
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
			Available: user.EmailVerifiedAt != nil,
			Email:     user.Email,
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
	if userID == "" || sessionID == "" {
		return ErrRecentAuthRequired
	}

	now := timestamp.Now()
	if err := s.sessionRepository.UpdateRecentAuthVerifiedAt(ctx, sessionID, userID, now); err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return ErrRecentAuthRequired
		}

		return fmt.Errorf("update recent auth verified at: %w", err)
	}

	return nil
}

// Defense in-depth within the service layer
func validateOAuthIdentityInput(input OAuthIdentityInput) error {
	if !model.IsOAuthProvider(input.Provider) {
		return ErrUnsupportedOAuthProvider
	}

	if strings.TrimSpace(input.ProviderSubject) == "" || strings.TrimSpace(input.ProviderEmail) == "" {
		return ErrOAuthIdentityNotLinked
	}

	if !input.ProviderEmailVerified {
		return ErrEmailNotVerified
	}

	return nil
}

//nolint:funcorder // Auth-method guards stay beside the OAuth workflows they support.
func (s *AuthService) ensureCanRemovePassword(ctx context.Context, user *model.User) error {
	if user.EmailVerifiedAt != nil {
		return nil
	}

	count, err := s.authIdentityRepository.CountByUser(ctx, user.ID)
	if err != nil {
		return fmt.Errorf("count oauth identities for password removal: %w", err)
	}

	if count == 0 {
		return ErrLastSignInMethod
	}

	return nil
}

//nolint:funcorder // Auth-method guards stay beside the OAuth workflows they support.
func (s *AuthService) ensureCanRemoveSignInMethod(ctx context.Context, userID, removedProvider string) error {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return fmt.Errorf("load user for sign-in method removal: %w", err)
	}

	if user.HasPasswordConfigured() || user.EmailVerifiedAt != nil {
		return nil
	}

	identities, err := s.authIdentityRepository.ListByUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("list oauth identities for sign-in method removal: %w", err)
	}

	for _, identity := range identities {
		if identity.Provider != removedProvider {
			return nil
		}
	}

	return ErrLastSignInMethod
}

//nolint:funcorder // Notification helpers stay beside auth-method guards.
func (s *AuthService) notifyOAuthIdentityConnected(ctx context.Context, userID, provider, providerEmail string) {
	user, displayName, ok := s.notificationUser(ctx, userID)
	if !ok {
		return
	}

	if err := s.emailService.SendOAuthIdentityConnectedEmail(ctx, user.Email, provider, providerEmail, displayName); err != nil {
		slog.WarnContext(ctx, "failed to send oauth identity connected notification", "error", err, "user_id", userID, "provider", provider)
	}
}

//nolint:funcorder // Notification helpers stay beside auth-method guards.
func (s *AuthService) notifyOAuthIdentityDisconnected(ctx context.Context, userID, provider, providerEmail string) {
	user, displayName, ok := s.notificationUser(ctx, userID)
	if !ok {
		return
	}

	if err := s.emailService.SendOAuthIdentityDisconnectedEmail(ctx, user.Email, provider, providerEmail, displayName); err != nil {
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
