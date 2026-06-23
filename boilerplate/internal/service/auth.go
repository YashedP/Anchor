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
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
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

	ErrForgotPasswordUserNotFound        = errors.New("forgot password user not found")
	ErrForgotPasswordPasswordlessAccount = errors.New("forgot password account is passwordless")
)

const (
	SessionCookieName        = "session_id"
	LoginAttemptCookieName   = "login_attempt_secret"
	PasswordResetCookieName  = "password_reset_grant"
	sessionTokenBytes        = 32
	passwordResetGrantExpiry = 10 * time.Minute
)

type MagicLinkStart struct {
	LoginAttemptID     string
	LoginAttemptSecret string
	ExpiresAt          time.Time
}

type PasswordResetStart struct {
	GrantSecret string
	ExpiresAt   time.Time
}

type AuthService struct {
	authRepository         repository.AuthRepository
	userRepository         repository.UserRepository
	profileRepository      repository.ProfileRepository
	tokenRepository        repository.TokenRepository
	sessionRepository      repository.SessionRepository
	loginAttemptRepository repository.LoginAttemptRepository
	emailService           authEmailService
	clientIPResolver       clientIPResolver
	isProduction           bool
	sessionExpiry          time.Duration
	emailTokenExpiry       time.Duration
}

type clientIPResolver interface {
	Resolve(request *http.Request) string
}

type authEmailService interface {
	SendForgotPasswordEmail(ctx context.Context, email, token string) error
	SendMagicLinkEmail(ctx context.Context, email, token string) error
	SendWelcomeEmail(ctx context.Context, email, name string) error
	SendEmailChangeVerification(ctx context.Context, newEmail, token, userName string) error
	SendEmailChangeNotification(ctx context.Context, oldEmail, newEmail, userName string) error
}

func NewAuthService(
	authRepository repository.AuthRepository,
	userRepository repository.UserRepository,
	profileRepository repository.ProfileRepository,
	tokenRepository repository.TokenRepository,
	sessionRepository repository.SessionRepository,
	loginAttemptRepository repository.LoginAttemptRepository,
	emailService authEmailService,
	clientIPResolver clientIPResolver,
	isProduction bool,
	sessionExpiry time.Duration,
	emailTokenExpiry time.Duration,
) *AuthService {
	return &AuthService{
		authRepository:         authRepository,
		userRepository:         userRepository,
		profileRepository:      profileRepository,
		tokenRepository:        tokenRepository,
		sessionRepository:      sessionRepository,
		loginAttemptRepository: loginAttemptRepository,
		emailService:           emailService,
		clientIPResolver:       clientIPResolver,
		isProduction:           isProduction,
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

func (s *AuthService) CreateSession(w http.ResponseWriter, r *http.Request, user *model.User) (*model.Session, error) {
	token, session, err := s.newSession(r, user.ID)
	if err != nil {
		return nil, err
	}

	if err := s.sessionRepository.Create(r.Context(), session); err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}

	s.setSessionCookie(w, token, session.ExpiresAt)

	return session, nil
}

//nolint:funcorder // Kept beside CreateSession because both construct the same session state.
func (s *AuthService) newSession(r *http.Request, userID string) (string, *model.Session, error) {
	token, err := generateSessionToken()
	if err != nil {
		return "", nil, err
	}

	now := time.Now()

	return token, &model.Session{
		ID:         uuid.New().String(),
		UserID:     userID,
		TokenHash:  hashSessionToken(token),
		UserAgent:  r.UserAgent(),
		IPAddress:  s.clientIPResolver.Resolve(r),
		ExpiresAt:  now.Add(s.sessionExpiry),
		CreatedAt:  now,
		LastSeenAt: now,
	}, nil
}

func (s *AuthService) VerifySession(ctx context.Context, token string) (*model.Session, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != sessionTokenBytes {
		return nil, repository.ErrSessionNotFound
	}

	session, err := s.sessionRepository.ByTokenHash(ctx, hashSessionToken(token))
	if err != nil {
		return nil, fmt.Errorf("get session by token hash: %w", err)
	}

	now := time.Now()
	if !session.IsActive(now) {
		return nil, repository.ErrSessionNotFound
	}

	if err := s.sessionRepository.UpdateLastSeen(ctx, session.ID, now); err != nil {
		slog.WarnContext(ctx, "failed to update session last seen", "error", err, "session_id", session.ID)
	}

	return session, nil
}

func (s *AuthService) RevokeSessionFromRequest(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(SessionCookieName)
	if err == nil && cookie.Value != "" {
		if revokeErr := s.sessionRepository.RevokeByTokenHash(r.Context(), hashSessionToken(cookie.Value), time.Now()); revokeErr != nil && !errors.Is(revokeErr, repository.ErrSessionNotFound) {
			slog.WarnContext(r.Context(), "failed to revoke session", "error", revokeErr)
		}
	}

	s.ClearSessionCookie(w)
}

func (s *AuthService) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Expires:  time.Unix(0, 0),
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isProduction,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *AuthService) SetLoginAttemptCookie(w http.ResponseWriter, secret string, expiry time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     LoginAttemptCookieName,
		Value:    secret,
		Expires:  expiry,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isProduction,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *AuthService) ClearLoginAttemptCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     LoginAttemptCookieName,
		Value:    "",
		Expires:  time.Unix(0, 0),
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isProduction,
		SameSite: http.SameSiteLaxMode,
	})
}

func generateSessionToken() (string, error) {
	bytes := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate session token bytes: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(bytes), nil
}

func hashSessionToken(token string) string {
	hash := sha256.Sum256([]byte(token))

	return hex.EncodeToString(hash[:])
}

func hashLoginSecret(secret string) string {
	return hashSessionToken(secret)
}

func hashMagicToken(token string) string {
	return hashSessionToken(token)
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
		Token:     verificationToken,
		ExpiresAt: time.Now().Add(s.emailTokenExpiry),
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
	tokenModel, err := s.tokenRepository.ConsumeToken(ctx, token, model.TokenTypeEmailChange)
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

func (s *AuthService) RemovePassword(ctx context.Context, userID string) (*model.User, error) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return nil, ErrAlreadyPasswordless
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
		now := time.Now()
		userID := uuid.New().String()

		user = &model.User{
			ID:        userID,
			Email:     email,
			CreatedAt: now,
			// password_hash is NULL for passwordless accounts
		}

		// Create empty profile (name will be set during onboarding)
		profile := &model.Profile{
			ID:        uuid.New().String(),
			UserID:    userID,
			Name:      "", // Will be filled in onboarding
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

	expiresAt := time.Now().Add(s.emailTokenExpiry)

	// Save token to database
	token := &model.Token{
		UserID:    user.ID,
		Type:      model.TokenTypeMagicLink,
		Token:     magicToken,
		ExpiresAt: expiresAt,
	}

	err = s.tokenRepository.Create(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("failed to create token: %w", err)
	}

	if err := s.loginAttemptRepository.ExpirePendingForUser(ctx, user.ID); err != nil {
		slog.WarnContext(ctx, "failed to expire old login attempts", "error", err, "user_id", user.ID)
	}

	loginAttemptSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("failed to generate login attempt secret: %w", err)
	}

	loginAttempt := &model.LoginAttempt{
		UserID:         user.ID,
		Email:          user.Email,
		SecretHash:     hashLoginSecret(loginAttemptSecret),
		MagicTokenHash: hashMagicToken(magicToken),
		Status:         model.LoginAttemptStatusPending,
		ExpiresAt:      expiresAt,
	}
	if err := s.loginAttemptRepository.Create(ctx, loginAttempt); err != nil {
		return nil, fmt.Errorf("failed to create login attempt: %w", err)
	}

	// Send magic link email
	err = s.emailService.SendMagicLinkEmail(ctx, user.Email, magicToken)
	if err != nil {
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
		Token:     resetToken,
		ExpiresAt: time.Now().Add(s.emailTokenExpiry),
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
	tokenModel, err := s.tokenRepository.ConsumeToken(ctx, token, model.TokenTypeMagicLink)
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
		now := time.Now()
		user.EmailVerifiedAt = &now

		err = s.userRepository.Update(ctx, user)
		if err != nil {
			slog.WarnContext(ctx, "failed to verify email", "error", err, "user_id", user.ID)
		}
		// Note: Welcome email is sent after onboarding (when we have the user's name)
	}

	if _, err := s.loginAttemptRepository.ApproveByMagicTokenHash(ctx, hashMagicToken(token), time.Now()); err != nil && !errors.Is(err, repository.ErrLoginAttemptNotFound) {
		slog.WarnContext(ctx, "failed to approve login attempt", "error", err, "user_id", user.ID)
	}

	slog.InfoContext(ctx, "user authenticated via magic link", "user_id", user.ID, "email", user.Email)

	return user, nil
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

func (s *AuthService) CompleteLoginAttempt(ctx context.Context, id, secret string) (*model.User, error) {
	if id == "" || secret == "" {
		return nil, ErrLoginAttemptMissing
	}

	attempt, err := s.loginAttemptRepository.Complete(ctx, id, hashLoginSecret(secret), time.Now())
	if err != nil {
		if errors.Is(err, repository.ErrLoginAttemptNotFound) {
			return nil, ErrLoginAttemptMissing
		}

		return nil, fmt.Errorf("complete login attempt: %w", err)
	}

	user, err := s.userRepository.ByID(ctx, attempt.UserID)
	if err != nil {
		return nil, fmt.Errorf("failed to get login attempt user: %w", err)
	}

	return user, nil
}

// NeedsOnboarding checks if user needs to complete onboarding (name not set)
func (s *AuthService) NeedsOnboarding(ctx context.Context, userID string) (bool, error) {
	profile, err := s.profileRepository.ByUserID(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("failed to get profile: %w", err)
	}

	// If name is empty, user needs onboarding
	return profile.Name == "", nil
}

// CompleteOnboarding sets the user's name during onboarding
func (s *AuthService) CompleteOnboarding(ctx context.Context, userID, name string) error {
	if err := s.profileRepository.UpdateName(ctx, userID, name); err != nil {
		return fmt.Errorf("failed to update profile: %w", err)
	}

	// Send welcome email now that we have the name
	user, err := s.userRepository.ByID(ctx, userID)
	if err == nil {
		err = s.emailService.SendWelcomeEmail(ctx, user.Email, name)
		if err != nil {
			slog.WarnContext(ctx, "failed to send welcome email", "error", err, "email", user.Email)
		}
	}

	slog.InfoContext(ctx, "onboarding completed", "user_id", userID, "name", name)

	return nil
}

// AuthenticateOAuth handles OAuth authentication (Google, GitHub, etc.)
// It creates a new user if one doesn't exist, or returns existing user
func (s *AuthService) AuthenticateOAuth(ctx context.Context, email, provider string) (*model.User, error) {
	// Check if user exists
	user, err := s.userRepository.ByEmail(ctx, email)
	if err != nil {
		if !errors.Is(err, repository.ErrUserNotFound) {
			return nil, fmt.Errorf("failed to lookup user: %w", err)
		}

		// User doesn't exist - create new account via OAuth
		now := time.Now()
		userID := uuid.New().String()

		user = &model.User{
			ID:              userID,
			Email:           email,
			EmailVerifiedAt: &now, // OAuth provider has verified email
			CreatedAt:       now,
			// password_hash is NULL for OAuth accounts
		}

		// Create empty profile (name will be set during onboarding)
		profile := &model.Profile{
			ID:        uuid.New().String(),
			UserID:    userID,
			Name:      "", // Will be filled in onboarding
			CreatedAt: now,
			UpdatedAt: now,
		}

		subscription := newFreeSubscription(userID, now)
		if err := s.authRepository.ProvisionAccount(ctx, user, profile, subscription); err != nil {
			return nil, fmt.Errorf("provision oauth account: %w", err)
		}

		slog.InfoContext(ctx, "new OAuth user created", "email", email, "user_id", userID, "provider", provider)

		return user, nil
	}

	// User exists - ensure email is verified (OAuth provider has verified it)
	if user.EmailVerifiedAt == nil {
		now := time.Now()
		user.EmailVerifiedAt = &now

		err = s.userRepository.Update(ctx, user)
		if err != nil {
			slog.WarnContext(ctx, "failed to mark email as verified", "error", err, "user_id", user.ID)
			// Don't fail login
		}
	}

	slog.InfoContext(ctx, "user authenticated via OAuth", "user_id", user.ID, "email", user.Email, "provider", provider)

	return user, nil
}

func newFreeSubscription(userID string, now time.Time) *model.Subscription {
	return &model.Subscription{
		ID:        uuid.New().String(),
		UserID:    userID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func (s *AuthService) VerifyForgotPassword(ctx context.Context, token string) (*PasswordResetStart, error) {
	secret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate password reset grant: %w", err)
	}

	expiresAt := time.Now().Add(passwordResetGrantExpiry)
	grant := &model.PasswordResetGrant{
		ID:        uuid.New().String(),
		TokenHash: hashSessionToken(secret),
		ExpiresAt: expiresAt,
		CreatedAt: time.Now(),
	}

	if err := s.authRepository.ConsumeTokenAndCreateResetGrant(
		ctx,
		token,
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

func (s *AuthService) SetPasswordResetCookie(w http.ResponseWriter, secret string, expiry time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     PasswordResetCookieName,
		Value:    secret,
		Expires:  expiry,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isProduction,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *AuthService) ResetPassword(
	w http.ResponseWriter,
	r *http.Request,
	grantSecret, newPassword string,
) (*model.User, error) {
	passwordHash, err := s.HashPassword(newPassword)
	if err != nil {
		return nil, fmt.Errorf("hash recovered password: %w", err)
	}

	sessionToken, session, err := s.newSession(r, "")
	if err != nil {
		return nil, err
	}

	user, err := s.authRepository.CompletePasswordReset(
		r.Context(),
		hashSessionToken(grantSecret),
		passwordHash,
		session,
		time.Now(),
	)
	if err != nil {
		if errors.Is(err, repository.ErrPasswordResetGrantNotFound) {
			return nil, ErrInvalidVerifyToken
		}

		return nil, fmt.Errorf("complete password reset: %w", err)
	}

	s.setSessionCookie(w, sessionToken, session.ExpiresAt)
	s.clearPasswordResetCookie(w)

	return user, nil
}

func (s *AuthService) clearPasswordResetCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     PasswordResetCookieName,
		Value:    "",
		MaxAge:   -1,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isProduction,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *AuthService) setSessionCookie(w http.ResponseWriter, token string, expiry time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Expires:  expiry,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isProduction,
		SameSite: http.SameSiteLaxMode,
	})
}
