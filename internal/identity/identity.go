// Package identity is the identity service: sign-in, credentials, sessions,
// refresh tokens, recent auth, and the identity half of the account lifecycle.
// It is the only code that uses identity storage (internal/identity/store).
//
// Product code reaches identity only through interfaces it declares itself,
// and identity reaches product work only through the accountProducts
// interface declared here; internal/app wires both. Where one change spans
// identity and product rows atomically, identity owns the transaction and runs
// product work inside it as a TxHook.
package identity

import (
	"context"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// TxHook is product work that identity runs inside one of its own
// transactions, so a change spanning identity and product rows commits or
// rolls back as one. An error from RunInTx rolls the transaction back and is
// returned wrapped, so errors.Is still matches its sentinels.
type TxHook = store.TxHook

// Identity storage sentinels that callers match with errors.Is.
var (
	ErrUserNotFound    = store.ErrUserNotFound
	ErrSessionNotFound = store.ErrSessionNotFound
)

var (
	ErrInvalidCredentials        = errors.New("invalid email or password")
	ErrEmailAlreadyExists        = errors.New("email already exists")
	ErrEmailAlreadySet           = errors.New("email already set")
	ErrEmailNotVerified          = errors.New("email not verified")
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
	errRefreshStateChanged           = store.ErrRefreshTokenStateChanged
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

// Service is the identity service: sign-in, credentials, sessions, refresh
// tokens, recent auth, and the identity half of the account lifecycle.
type Service struct {
	authRepository               store.AuthRepository
	userRepository               store.UserRepository
	authIdentityRepository       store.AuthIdentityRepository
	sessionRepository            store.SessionRepository
	emailAuthChallengeRepository store.EmailAuthChallengeRepository
	products                     accountProducts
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

// accountProducts is the product work identity workflows need, implemented by
// product code and wired in internal/app. The methods taking a transaction run
// inside an identity transaction, so their writes commit or roll back with it.
type accountProducts interface {
	// ProvisionAccount inserts the product rows every new account has inside
	// the identity transaction that inserts the user.
	ProvisionAccount(ctx context.Context, tx *sqlx.Tx, userID string, now timestamp.Time) error
	// EmailChangeDisplayName loads the greeting name for email-change
	// messages inside the identity transaction that records the request.
	EmailChangeDisplayName(ctx context.Context, tx *sqlx.Tx, userID string) (string, error)
	// ProfileName reads the account's profile name for auth notifications.
	ProfileName(ctx context.Context, userID string) (string, error)
}

func NewService(
	authRepository store.AuthRepository,
	userRepository store.UserRepository,
	authIdentityRepository store.AuthIdentityRepository,
	sessionRepository store.SessionRepository,
	emailAuthChallengeRepository store.EmailAuthChallengeRepository,
	products accountProducts,
	emailService authEmailService,
	accessTokens accessTokenIssuer,
	sessionExpiry time.Duration,
	emailTokenExpiry time.Duration,
) *Service {
	return &Service{
		authRepository:               authRepository,
		userRepository:               userRepository,
		authIdentityRepository:       authIdentityRepository,
		sessionRepository:            sessionRepository,
		emailAuthChallengeRepository: emailAuthChallengeRepository,
		products:                     products,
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

// txHookFunc runs product work inside an identity transaction.
type txHookFunc func(ctx context.Context, tx *sqlx.Tx) error

func (f txHookFunc) RunInTx(ctx context.Context, tx *sqlx.Tx) error {
	return f(ctx, tx)
}
