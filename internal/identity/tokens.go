package identity

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func (s *Service) newSession(userID string, info SessionRequestInfo) (*SessionStart, error) {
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
func (s *Service) withAccessToken(start *SessionStart) (*SessionStart, error) {
	token, err := s.issueAccessToken(start.Session)
	if err != nil {
		return nil, err
	}

	start.AccessToken = token

	return start, nil
}

// issueAccessToken signs an access token that expires no later than the
// session. It returns ErrSessionNotActive when the session is about to end.
func (s *Service) issueAccessToken(session *model.Session) (authtoken.Token, error) {
	token, err := s.accessTokens.Issue(session.UserID, session.ID, session.RecentAuthVerifiedAt.Time, session.ExpiresAt.Time)
	if errors.Is(err, authtoken.ErrSessionEnded) {
		return authtoken.Token{}, ErrSessionNotActive
	}

	if err != nil {
		return authtoken.Token{}, fmt.Errorf("issue access token: %w", err)
	}

	return token, nil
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
