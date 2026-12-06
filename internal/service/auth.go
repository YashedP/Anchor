package service

import (
	"context"
	"crypto/hmac"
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

	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrInvalidCredentials        = errors.New("invalid email or password")
	ErrEmailAlreadyExists        = errors.New("email already exists")
	ErrEmailAlreadySet           = errors.New("email already set")
	ErrEmailNotVerified          = errors.New("email not verified")
	ErrInvalidEmail              = errors.New("invalid email address")
	ErrEmailAuthCodeInvalid      = errors.New("email authentication code invalid")
	ErrEmailAuthChallengeInvalid = errors.New("email authentication challenge invalid")
	ErrPasswordlessAccount       = errors.New("account uses passwordless login")
	ErrInvalidVerifyToken        = errors.New("invalid or expired password reset grant")
	ErrPendingEmailMissing       = errors.New("no pending email change found")
	ErrPendingEmailMismatch      = errors.New("pending email does not match challenge")
	ErrPasswordAlreadySet        = errors.New("password already set")
	ErrAlreadyPasswordless       = errors.New("account is already passwordless")

	ErrOAuthIdentityNotLinked        = errors.New("oauth identity not linked")
	ErrOAuthIdentityAlreadyLinked    = errors.New("oauth identity already linked")
	ErrOAuthProviderAlreadyConnected = errors.New("oauth provider already connected")
	ErrRecentAuthRequired            = errors.New("recent auth required")
	ErrSessionNotActive              = errors.New("session is not active")
	ErrRefreshTokenInvalid           = errors.New("refresh token invalid")
	errRefreshStateChanged           = repository.ErrRefreshTokenStateChanged
	ErrUnsupportedOAuthProvider      = errors.New("unsupported oauth provider")
	ErrForgotPasswordDelivery        = errors.New("forgot password email delivery failed")
	ErrInvalidCurrentPassword        = errors.New("current password is incorrect")
	ErrPasswordlessPasswordUpdate    = errors.New("passwordless account cannot update password")
)

const (
	sessionTokenBytes        = 32
	passwordResetGrantExpiry = 10 * time.Minute
	recentAuthWindow         = 15 * time.Minute
	emailAuthCodeLength      = 8
	emailAuthMaxAttempts     = 5
	// RefreshGraceWindow is how long after its grace timestamp any superseded
	// refresh token still yields an access token without rotating, so
	// concurrent requests from one browser do not sign it out. After it, only
	// the previous token may recover, once and within the recovery window (its
	// response was lost); any other superseded token is reuse.
	RefreshGraceWindow = 30 * time.Second
	// refreshAttempts bounds re-classification when a concurrent request
	// changes the session between the read and the conditional write. Each
	// retry follows another request's committed transition. A current token
	// that loses its rotation is then in its grace window; a previous token
	// that loses its recovery or reuse check was consumed and is in its grace
	// window; a previous token that loses its recovery to a rotation is then
	// reuse, which only a consumption can change, and consumption needs it to
	// be previous. So the third classification never needs to write again.
	refreshAttempts = 3
	// refreshRotationsPerAccessTokenLifetime and refreshRotationAllowance
	// bound how many refresh tokens one session may supersede over its whole
	// life: four rotations per access-token lifetime on average, plus a fixed
	// allowance. A browser refreshes about once per lifetime, so only a client
	// looping on refresh reaches the limit; its session then ends.
	refreshRotationsPerAccessTokenLifetime = 4
	refreshRotationAllowance               = 64
)

const emailAuthCodeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// dummyPasswordHash equalizes bcrypt work for unknown accounts without
// generating another expensive hash on every request. It is public by design
// and is never stored as, or compared as, a real user's credential.
const dummyPasswordHash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy" //nolint:gosec // Public by design; not a credential.

type EmailAuthChallengeStart struct {
	ChallengeID   string
	BrowserSecret string
	ExpiresAt     timestamp.Time
}

type EmailSignInCompletion struct {
	User         *model.User
	SessionStart *SessionStart
}

type PasswordResetStart struct {
	GrantSecret string
	ExpiresAt   timestamp.Time
}

type SessionRequestInfo struct {
	UserAgent string
	IPAddress string
}

// SessionStart carries the credentials for a newly created session. The raw
// refresh token exists only here and in its cookie; the row stores its hash.
type SessionStart struct {
	RefreshToken string
	AccessToken  authtoken.Token
	Session      *model.Session
}

// RefreshResult is the outcome of exchanging a refresh token. RefreshToken is
// empty when a superseded token was presented inside its grace window: the
// browser already holds, or is about to receive, the replacement, so the
// refresh cookie must be left untouched.
type RefreshResult struct {
	AccessToken  authtoken.Token
	RefreshToken string
	Session      *model.Session
}

// LogoutResult reports what logout found. RefreshTokenUnmatched is true when a
// refresh-token cookie was presented, matched no session (as its current or
// any superseded token), and no access token ended a session either; such
// requests are limited per client IP.
type LogoutResult struct {
	RefreshTokenUnmatched bool
}

// RefreshTokenOwner names the session that issued a refresh token. Live is true
// when the token is that session's current or previous token: the refresh
// cookie a browser holding the session has, even after a lost rotation.
type RefreshTokenOwner struct {
	UserID    string
	SessionID string
	Live      bool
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
	authRepository               repository.AuthRepository
	userRepository               repository.UserRepository
	authIdentityRepository       repository.AuthIdentityRepository
	profileRepository            repository.ProfileRepository
	sessionRepository            repository.SessionRepository
	emailAuthChallengeRepository repository.EmailAuthChallengeRepository
	emailService                 authEmailService
	accessTokens                 accessTokenIssuer
	sessionExpiry                time.Duration
	emailTokenExpiry             time.Duration
	maxSupersededRefreshTokens   int
}

type accessTokenIssuer interface {
	Issue(subject, sessionID string, authTime, sessionExpiresAt time.Time) (authtoken.Token, error)
	Lifetime() time.Duration
}

var _ accessTokenIssuer = (*authtoken.Service)(nil)

type authEmailService interface {
	SendPasswordResetCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error
	SendSignInCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error
	SendRecentAuthCodeEmail(ctx context.Context, email, code string, expiry time.Duration) error
	SendEmailChangeCodeEmail(ctx context.Context, newEmail, code, userName string, expiry time.Duration) error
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
	sessionRepository repository.SessionRepository,
	emailAuthChallengeRepository repository.EmailAuthChallengeRepository,
	emailService authEmailService,
	accessTokens accessTokenIssuer,
	sessionExpiry time.Duration,
	emailTokenExpiry time.Duration,
) *AuthService {
	return &AuthService{
		authRepository:               authRepository,
		userRepository:               userRepository,
		authIdentityRepository:       authIdentityRepository,
		profileRepository:            profileRepository,
		sessionRepository:            sessionRepository,
		emailAuthChallengeRepository: emailAuthChallengeRepository,
		emailService:                 emailService,
		accessTokens:                 accessTokens,
		sessionExpiry:                sessionExpiry,
		emailTokenExpiry:             emailTokenExpiry,
		maxSupersededRefreshTokens:   maxSupersededRefreshTokens(sessionExpiry, accessTokens.Lifetime()),
	}
}

// maxSupersededRefreshTokens is the most refresh tokens one session may
// supersede before it ends, which bounds the hashes stored per session.
func maxSupersededRefreshTokens(sessionExpiry, accessTokenLifetime time.Duration) int {
	if accessTokenLifetime <= 0 {
		accessTokenLifetime = time.Minute
	}

	lifetimes := (sessionExpiry + accessTokenLifetime - 1) / accessTokenLifetime

	return int(lifetimes)*refreshRotationsPerAccessTokenLifetime + refreshRotationAllowance
}

func (s *AuthService) Login(ctx context.Context, email, password string) (*model.User, error) {
	email = strings.TrimSpace(strings.ToLower(email))

	user, err := s.userRepository.ByEmail(ctx, email)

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

// ConfirmRecentAuthPassword refreshes recent auth after a password check and
// returns an access token whose auth_time reflects the confirmation.
func (s *AuthService) ConfirmRecentAuthPassword(ctx context.Context, userID, sessionID, password string) (authtoken.Token, error) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return authtoken.Token{}, fmt.Errorf("load recent auth password user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return authtoken.Token{}, ErrPasswordlessAccount
	}

	if err := s.ComparePassword(password, *user.PasswordHash); err != nil {
		return authtoken.Token{}, fmt.Errorf("invalid recent auth password: %w", ErrInvalidCredentials)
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

func (s *AuthService) CreateSession(ctx context.Context, userID string, info SessionRequestInfo) (*SessionStart, error) {
	start, err := s.newSession(userID, info)
	if err != nil {
		return nil, err
	}

	if err := s.sessionRepository.Create(ctx, start.Session); err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}

	return s.withAccessToken(start)
}

//nolint:funcorder // Kept beside CreateSession because both construct the same session state.
func (s *AuthService) newSession(userID string, info SessionRequestInfo) (*SessionStart, error) {
	refreshToken, err := generateSessionToken()
	if err != nil {
		return nil, err
	}

	now := timestamp.Now()

	session := &model.Session{
		ID:                   uuid.New().String(),
		UserID:               userID,
		TokenHash:            hashOpaqueToken(refreshToken),
		UserAgent:            info.UserAgent,
		IPAddress:            info.IPAddress,
		ExpiresAt:            now.Add(s.sessionExpiry),
		CreatedAt:            now,
		LastSeenAt:           now,
		RecentAuthVerifiedAt: now,
	}

	return &SessionStart{RefreshToken: refreshToken, Session: session}, nil
}

// withAccessToken issues the first access token once the session row, and so
// its owner, is persisted.
//
//nolint:funcorder // Kept beside the session constructors it completes.
func (s *AuthService) withAccessToken(start *SessionStart) (*SessionStart, error) {
	token, err := s.issueAccessToken(start.Session)
	if err != nil {
		return nil, err
	}

	start.AccessToken = token

	return start, nil
}

// issueAccessToken signs an access token that expires no later than the
// session. It returns ErrSessionNotActive when the session is about to end.
//
//nolint:funcorder // Kept beside the session constructors it completes.
func (s *AuthService) issueAccessToken(session *model.Session) (authtoken.Token, error) {
	token, err := s.accessTokens.Issue(session.UserID, session.ID, session.RecentAuthVerifiedAt.Time, session.ExpiresAt.Time)
	if errors.Is(err, authtoken.ErrSessionEnded) {
		return authtoken.Token{}, ErrSessionNotActive
	}

	if err != nil {
		return authtoken.Token{}, fmt.Errorf("issue access token: %w", err)
	}

	return token, nil
}

// Refresh exchanges a refresh token for a new access token. Every token a
// session has issued stays recognisable until the session ends. One read
// classifies the presented token, and only the branches that change the
// session open a write transaction:
//
//  1. current: rotate; the result carries a new refresh token. Exactly one of
//     several concurrent callers wins.
//  2. superseded, its grace timestamp at most RefreshGraceWindow ago:
//     concurrent requests from one browser. Issue an access token only; no
//     rotation and no write.
//  3. the previous token (the one presented to obtain the current token, which
//     has therefore never been presented), superseded more than
//     RefreshGraceWindow and at most the recovery window ago: the response
//     carrying the current token was lost. Rotate again from it, retire the
//     undelivered current token, and consume the previous one, which leaves
//     the session without a previous token.
//  4. any other superseded token: reuse. Delete the session.
//  5. unknown, or of an expired or ended session: invalid, with no write.
//
// A write branch is a conditional transition on the classified state; when a
// concurrent request changed that state first, the token is classified again.
// Every failure is ErrRefreshTokenInvalid so callers cannot distinguish
// unknown, expired, and reused tokens.
func (s *AuthService) Refresh(ctx context.Context, refreshToken string) (*RefreshResult, error) {
	if !validOpaqueToken(refreshToken) {
		return nil, ErrRefreshTokenInvalid
	}

	presentedHash := hashOpaqueToken(refreshToken)

	for range refreshAttempts {
		result, err := s.refreshOnce(ctx, presentedHash)
		if !errors.Is(err, errRefreshStateChanged) {
			return result, err
		}
	}

	return nil, fmt.Errorf("refresh token: %w", errRefreshStateChanged)
}

// RefreshRecoveryWindow is how long after its supersession the previous
// refresh token may still recover from a lost response: one access-token
// lifetime plus two grace windows, so a browser whose rotating response was
// lost recovers on its next scheduled refresh even after a grace-window retry.
func (s *AuthService) RefreshRecoveryWindow() time.Duration {
	return s.accessTokens.Lifetime() + 2*RefreshGraceWindow
}

//nolint:funcorder // Kept beside Refresh, whose state machine it implements.
func (s *AuthService) refreshOnce(ctx context.Context, presentedHash string) (*RefreshResult, error) {
	now := timestamp.Now()

	state, err := s.sessionRepository.RefreshTokenState(ctx, presentedHash, now)
	if errors.Is(err, repository.ErrSessionNotFound) {
		return nil, ErrRefreshTokenInvalid
	}

	if err != nil {
		return nil, fmt.Errorf("load refresh token state: %w", err)
	}

	session := state.Session
	graceCutoff := now.Add(-RefreshGraceWindow)
	recoveryCutoff := now.Add(-s.RefreshRecoveryWindow())

	switch {
	case state.Current:
		return s.rotateRefreshToken(ctx, presentedHash, now)
	case !state.GraceAt.Before(graceCutoff.Time):
		token, err := s.issueAccessToken(session)
		if err != nil {
			return nil, refreshIssueError(err)
		}

		return &RefreshResult{AccessToken: token, Session: session}, nil
	case session.PreviousTokenHash != nil && *session.PreviousTokenHash == presentedHash &&
		!state.GraceAt.Before(recoveryCutoff.Time):
		return s.recoverRefreshToken(ctx, session, presentedHash, now, graceCutoff, recoveryCutoff)
	default:
		return nil, s.endSessionAfterReuse(ctx, session, presentedHash, state.GraceAt)
	}
}

//nolint:funcorder // Kept beside Refresh, whose state machine it implements.
func (s *AuthService) rotateRefreshToken(ctx context.Context, presentedHash string, now timestamp.Time) (*RefreshResult, error) {
	nextToken, err := generateSessionToken()
	if err != nil {
		return nil, err
	}

	session, err := s.sessionRepository.RotateRefreshToken(ctx, presentedHash, hashOpaqueToken(nextToken), now, s.maxSupersededRefreshTokens)

	switch {
	case err == nil:
		return s.rotatedRefreshResult(session, nextToken)
	case errors.Is(err, repository.ErrSessionNotFound):
		return nil, errRefreshStateChanged
	case errors.Is(err, repository.ErrRefreshTokenLimitReached):
		slog.WarnContext(ctx, "session reached its refresh-token limit; session ended")

		return nil, ErrRefreshTokenInvalid
	default:
		return nil, fmt.Errorf("rotate refresh token: %w", err)
	}
}

// recoverRefreshToken handles the previous token presented after its grace
// window and within the recovery window: the browser never received the
// current token.
//
//nolint:funcorder // Kept beside Refresh, whose state machine it implements.
func (s *AuthService) recoverRefreshToken(
	ctx context.Context,
	session *model.Session,
	presentedHash string,
	now, graceCutoff, recoveryCutoff timestamp.Time,
) (*RefreshResult, error) {
	nextToken, err := generateSessionToken()
	if err != nil {
		return nil, err
	}

	recovered, err := s.sessionRepository.RecoverRefreshToken(ctx, repository.RefreshTokenRecovery{
		SessionID:       session.ID,
		PreviousHash:    presentedHash,
		UndeliveredHash: session.TokenHash,
		NewHash:         hashOpaqueToken(nextToken),
		Now:             now,
		GraceCutoff:     graceCutoff,
		RecoveryCutoff:  recoveryCutoff,
		MaxSuperseded:   s.maxSupersededRefreshTokens,
	})

	switch {
	case err == nil:
		slog.InfoContext(ctx, "refresh token recovered after an undelivered rotation", "user_id", recovered.UserID, "session_id", recovered.ID)

		return s.rotatedRefreshResult(recovered, nextToken)
	case errors.Is(err, repository.ErrSessionNotFound):
		return nil, errRefreshStateChanged
	case errors.Is(err, repository.ErrRefreshTokenLimitReached):
		slog.WarnContext(ctx, "session reached its refresh-token limit; session ended", "user_id", session.UserID, "session_id", session.ID)

		return nil, ErrRefreshTokenInvalid
	default:
		return nil, fmt.Errorf("recover refresh token: %w", err)
	}
}

//nolint:funcorder // Kept beside Refresh, whose state machine it implements.
func (s *AuthService) endSessionAfterReuse(ctx context.Context, session *model.Session, presentedHash string, graceAt timestamp.Time) error {
	err := s.sessionRepository.EndSessionAfterRefreshTokenReuse(ctx, session.ID, presentedHash, graceAt)

	switch {
	case err == nil:
		slog.WarnContext(ctx, "refresh token reuse detected; session ended", "user_id", session.UserID, "session_id", session.ID)

		return ErrRefreshTokenInvalid
	case errors.Is(err, repository.ErrSessionNotFound):
		return ErrRefreshTokenInvalid
	case errors.Is(err, repository.ErrRefreshTokenStateChanged):
		return errRefreshStateChanged
	default:
		return fmt.Errorf("end session after refresh token reuse: %w", err)
	}
}

//nolint:funcorder // Kept beside Refresh, whose state machine it implements.
func (s *AuthService) rotatedRefreshResult(session *model.Session, refreshToken string) (*RefreshResult, error) {
	token, err := s.issueAccessToken(session)
	if err != nil {
		return nil, refreshIssueError(err)
	}

	return &RefreshResult{AccessToken: token, RefreshToken: refreshToken, Session: session}, nil
}

func refreshIssueError(err error) error {
	if errors.Is(err, ErrSessionNotActive) {
		return ErrRefreshTokenInvalid
	}

	return err
}

// Logout ends the caller's session from whichever credential it holds: the
// session that issued refreshToken, whether that token is current or
// superseded, and the session named by a verified access token. A session ID
// alone never ends a session. It is not an error when nothing matches; the
// result reports a presented refresh token that matched no session when the
// request ended no session at all, which the route limits per client IP.
func (s *AuthService) Logout(ctx context.Context, userID, sessionID, refreshToken string) (LogoutResult, error) {
	var result LogoutResult

	// The refresh cookie goes first: in an ordinary logout it names the same
	// session as the access token, and deleting that session by the access
	// token first would make the cookie look like one that matches nothing.
	if refreshToken != "" {
		unmatched, err := s.logoutByRefreshToken(ctx, refreshToken)
		if err != nil {
			return result, err
		}

		result.RefreshTokenUnmatched = unmatched
	}

	if userID != "" && sessionID != "" {
		err := s.sessionRepository.DeleteByIDAndUser(ctx, sessionID, userID)

		switch {
		case err == nil:
			// The access token ended a session, so this logout did its job.
			result.RefreshTokenUnmatched = false
		case !errors.Is(err, repository.ErrSessionNotFound):
			return result, fmt.Errorf("delete logout session: %w", err)
		}
	}

	return result, nil
}

// logoutByRefreshToken ends the session that issued refreshToken and reports
// whether the token matched no session.
//
//nolint:funcorder // Kept beside Logout, which it completes.
func (s *AuthService) logoutByRefreshToken(ctx context.Context, refreshToken string) (bool, error) {
	if !validOpaqueToken(refreshToken) {
		return true, nil
	}

	err := s.sessionRepository.DeleteByAnyRefreshTokenHash(ctx, hashOpaqueToken(refreshToken))

	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, repository.ErrSessionNotFound):
		return true, nil
	default:
		return false, fmt.Errorf("delete logout session by refresh token: %w", err)
	}
}

// RefreshTokenOwner reports which unexpired session issued refreshToken, as its
// current, previous, or any superseded token, without changing anything. It
// returns ErrRefreshTokenInvalid when the token matches no unexpired session.
// Callers use it to bind a browser to a session, never to authenticate a
// request: only a Live token proves the browser holds that session.
func (s *AuthService) RefreshTokenOwner(ctx context.Context, refreshToken string) (RefreshTokenOwner, error) {
	if !validOpaqueToken(refreshToken) {
		return RefreshTokenOwner{}, ErrRefreshTokenInvalid
	}

	presentedHash := hashOpaqueToken(refreshToken)

	state, err := s.sessionRepository.RefreshTokenState(ctx, presentedHash, timestamp.Now())
	if errors.Is(err, repository.ErrSessionNotFound) {
		return RefreshTokenOwner{}, ErrRefreshTokenInvalid
	}

	if err != nil {
		return RefreshTokenOwner{}, fmt.Errorf("load refresh token owner: %w", err)
	}

	session := state.Session
	previous := session.PreviousTokenHash != nil && *session.PreviousTokenHash == presentedHash

	return RefreshTokenOwner{
		UserID:    session.UserID,
		SessionID: session.ID,
		Live:      state.Current || previous,
	}, nil
}

// CurrentSession reads the active session row behind an access token. It
// returns ErrSessionNotActive when the row is gone, expired, or not the user's.
func (s *AuthService) CurrentSession(ctx context.Context, userID, sessionID string) (*model.Session, error) {
	if userID == "" || sessionID == "" {
		return nil, ErrSessionNotActive
	}

	session, err := s.sessionRepository.ActiveByIDAndUser(ctx, sessionID, userID, timestamp.Now())
	if errors.Is(err, repository.ErrSessionNotFound) {
		return nil, ErrSessionNotActive
	}

	if err != nil {
		return nil, fmt.Errorf("load current session: %w", err)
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

func validOpaqueToken(token string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(token)

	return err == nil && len(decoded) == sessionTokenBytes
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

func hashEmailAuthCode(browserSecret, code string) string {
	hash := hmac.New(sha256.New, []byte(browserSecret))
	_, _ = hash.Write([]byte(code))

	return hex.EncodeToString(hash.Sum(nil))
}

func (s *AuthService) RequestEmailChange(ctx context.Context, userID, sessionID, newEmail string) (*EmailAuthChallengeStart, error) {
	code, err := generateEmailAuthCode()
	if err != nil {
		return nil, err
	}

	now := timestamp.Now()
	expiresAt := now.Add(s.emailTokenExpiry)

	browserSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate email change browser secret: %w", err)
	}

	challenge := &model.EmailAuthChallenge{
		ID:                uuid.New().String(),
		Email:             newEmail,
		Purpose:           model.EmailAuthChallengePurposeEmailChange,
		BrowserSecretHash: hashOpaqueToken(browserSecret),
		CodeHash:          hashEmailAuthCode(browserSecret, code),
		ExpiresAt:         expiresAt,
		CreatedAt:         now,
	}

	request, err := s.authRepository.RequestEmailChange(
		ctx, userID, sessionID, challenge,
	)
	switch {
	case err == nil:
		// Continue to side effects after the DB state commits.
	case errors.Is(err, repository.ErrEmailAlreadySet):
		return nil, ErrEmailAlreadySet
	case errors.Is(err, repository.ErrDuplicateEmail):
		return nil, fmt.Errorf("email already in use: %w", ErrEmailAlreadyExists)
	default:
		return nil, fmt.Errorf("request email change: %w", err)
	}

	err = s.emailService.SendEmailChangeCodeEmail(ctx, newEmail, formatEmailAuthCode(code), request.DisplayName, s.emailTokenExpiry)
	if err != nil {
		return nil, fmt.Errorf("failed to send email change code: %w", err)
	}

	err = s.emailService.SendEmailChangeNotification(ctx, request.OldEmail, newEmail, request.DisplayName)
	if err != nil {
		// Log error but don't fail the request
		slog.WarnContext(ctx, "failed to send email change notification", "error", err, "user_id", userID)
	}

	return &EmailAuthChallengeStart{ChallengeID: challenge.ID, BrowserSecret: browserSecret, ExpiresAt: expiresAt}, nil
}

func (s *AuthService) CompleteEmailChange(
	ctx context.Context,
	challengeID, browserSecret, code, userID, sessionID string,
) (*model.User, error) {
	user, err := s.authRepository.CompleteEmailChange(
		ctx,
		challengeID,
		hashOpaqueToken(browserSecret),
		hashEmailAuthCode(browserSecret, code),
		userID,
		sessionID,
		emailAuthMaxAttempts,
		timestamp.Now(),
	)
	switch {
	case err == nil:
		return user, nil
	case errors.Is(err, repository.ErrEmailAuthCodeInvalid):
		return nil, ErrEmailAuthCodeInvalid
	case errors.Is(err, repository.ErrEmailAuthChallengeNotFound):
		return nil, ErrEmailAuthChallengeInvalid
	case errors.Is(err, repository.ErrPendingEmailMissing):
		return nil, ErrPendingEmailMissing
	case errors.Is(err, repository.ErrPendingEmailMismatch):
		return nil, ErrPendingEmailMismatch
	case errors.Is(err, repository.ErrDuplicateEmail):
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

	if _, err := s.authRepository.SetPasswordIfUnsetAndInvalidateRecovery(ctx, userID, hashedPassword); err != nil {
		if errors.Is(err, repository.ErrPasswordAlreadySet) {
			return ErrPasswordAlreadySet
		}

		return fmt.Errorf("failed to set password: %w", err)
	}

	slog.InfoContext(ctx, "password set for passwordless account", "user_id", userID)

	return nil
}

func (s *AuthService) RemovePassword(ctx context.Context, userID string) (*model.User, error) {
	user, err := s.authRepository.RemovePasswordIfSetAndInvalidateRecovery(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrPasswordNotSet) {
			return nil, ErrAlreadyPasswordless
		}

		return nil, fmt.Errorf("failed to remove password: %w", err)
	}

	slog.InfoContext(ctx, "password removed, account is now passwordless", "user_id", userID)

	return user, nil
}

// UpdatePassword changes a configured password after checking the current
// one. It requires the caller's own session row, and replaces that session
// with a new one (new ID and refresh chain) while deleting every other session
// of the user, all in one transaction, so a revoked but unexpired access token
// cannot change the password and nobody sharing the old refresh chain survives
// the change. The returned start carries the new session's cookies.
func (s *AuthService) UpdatePassword(
	ctx context.Context,
	userID, currentSessionID, currentPassword, newPassword string,
) (*SessionStart, error) {
	// Check the session before the password, so a revoked session's access
	// token cannot learn whether a guessed password is right.
	if _, err := s.CurrentSession(ctx, userID, currentSessionID); err != nil {
		return nil, err
	}

	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return nil, ErrPasswordlessPasswordUpdate
	}

	err = bcrypt.CompareHashAndPassword([]byte(*user.PasswordHash), []byte(currentPassword))
	if err != nil {
		return nil, ErrInvalidCurrentPassword
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("failed to hash password: %w", err)
	}

	refreshToken, err := generateSessionToken()
	if err != nil {
		return nil, err
	}

	session, err := s.authRepository.UpdatePasswordAndReplaceSession(ctx, repository.PasswordChange{
		UserID:               userID,
		CurrentSessionID:     currentSessionID,
		ExpectedPasswordHash: *user.PasswordHash,
		NewPasswordHash:      string(hashedPassword),
		ReplacementID:        uuid.New().String(),
		ReplacementTokenHash: hashOpaqueToken(refreshToken),
		Now:                  timestamp.Now(),
	})

	switch {
	case errors.Is(err, repository.ErrPasswordStateChanged):
		return nil, ErrInvalidCurrentPassword
	case errors.Is(err, repository.ErrSessionNotFound):
		return nil, ErrSessionNotActive
	case err != nil:
		return nil, fmt.Errorf("failed to update password: %w", err)
	}

	slog.InfoContext(ctx, "password changed; sessions replaced", "user_id", userID, "session_id", session.ID)

	return s.withAccessToken(&SessionStart{RefreshToken: refreshToken, Session: session})
}

// StartEmailSignIn creates a browser-bound challenge without provisioning an
// account. Unknown emails become users only after a valid code is consumed.
func (s *AuthService) StartEmailSignIn(ctx context.Context, email string) (*EmailAuthChallengeStart, error) {
	var userID *string

	user, err := s.userRepository.ByEmail(ctx, email)
	switch {
	case err == nil:
		userID = &user.ID
	case errors.Is(err, repository.ErrUserNotFound):
		// Leave userID nil. Valid code verification provisions an account if
		// the email is still unclaimed at that time.
	default:
		return nil, fmt.Errorf("lookup email-code owner: %w", err)
	}

	code, err := generateEmailAuthCode()
	if err != nil {
		return nil, err
	}

	expiresAt := timestamp.Now().Add(s.emailTokenExpiry)

	browserSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate email challenge browser secret: %w", err)
	}

	challenge := &model.EmailAuthChallenge{
		UserID:            userID,
		Email:             email,
		Purpose:           model.EmailAuthChallengePurposeSignIn,
		BrowserSecretHash: hashOpaqueToken(browserSecret),
		CodeHash:          hashEmailAuthCode(browserSecret, code),
		ExpiresAt:         expiresAt,
	}
	if err := s.emailAuthChallengeRepository.Create(ctx, challenge); err != nil {
		if !errors.Is(err, repository.ErrEmailAuthChallengeOwnerChanged) {
			return nil, fmt.Errorf("create email sign-in challenge: %w", err)
		}

		// The requested address moved away from the initially observed owner.
		// Preserve sign-up semantics without allowing the challenge to authenticate
		// that former owner.
		challenge.ID = ""
		challenge.UserID = nil

		if err := s.emailAuthChallengeRepository.Create(ctx, challenge); err != nil {
			return nil, fmt.Errorf("create unbound email sign-in challenge: %w", err)
		}
	}

	if err := s.emailService.SendSignInCodeEmail(ctx, email, formatEmailAuthCode(code), s.emailTokenExpiry); err != nil {
		slog.ErrorContext(ctx, "failed to send sign-in code email", "error", err, "email", email)

		return nil, fmt.Errorf("send sign-in code email: %w", err)
	}

	slog.InfoContext(ctx, "sign-in code sent", "email", email, "email_challenge_id", challenge.ID)

	return &EmailAuthChallengeStart{
		ChallengeID:   challenge.ID,
		BrowserSecret: browserSecret,
		ExpiresAt:     expiresAt,
	}, nil
}

func (s *AuthService) StartRecentEmailAuth(ctx context.Context, userID, sessionID string) (*EmailAuthChallengeStart, error) {
	user, err := s.userRepository.ByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load recent email auth user: %w", err)
	}

	code, err := generateEmailAuthCode()
	if err != nil {
		return nil, err
	}

	expiresAt := timestamp.Now().Add(s.emailTokenExpiry)

	browserSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate recent email auth browser secret: %w", err)
	}

	challenge := &model.EmailAuthChallenge{
		UserID:            &user.ID,
		SessionID:         &sessionID,
		Email:             user.Email,
		Purpose:           model.EmailAuthChallengePurposeRecentAuth,
		BrowserSecretHash: hashOpaqueToken(browserSecret),
		CodeHash:          hashEmailAuthCode(browserSecret, code),
		ExpiresAt:         expiresAt,
	}
	if err := s.emailAuthChallengeRepository.Create(ctx, challenge); err != nil {
		return nil, fmt.Errorf("create recent email auth challenge: %w", err)
	}

	if err := s.emailService.SendRecentAuthCodeEmail(ctx, challenge.Email, formatEmailAuthCode(code), s.emailTokenExpiry); err != nil {
		return nil, fmt.Errorf("send recent auth code email: %w", err)
	}

	slog.InfoContext(ctx, "recent auth code sent", "user_id", user.ID, "email_challenge_id", challenge.ID)

	return &EmailAuthChallengeStart{
		ChallengeID:   challenge.ID,
		BrowserSecret: browserSecret,
		ExpiresAt:     expiresAt,
	}, nil
}

func (s *AuthService) StartPasswordReset(ctx context.Context, email string) (*EmailAuthChallengeStart, error) {
	code, err := generateEmailAuthCode()
	if err != nil {
		return nil, err
	}

	browserSecret, err := generateSessionToken()
	if err != nil {
		return nil, fmt.Errorf("generate password reset browser secret: %w", err)
	}

	now := timestamp.Now()
	expiresAt := now.Add(s.emailTokenExpiry)
	challenge := &model.EmailAuthChallenge{
		ID:                uuid.New().String(),
		Email:             email,
		Purpose:           model.EmailAuthChallengePurposePasswordReset,
		BrowserSecretHash: hashOpaqueToken(browserSecret),
		CodeHash:          hashEmailAuthCode(browserSecret, code),
		ExpiresAt:         expiresAt,
		CreatedAt:         now,
	}
	start := &EmailAuthChallengeStart{ChallengeID: challenge.ID, BrowserSecret: browserSecret, ExpiresAt: expiresAt}

	err = s.authRepository.CreatePasswordResetChallenge(ctx, email, challenge)
	// Spend the same password-hash cost for every syntactically valid request.
	_ = s.ComparePassword("forgot-password-probe", dummyPasswordHash)

	if err != nil {
		if errors.Is(err, repository.ErrUserNotFound) || errors.Is(err, repository.ErrPasswordNotSet) {
			return start, nil
		}

		return nil, fmt.Errorf("create password reset challenge: %w", err)
	}

	err = s.emailService.SendPasswordResetCodeEmail(ctx, email, formatEmailAuthCode(code), s.emailTokenExpiry)
	if err != nil {
		slog.ErrorContext(ctx, "failed to send password reset code", "error", err)

		return start, fmt.Errorf("%w: %w", ErrForgotPasswordDelivery, err)
	}

	slog.InfoContext(ctx, "password reset code sent", "email", email, "email_challenge_id", challenge.ID)

	return start, nil
}

func (s *AuthService) CompleteEmailSignIn(
	ctx context.Context,
	challengeID, browserSecret, code string,
	info SessionRequestInfo,
) (*EmailSignInCompletion, error) {
	now := timestamp.Now()
	userID := uuid.New().String()
	user := &model.User{
		ID:        userID,
		CreatedAt: now,
	}
	profile := &model.Profile{
		ID:        uuid.New().String(),
		UserID:    userID,
		Name:      "",
		CreatedAt: now,
		UpdatedAt: now,
	}
	subscription := newFreeSubscription(userID, now)

	sessionStart, err := s.newSession("", info)
	if err != nil {
		return nil, err
	}

	authenticated, err := s.authRepository.CompleteEmailSignIn(
		ctx,
		challengeID,
		hashOpaqueToken(browserSecret),
		hashEmailAuthCode(browserSecret, code),
		emailAuthMaxAttempts,
		user,
		profile,
		subscription,
		sessionStart.Session,
		now,
	)
	if errors.Is(err, repository.ErrDuplicateEmail) {
		authenticated, err = s.authRepository.CompleteEmailSignIn(
			ctx,
			challengeID,
			hashOpaqueToken(browserSecret),
			hashEmailAuthCode(browserSecret, code),
			emailAuthMaxAttempts,
			user,
			profile,
			subscription,
			sessionStart.Session,
			now,
		)
	}

	if err != nil {
		switch {
		case errors.Is(err, repository.ErrEmailAuthCodeInvalid):
			return nil, ErrEmailAuthCodeInvalid
		case errors.Is(err, repository.ErrEmailAuthChallengeNotFound):
			return nil, ErrEmailAuthChallengeInvalid
		}

		return nil, fmt.Errorf("complete email sign-in: %w", err)
	}

	slog.InfoContext(ctx, "user authenticated via email code", "user_id", authenticated.ID, "email", authenticated.Email)

	sessionStart, err = s.withAccessToken(sessionStart)
	if err != nil {
		return nil, err
	}

	return &EmailSignInCompletion{User: authenticated, SessionStart: sessionStart}, nil
}

// CompleteRecentEmailAuth confirms recent auth with a session-bound email code
// and returns an access token whose auth_time reflects the confirmation.
func (s *AuthService) CompleteRecentEmailAuth(ctx context.Context, challengeID, browserSecret, code, userID, sessionID string) (authtoken.Token, error) {
	verifiedAt := timestamp.Now()

	session, err := s.authRepository.CompleteRecentEmailAuth(
		ctx,
		challengeID,
		hashOpaqueToken(browserSecret),
		hashEmailAuthCode(browserSecret, code),
		userID,
		sessionID,
		emailAuthMaxAttempts,
		verifiedAt,
	)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrEmailAuthCodeInvalid):
			return authtoken.Token{}, ErrEmailAuthCodeInvalid
		case errors.Is(err, repository.ErrEmailAuthChallengeNotFound):
			return authtoken.Token{}, ErrEmailAuthChallengeInvalid
		default:
			return authtoken.Token{}, fmt.Errorf("complete recent email auth: %w", err)
		}
	}

	slog.InfoContext(ctx, "recent auth confirmed via email code", "user_id", userID)

	return s.issueAccessToken(session)
}

func generateEmailAuthCode() (string, error) {
	bytes := make([]byte, emailAuthCodeLength)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate email authentication code: %w", err)
	}

	code := make([]byte, emailAuthCodeLength)
	for index, value := range bytes {
		code[index] = emailAuthCodeAlphabet[int(value)&(len(emailAuthCodeAlphabet)-1)]
	}

	return string(code), nil
}

func formatEmailAuthCode(code string) string {
	return code[:4] + "-" + code[4:]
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
		ID:        userID,
		Email:     input.ProviderEmail,
		CreatedAt: now,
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
		ID:              uuid.New().String(),
		UserID:          userID,
		Provider:        input.Provider,
		ProviderSubject: input.ProviderSubject,
		ProviderEmail:   input.ProviderEmail,
		CreatedAt:       now,
		UpdatedAt:       now,
		LastUsedAt:      &now,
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
	if err := validateOAuthIdentityForCreateOrLink(input); err != nil {
		return err
	}

	if err := s.RequireRecentAuth(ctx, userID, sessionID); err != nil {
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
		ID:              uuid.New().String(),
		UserID:          userID,
		Provider:        input.Provider,
		ProviderSubject: input.ProviderSubject,
		ProviderEmail:   input.ProviderEmail,
		CreatedAt:       now,
		UpdatedAt:       now,
		LastUsedAt:      &now,
	}

	if err := s.authRepository.ConnectOAuthIdentity(ctx, identity); err != nil {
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

// CompleteRecentAuthOAuth confirms recent auth with an already-connected OAuth
// identity and returns an access token whose auth_time reflects it.
func (s *AuthService) CompleteRecentAuthOAuth(ctx context.Context, userID, sessionID string, input OAuthIdentityInput) (authtoken.Token, error) {
	if err := validateOAuthIdentityForExistingUse(input); err != nil {
		return authtoken.Token{}, err
	}

	identity, err := s.authIdentityRepository.ByProviderSubject(ctx, input.Provider, input.ProviderSubject)
	switch {
	case err == nil && identity.UserID != userID:
		return authtoken.Token{}, ErrOAuthIdentityNotLinked
	case errors.Is(err, repository.ErrAuthIdentityNotFound):
		return authtoken.Token{}, ErrOAuthIdentityNotLinked
	case err != nil:
		return authtoken.Token{}, fmt.Errorf("load recent auth oauth identity by subject: %w", err)
	}

	now := timestamp.Now()
	if err := s.markOAuthIdentityUsed(ctx, identity, input, now); err != nil {
		return authtoken.Token{}, fmt.Errorf("mark recent auth oauth identity used: %w", err)
	}

	token, err := s.refreshRecentAuth(ctx, userID, sessionID)
	if err != nil {
		return authtoken.Token{}, fmt.Errorf("refresh recent auth after oauth: %w", err)
	}

	slog.InfoContext(ctx, "recent auth confirmed via oauth", "user_id", userID, "provider", input.Provider)

	return token, nil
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
		EmailCode: model.EmailCodeSignInMethod{
			Email: user.Email,
		},
		OAuthIdentities: identities,
	}, nil
}

// RequireRecentAuth reads the session row, so a revoked session fails at once.
// It returns ErrSessionNotActive when the row is gone and ErrRecentAuthRequired
// when the last confirmation is older than the recent-auth window.
func (s *AuthService) RequireRecentAuth(ctx context.Context, userID, sessionID string) error {
	if ctxkeys.Get(ctx, ctxkeys.RecentAuthVerified) {
		return nil
	}

	session, err := s.CurrentSession(ctx, userID, sessionID)
	if err != nil {
		return err
	}

	if !s.RecentAuthStateOf(session).Verified {
		return ErrRecentAuthRequired
	}

	return nil
}

// RecentAuthStateOf reports recent-auth freshness from an already-read row.
func (s *AuthService) RecentAuthStateOf(session *model.Session) *model.RecentAuthState {
	expiresAt := session.RecentAuthVerifiedAt.Add(recentAuthWindow)

	return &model.RecentAuthState{
		Verified:  timestamp.Now().Before(expiresAt.Time),
		ExpiresAt: &expiresAt,
	}
}

//nolint:funcorder // Shared recent-auth mutation helper stays next to recent-auth readers.
func (s *AuthService) refreshRecentAuth(ctx context.Context, userID, sessionID string) (authtoken.Token, error) {
	session, err := s.sessionRepository.UpdateRecentAuthVerifiedAt(ctx, sessionID, userID, timestamp.Now())
	if err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return authtoken.Token{}, ErrSessionNotActive
		}

		return authtoken.Token{}, fmt.Errorf("update recent auth verified at: %w", err)
	}

	return s.issueAccessToken(session)
}

//nolint:funcorder // OAuth helpers stay beside the OAuth workflows they support.
func (s *AuthService) markOAuthIdentityUsed(ctx context.Context, identity *model.AuthIdentity, input OAuthIdentityInput, now timestamp.Time) error {
	verifiedProviderEmail := ""
	if input.ProviderEmailVerified {
		verifiedProviderEmail = input.ProviderEmail
	}

	if err := s.authRepository.MarkOAuthIdentityUsed(ctx, identity.ID, identity.UserID, verifiedProviderEmail, now); err != nil {
		return fmt.Errorf("mark oauth identity used: %w", err)
	}

	return nil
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

	if err := s.emailService.SendOAuthIdentityConnectedEmail(ctx, user.Email, string(provider), providerEmail, displayName); err != nil {
		slog.WarnContext(ctx, "failed to send oauth identity connected notification", "error", err, "user_id", userID, "provider", provider)
	}
}

//nolint:funcorder // Notification helpers stay beside auth-method guards.
func (s *AuthService) notifyOAuthIdentityDisconnected(ctx context.Context, userID string, provider model.OAuthProvider, providerEmail string) {
	user, displayName, ok := s.notificationUser(ctx, userID)
	if !ok {
		return
	}

	if err := s.emailService.SendOAuthIdentityDisconnectedEmail(ctx, user.Email, string(provider), providerEmail, displayName); err != nil {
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

func (s *AuthService) CompletePasswordResetChallenge(
	ctx context.Context,
	challengeID, browserSecret, code string,
) (*PasswordResetStart, error) {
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

	if err := s.authRepository.CompletePasswordResetChallenge(
		ctx,
		challengeID,
		hashOpaqueToken(browserSecret),
		hashEmailAuthCode(browserSecret, code),
		emailAuthMaxAttempts,
		grant,
		grant.CreatedAt,
	); err != nil {
		switch {
		case errors.Is(err, repository.ErrEmailAuthCodeInvalid):
			return nil, ErrEmailAuthCodeInvalid
		case errors.Is(err, repository.ErrEmailAuthChallengeNotFound):
			return nil, ErrEmailAuthChallengeInvalid
		}

		return nil, fmt.Errorf("complete password reset challenge: %w", err)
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

	sessionStart, err = s.withAccessToken(sessionStart)
	if err != nil {
		return nil, err
	}

	return &PasswordResetCompletion{UserID: userID, SessionStart: sessionStart}, nil
}
