package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func (s *Service) CreateSession(ctx context.Context, userID string, info SessionRequestInfo) (*SessionStart, error) {
	start, err := s.newSession(userID, info)
	if err != nil {
		return nil, err
	}

	if err := s.sessionRepository.Create(ctx, start.Session); err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}

	return s.withAccessToken(start)
}

// Logout ends the caller's session from whichever credential it holds: the
// session that issued refreshToken, whether that token is current or
// superseded, and the session named by a verified access token. A session ID
// alone never ends a session. It is not an error when nothing matches; the
// result reports a presented refresh token that matched no session when the
// request ended no session at all, which the route limits per client IP.
func (s *Service) Logout(ctx context.Context, userID, sessionID, refreshToken string) (LogoutResult, error) {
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
		case !errors.Is(err, store.ErrSessionNotFound):
			return result, fmt.Errorf("delete logout session: %w", err)
		}
	}

	return result, nil
}

// logoutByRefreshToken ends the session that issued refreshToken and reports
// whether the token matched no session.
func (s *Service) logoutByRefreshToken(ctx context.Context, refreshToken string) (bool, error) {
	if !validOpaqueToken(refreshToken) {
		return true, nil
	}

	err := s.sessionRepository.DeleteByAnyRefreshTokenHash(ctx, hashOpaqueToken(refreshToken))

	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, store.ErrSessionNotFound):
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
func (s *Service) RefreshTokenOwner(ctx context.Context, refreshToken string) (RefreshTokenOwner, error) {
	if !validOpaqueToken(refreshToken) {
		return RefreshTokenOwner{}, ErrRefreshTokenInvalid
	}

	presentedHash := hashOpaqueToken(refreshToken)

	state, err := s.sessionRepository.RefreshTokenState(ctx, presentedHash, timestamp.Now())
	if errors.Is(err, store.ErrSessionNotFound) {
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
func (s *Service) CurrentSession(ctx context.Context, userID, sessionID string) (*model.Session, error) {
	if userID == "" || sessionID == "" {
		return nil, ErrSessionNotActive
	}

	session, err := s.sessionRepository.ActiveByIDAndUser(ctx, sessionID, userID, timestamp.Now())
	if errors.Is(err, store.ErrSessionNotFound) {
		return nil, ErrSessionNotActive
	}

	if err != nil {
		return nil, fmt.Errorf("load current session: %w", err)
	}

	return session, nil
}

func (s *Service) ListUserSessions(ctx context.Context, userID string) ([]*model.Session, error) {
	sessions, err := s.sessionRepository.ListActiveByUser(ctx, userID, timestamp.Now())
	if err != nil {
		return nil, fmt.Errorf("list user sessions: %w", err)
	}

	return sessions, nil
}

func (s *Service) DeleteUserSession(ctx context.Context, userID, sessionID string) error {
	if err := s.sessionRepository.DeleteByIDAndUser(ctx, sessionID, userID); err != nil {
		if errors.Is(err, store.ErrSessionNotFound) {
			return store.ErrSessionNotFound
		}

		return fmt.Errorf("delete user session: %w", err)
	}

	slog.InfoContext(ctx, "session revoked", "user_id", userID, "target_session_id", sessionID)

	return nil
}
