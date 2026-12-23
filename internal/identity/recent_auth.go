package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// ConfirmRecentAuthPassword refreshes recent auth after a password check and
// returns an access token whose auth_time reflects the confirmation.
func (s *Service) ConfirmRecentAuthPassword(ctx context.Context, userID, sessionID, password string) (authtoken.Token, error) {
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

func (s *Service) StartRecentEmailAuth(ctx context.Context, userID, sessionID string) (*EmailAuthChallengeStart, error) {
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

// CompleteRecentEmailAuth confirms recent auth with a session-bound email code
// and returns an access token whose auth_time reflects the confirmation.
func (s *Service) CompleteRecentEmailAuth(ctx context.Context, challengeID, browserSecret, code, userID, sessionID string) (authtoken.Token, error) {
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
		recordCodeRefusal(ctx, err, challengeID, model.EmailAuthChallengePurposeRecentAuth)

		switch {
		case errors.Is(err, store.ErrEmailAuthCodeInvalid):
			return authtoken.Token{}, ErrEmailAuthCodeInvalid
		case errors.Is(err, store.ErrEmailAuthChallengeNotFound):
			return authtoken.Token{}, ErrEmailAuthChallengeInvalid
		default:
			return authtoken.Token{}, fmt.Errorf("complete recent email auth: %w", err)
		}
	}

	slog.InfoContext(ctx, "recent auth confirmed via email code", "user_id", userID)

	return s.issueAccessToken(session)
}

func (s *Service) StartRecentAuthOAuth(ctx context.Context, userID string, provider model.OAuthProvider) error {
	if _, err := s.authIdentityRepository.ByUserProvider(ctx, userID, provider); err != nil {
		if errors.Is(err, store.ErrAuthIdentityNotFound) {
			return ErrOAuthIdentityNotLinked
		}

		return fmt.Errorf("load recent auth oauth identity: %w", err)
	}

	return nil
}

// CompleteRecentAuthOAuth confirms recent auth with an already-connected OAuth
// identity and returns an access token whose auth_time reflects it.
func (s *Service) CompleteRecentAuthOAuth(ctx context.Context, userID, sessionID string, input OAuthIdentityInput) (authtoken.Token, error) {
	if err := validateOAuthIdentityForExistingUse(input); err != nil {
		return authtoken.Token{}, err
	}

	identity, err := s.authIdentityRepository.ByProviderSubject(ctx, input.Provider, input.ProviderSubject)
	switch {
	case err == nil && identity.UserID != userID:
		return authtoken.Token{}, ErrOAuthIdentityNotLinked
	case errors.Is(err, store.ErrAuthIdentityNotFound):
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

// RequireRecentAuth reads the session row, so a revoked session fails at once.
// It returns ErrSessionNotActive when the row is gone and ErrRecentAuthRequired
// when the last confirmation is older than the recent-auth window.
func (s *Service) RequireRecentAuth(ctx context.Context, userID, sessionID string) error {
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
func (s *Service) RecentAuthStateOf(session *model.Session) *model.RecentAuthState {
	expiresAt := session.RecentAuthVerifiedAt.Add(recentAuthWindow)

	return &model.RecentAuthState{
		Verified:  timestamp.Now().Before(expiresAt.Time),
		ExpiresAt: &expiresAt,
	}
}

func (s *Service) refreshRecentAuth(ctx context.Context, userID, sessionID string) (authtoken.Token, error) {
	session, err := s.sessionRepository.UpdateRecentAuthVerifiedAt(ctx, sessionID, userID, timestamp.Now())
	if err != nil {
		if errors.Is(err, store.ErrSessionNotFound) {
			return authtoken.Token{}, ErrSessionNotActive
		}

		return authtoken.Token{}, fmt.Errorf("update recent auth verified at: %w", err)
	}

	return s.issueAccessToken(session)
}
