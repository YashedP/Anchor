package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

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
func (s *Service) Refresh(ctx context.Context, refreshToken string) (*RefreshResult, error) {
	if !validOpaqueToken(refreshToken) {
		decision.Record(ctx, decision.New(decision.CredentialRejected, "refresh_token_malformed"))

		return nil, ErrRefreshTokenInvalid
	}

	presentedHash := hashOpaqueToken(refreshToken)

	for attempt := range refreshAttempts {
		result, err := s.refreshOnce(ctx, presentedHash)
		if !errors.Is(err, errRefreshStateChanged) {
			return result, err
		}

		decision.Record(ctx, decision.New(decision.RequestRepeated, "refresh_state_changed", decision.Int("attempt", attempt+1)))
	}

	return nil, fmt.Errorf("refresh token: %w", errRefreshStateChanged)
}

// RefreshRecoveryWindow is how long after its supersession the previous
// refresh token may still recover from a lost response: one access-token
// lifetime plus two grace windows, so a browser whose rotating response was
// lost recovers on its next scheduled refresh even after a grace-window retry.
func (s *Service) RefreshRecoveryWindow() time.Duration {
	return s.accessTokens.Lifetime() + 2*RefreshGraceWindow
}

func (s *Service) refreshOnce(ctx context.Context, presentedHash string) (*RefreshResult, error) {
	now := timestamp.Now()

	state, err := s.sessionRepository.RefreshTokenState(ctx, presentedHash, now)
	if errors.Is(err, store.ErrSessionNotFound) {
		decision.Record(ctx, decision.New(decision.CredentialRejected, "refresh_token_unknown"))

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
		return s.rotateRefreshToken(ctx, session, presentedHash, now)
	case !state.GraceAt.Before(graceCutoff.Time):
		token, err := s.issueAccessToken(session)
		if err != nil {
			return nil, refreshIssueError(err)
		}

		decision.Record(ctx, decision.New(decision.FallbackUsed, "refresh_token_in_grace", sessionFacts(session)...))

		return &RefreshResult{AccessToken: token, Session: session}, nil
	case session.PreviousTokenHash != nil && *session.PreviousTokenHash == presentedHash &&
		!state.GraceAt.Before(recoveryCutoff.Time):
		return s.recoverRefreshToken(ctx, session, presentedHash, now, graceCutoff, recoveryCutoff)
	default:
		return nil, s.endSessionAfterReuse(ctx, session, presentedHash, state.GraceAt)
	}
}

func (s *Service) rotateRefreshToken(ctx context.Context, current *model.Session, presentedHash string, now timestamp.Time) (*RefreshResult, error) {
	nextToken, err := generateSessionToken()
	if err != nil {
		return nil, err
	}

	session, err := s.sessionRepository.RotateRefreshToken(ctx, presentedHash, hashOpaqueToken(nextToken), now, s.maxSupersededRefreshTokens)

	switch {
	case err == nil:
		return s.rotatedRefreshResult(session, nextToken)
	case errors.Is(err, store.ErrSessionNotFound):
		return nil, errRefreshStateChanged
	case errors.Is(err, store.ErrRefreshTokenLimitReached):
		slog.WarnContext(ctx, "session reached its refresh-token limit; session ended", "user_id", current.UserID, "session_id", current.ID)
		decision.Record(ctx, decision.New(decision.SessionEnded, "refresh_limit_reached", sessionFacts(current)...).LoggedElsewhere())

		return nil, ErrRefreshTokenInvalid
	default:
		return nil, fmt.Errorf("rotate refresh token: %w", err)
	}
}

// recoverRefreshToken handles the previous token presented after its grace
// window and within the recovery window: the browser never received the
// current token.
func (s *Service) recoverRefreshToken(
	ctx context.Context,
	session *model.Session,
	presentedHash string,
	now, graceCutoff, recoveryCutoff timestamp.Time,
) (*RefreshResult, error) {
	nextToken, err := generateSessionToken()
	if err != nil {
		return nil, err
	}

	recovered, err := s.sessionRepository.RecoverRefreshToken(ctx, store.RefreshTokenRecovery{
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
		decision.Record(ctx, decision.New(decision.FallbackUsed, "refresh_token_recovered", sessionFacts(recovered)...).LoggedElsewhere())

		return s.rotatedRefreshResult(recovered, nextToken)
	case errors.Is(err, store.ErrSessionNotFound):
		return nil, errRefreshStateChanged
	case errors.Is(err, store.ErrRefreshTokenLimitReached):
		slog.WarnContext(ctx, "session reached its refresh-token limit; session ended", "user_id", session.UserID, "session_id", session.ID)
		decision.Record(ctx, decision.New(decision.SessionEnded, "refresh_limit_reached", sessionFacts(session)...).LoggedElsewhere())

		return nil, ErrRefreshTokenInvalid
	default:
		return nil, fmt.Errorf("recover refresh token: %w", err)
	}
}

func (s *Service) endSessionAfterReuse(ctx context.Context, session *model.Session, presentedHash string, graceAt timestamp.Time) error {
	err := s.sessionRepository.EndSessionAfterRefreshTokenReuse(ctx, session.ID, presentedHash, graceAt)

	switch {
	case err == nil:
		slog.WarnContext(ctx, "refresh token reuse detected; session ended", "user_id", session.UserID, "session_id", session.ID)
		decision.Record(ctx, decision.New(decision.SessionEnded, "refresh_token_reused", append(sessionFacts(session),
			decision.Seconds("superseded_for_s", time.Since(graceAt.Time)))...).LoggedElsewhere())

		return ErrRefreshTokenInvalid
	case errors.Is(err, store.ErrSessionNotFound):
		// Another request ended the session first, and its record has the session. This
		// one is like that of any other token nobody has.
		decision.Record(ctx, decision.New(decision.CredentialRejected, "refresh_token_unknown"))

		return ErrRefreshTokenInvalid
	case errors.Is(err, store.ErrRefreshTokenStateChanged):
		return errRefreshStateChanged
	default:
		return fmt.Errorf("end session after refresh token reuse: %w", err)
	}
}

func (s *Service) rotatedRefreshResult(session *model.Session, refreshToken string) (*RefreshResult, error) {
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
