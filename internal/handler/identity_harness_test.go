//nolint:wsl_v5 // Handler test harness groups isolated HTTP setup tightly.
package handler_test

// Shared identity test harness, synced from the boilerplate's contract tests:
// a scripted identity service and readers for the auth handler's session,
// refresh, logout, and OAuth-state tests.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/authtoken"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/handler"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const (
	contractUserID    = "user-contract-1"
	contractSessionID = "session-contract-1"
	contractEmail     = "user@example.com"
)

func contractNow() time.Time {
	return time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
}

func contractCtx() context.Context {
	return ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Subject:   contractUserID,
		Kind:      model.CredentialKindSession,
		SessionID: contractSessionID,
	})
}

func contractConfigCtx(ctx context.Context) context.Context {
	ctx = ctxkeys.Set(ctx, ctxkeys.Config, &config.Config{
		AppName:        "Contract App",
		AppEnv:         "test",
		AppURL:         "https://api.example.test",
		FrontendURL:    "https://app.example.test",
		SupportEmail:   "support@example.test",
		GoogleClientID: "google-client",
	})
	ctx = ctxkeys.Set(ctx, ctxkeys.CSRFToken, "csrf-token-1")

	return ctx
}

func contractAuthCookies() *httpcookie.AuthCookies {
	return httpcookie.NewAuthCookies(&config.Config{})
}

//nolint:interfacebloat // Test helper returns the subset of auth handler methods exercised by the contract table.
func newContractAuthHandler(authService *contractAuthService, userReader *contractUserReader, profileReader *contractProfileReader) interface {
	APIPasswordAuth(w http.ResponseWriter, r *http.Request) error
	APIStartEmailChallenge(w http.ResponseWriter, r *http.Request) error
	APIVerifyEmailChallenge(w http.ResponseWriter, r *http.Request) error
	APIStartRecentEmailChallenge(w http.ResponseWriter, r *http.Request) error
	APIVerifyRecentEmailChallenge(w http.ResponseWriter, r *http.Request) error
	APIStartPasswordResetChallenge(w http.ResponseWriter, r *http.Request) error
	APIVerifyPasswordResetChallenge(w http.ResponseWriter, r *http.Request) error
	APIResetPassword(w http.ResponseWriter, r *http.Request) error
	APILogout(w http.ResponseWriter, r *http.Request) error
	APISignInMethods(w http.ResponseWriter, r *http.Request) error
	APIConfirmRecentAuthPassword(w http.ResponseWriter, r *http.Request) error
	APIRefresh(w http.ResponseWriter, r *http.Request) error
	APIStartRecentAuthOAuth(w http.ResponseWriter, r *http.Request) error
	APIDisconnectOAuth(w http.ResponseWriter, r *http.Request) error
	APIStartOAuthConnect(w http.ResponseWriter, r *http.Request) error
} {
	return handler.NewAuthHandler(
		authService,
		userReader,
		profileReader,
		&config.Config{
			AppURL:                  "https://api.example.test",
			FrontendURL:             "https://app.example.test",
			OAuthStateEncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
		},
		contractClientIPResolver{},
		contractAuthCookies(),
		contractLogoutLimiter{},
	)
}

// contractLogoutLimiter never limits; the route tests exercise the real one.
type contractLogoutLimiter struct{}

type contractClientIPResolver struct{}

func contractUser() *model.User {
	hash := "hash-material"

	return &model.User{
		ID:           contractUserID,
		Email:        contractEmail,
		PasswordHash: &hash,
		CreatedAt:    timestamp.From(contractNow()),
	}
}

func contractProfile() *model.Profile {
	onboardedAt := timestamp.From(contractNow())

	return &model.Profile{
		ID:          "profile-contract-1",
		UserID:      contractUserID,
		Name:        "Ada Lovelace",
		OnboardedAt: &onboardedAt,
		CreatedAt:   timestamp.From(contractNow()),
		UpdatedAt:   timestamp.From(contractNow()),
	}
}

type contractAuthService struct {
	loginEmail                      string
	loginPassword                   string
	loginErr                        error
	emailChallengeEmail             string
	emailChallengeID                string
	emailChallengeSecret            string
	emailChallengeCode              string
	emailChallengeCompleteErr       error
	emailChallengeCompleteCalls     int
	recentEmailChallengeUserID      string
	recentEmailChallengeSessionID   string
	recentEmailChallengeCompleteErr error
	recentEmailChallengeCode        string
	recentAuthPassword              string
	recentAuthUserID                string
	recentAuthSessionIDInput        string
	recentAuthOAuthUserID           string
	recentAuthOAuthProvider         model.OAuthProvider
	passwordResetEmail              string
	passwordResetChallengeID        string
	passwordResetSecret             string
	passwordResetCode               string
	passwordResetChallengeErr       error
	resetPasswordCalls              int
	resetPasswordGrant              string
	resetPasswordNewPassword        string
	resetPasswordErr                error
	createSessionUserID             string
	createSessionInfo               identity.SessionRequestInfo
	recentAuthSessionID             string
	recentAuthState                 *model.RecentAuthState
	recentAuthPasswordErr           error
	currentSessionCalls             int
	currentSessionErr               error
	refreshToken                    string
	refreshErr                      error
	refreshInGraceWindow            bool
	sessions                        []*model.Session
	listSessionsUserID              string
	deleteUserSessionUserID         string
	deleteUserSessionID             string
	deleteUserSessionErr            error
	logoutUserID                    string
	logoutSessionID                 string
	logoutRefreshToken              string
	logoutErr                       error

	updatePasswordUserID    string
	updatePasswordSessionID string
	updatePasswordErr       error

	emailChangeUserID      string
	emailChangeSessionID   string
	emailChangeNewEmail    string
	emailChangeErr         error
	setPasswordUserID      string
	setPasswordValue       string
	setPasswordErr         error
	emailChangeChallengeID string
	emailChangeSecret      string
	emailChangeCode        string

	disconnectOAuthUserID   string
	disconnectOAuthProvider model.OAuthProvider
	disconnectOAuthErr      error

	signInMethodsUserID string
}

const (
	contractAccessToken         = "contract-access-token"
	contractReissuedAccessToken = "contract-reissued-access-token"
	contractRefreshToken        = "contract-refresh-token"
	contractRotatedRefreshToken = "contract-rotated-refresh-token"
)

func contractAccessTokenGrant() authtoken.Token {
	return authtoken.Token{Value: contractAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)}
}

func contractSession(userID string) *model.Session {
	return &model.Session{
		ID:                   contractSessionID,
		UserID:               userID,
		ExpiresAt:            timestamp.From(contractNow().Add(time.Hour)),
		CreatedAt:            timestamp.From(contractNow()),
		RecentAuthVerifiedAt: timestamp.From(contractNow()),
	}
}

func newContractAuthService() *contractAuthService {
	return &contractAuthService{}
}

func (s *contractAuthService) StartEmailSignIn(_ context.Context, email string) (*identity.EmailAuthChallengeStart, error) {
	s.emailChallengeEmail = email

	return &identity.EmailAuthChallengeStart{
		ChallengeID:   "00000000-0000-4000-8000-000000000001",
		BrowserSecret: "email-challenge-secret",
		ExpiresAt:     timestamp.From(contractNow().Add(time.Hour)),
	}, nil
}

func (s *contractAuthService) StartRecentEmailAuth(_ context.Context, userID, sessionID string) (*identity.EmailAuthChallengeStart, error) {
	s.recentEmailChallengeUserID = userID
	s.recentEmailChallengeSessionID = sessionID

	return &identity.EmailAuthChallengeStart{ //nolint:gosec // Deterministic handler contract test fixture.
		ChallengeID:   "00000000-0000-4000-8000-000000000002",
		BrowserSecret: "recent-email-challenge-secret",
		ExpiresAt:     timestamp.From(contractNow().Add(time.Hour)),
	}, nil
}

func (s *contractAuthService) CompleteEmailSignIn(_ context.Context, challengeID, browserSecret, code string, _ identity.SessionRequestInfo) (*identity.EmailSignInCompletion, error) {
	s.emailChallengeCompleteCalls++
	s.emailChallengeID = challengeID
	s.emailChallengeSecret = browserSecret
	s.emailChallengeCode = code
	if s.emailChallengeCompleteErr != nil {
		return nil, s.emailChallengeCompleteErr
	}

	return &identity.EmailSignInCompletion{
		User: contractUser(),
		SessionStart: &identity.SessionStart{
			RefreshToken: contractRefreshToken,
			AccessToken:  contractAccessTokenGrant(),
			Session:      contractSession(contractUserID),
		},
	}, nil
}

func (s *contractAuthService) CompleteRecentEmailAuth(_ context.Context, challengeID, browserSecret, code, userID, sessionID string) (authtoken.Token, error) {
	s.emailChallengeID = challengeID
	s.emailChallengeSecret = browserSecret
	s.recentEmailChallengeCode = code
	s.recentEmailChallengeUserID = userID
	s.recentEmailChallengeSessionID = sessionID

	if s.recentEmailChallengeCompleteErr != nil {
		return authtoken.Token{}, s.recentEmailChallengeCompleteErr
	}

	return authtoken.Token{Value: contractReissuedAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)}, nil
}

func (s *contractAuthService) StartPasswordReset(_ context.Context, email string) (*identity.EmailAuthChallengeStart, error) {
	s.passwordResetEmail = email

	return &identity.EmailAuthChallengeStart{
		ChallengeID:   "00000000-0000-4000-8000-000000000003",
		BrowserSecret: "password-reset-challenge-secret",
		ExpiresAt:     timestamp.From(contractNow().Add(time.Hour)),
	}, nil
}

func (s *contractAuthService) CompletePasswordResetChallenge(_ context.Context, challengeID, browserSecret, code string) (*identity.PasswordResetStart, error) {
	s.passwordResetChallengeID = challengeID
	s.passwordResetSecret = browserSecret
	s.passwordResetCode = code
	if s.passwordResetChallengeErr != nil {
		return nil, s.passwordResetChallengeErr
	}

	return &identity.PasswordResetStart{GrantSecret: "password-reset-grant", ExpiresAt: timestamp.From(contractNow().Add(time.Hour))}, nil
}

func (s *contractAuthService) ResetPassword(_ context.Context, grantSecret, newPassword string, _ identity.SessionRequestInfo) (*identity.PasswordResetCompletion, error) {
	s.resetPasswordCalls++
	s.resetPasswordGrant = grantSecret
	s.resetPasswordNewPassword = newPassword
	if s.resetPasswordErr != nil {
		return nil, s.resetPasswordErr
	}

	return &identity.PasswordResetCompletion{
		UserID: contractUserID,
		SessionStart: &identity.SessionStart{
			RefreshToken: contractRefreshToken,
			AccessToken:  contractAccessTokenGrant(),
			Session:      contractSession(contractUserID),
		},
	}, nil
}

func (s *contractAuthService) AuthenticateOAuth(context.Context, identity.OAuthIdentityInput) (*model.User, error) {
	return contractUser(), nil
}

func (s *contractAuthService) StartRecentAuthOAuth(_ context.Context, userID string, provider model.OAuthProvider) error {
	s.recentAuthOAuthUserID = userID
	s.recentAuthOAuthProvider = provider

	return nil
}

func (s *contractAuthService) CompleteRecentAuthOAuth(context.Context, string, string, identity.OAuthIdentityInput) (authtoken.Token, error) {
	return authtoken.Token{Value: contractReissuedAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)}, nil
}

func (s *contractAuthService) ConnectOAuthIdentity(context.Context, string, string, identity.OAuthIdentityInput) error {
	return nil
}

func (s *contractAuthService) DisconnectOAuthIdentity(_ context.Context, userID string, provider model.OAuthProvider) error {
	s.disconnectOAuthUserID = userID
	s.disconnectOAuthProvider = provider

	return s.disconnectOAuthErr
}

func (s *contractAuthService) SignInMethods(_ context.Context, userID string) (*model.SignInMethods, error) {
	s.signInMethodsUserID = userID

	return &model.SignInMethods{
		Password:  model.PasswordSignInMethod{Enabled: true},
		EmailCode: model.EmailCodeSignInMethod{Email: contractEmail},
		OAuthIdentities: []*model.AuthIdentity{
			{Provider: model.OAuthProviderGoogle, ProviderEmail: "user@gmail.com", CreatedAt: timestamp.From(contractNow())},
		},
	}, nil
}

func (s *contractAuthService) CreateSession(_ context.Context, userID string, info identity.SessionRequestInfo) (*identity.SessionStart, error) {
	s.createSessionUserID = userID
	s.createSessionInfo = info

	return &identity.SessionStart{
		RefreshToken: contractRefreshToken,
		AccessToken:  contractAccessTokenGrant(),
		Session:      contractSession(userID),
	}, nil
}

func (s *contractAuthService) RecentAuthStateOf(session *model.Session) *model.RecentAuthState {
	s.recentAuthSessionID = session.ID
	if s.recentAuthState != nil {
		return s.recentAuthState
	}
	expiresAt := contractNow().Add(15 * time.Minute)

	return &model.RecentAuthState{Verified: true, ExpiresAt: timestamp.Ptr(expiresAt)}
}

func (s *contractAuthService) CurrentSession(_ context.Context, userID, sessionID string) (*model.Session, error) {
	s.currentSessionCalls++
	if s.currentSessionErr != nil {
		return nil, s.currentSessionErr
	}

	session := contractSession(userID)
	session.ID = sessionID

	return session, nil
}

func (s *contractAuthService) RefreshTokenOwner(context.Context, string) (identity.RefreshTokenOwner, error) {
	return identity.RefreshTokenOwner{}, identity.ErrRefreshTokenInvalid
}

func (s *contractAuthService) Refresh(_ context.Context, refreshToken string) (*identity.RefreshResult, error) {
	s.refreshToken = refreshToken
	if s.refreshErr != nil {
		return nil, s.refreshErr
	}

	result := &identity.RefreshResult{AccessToken: contractAccessTokenGrant(), Session: contractSession(contractUserID)}
	if !s.refreshInGraceWindow {
		result.RefreshToken = contractRotatedRefreshToken
	}

	return result, nil
}

func (s *contractAuthService) ListUserSessions(_ context.Context, userID string) ([]*model.Session, error) {
	s.listSessionsUserID = userID

	return s.sessions, nil
}

func (s *contractAuthService) Logout(_ context.Context, userID, sessionID, refreshToken string) (identity.LogoutResult, error) {
	s.logoutUserID = userID
	s.logoutSessionID = sessionID
	s.logoutRefreshToken = refreshToken

	return identity.LogoutResult{}, s.logoutErr
}

func (s *contractAuthService) DeleteUserSession(_ context.Context, userID, sessionID string) error {
	s.deleteUserSessionUserID = userID
	s.deleteUserSessionID = sessionID

	return s.deleteUserSessionErr
}

func (s *contractAuthService) Login(_ context.Context, email, password string) (*model.User, error) {
	s.loginEmail = email
	s.loginPassword = password
	if s.loginErr != nil {
		return nil, s.loginErr
	}

	return contractUser(), nil
}

func (s *contractAuthService) ConfirmRecentAuthPassword(_ context.Context, userID, sessionID, password string) (authtoken.Token, error) {
	s.recentAuthUserID = userID
	s.recentAuthSessionIDInput = sessionID
	s.recentAuthPassword = password

	if s.recentAuthPasswordErr != nil {
		return authtoken.Token{}, s.recentAuthPasswordErr
	}

	return authtoken.Token{Value: contractReissuedAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)}, nil
}

func (s *contractAuthService) UpdatePassword(_ context.Context, userID, sessionID, _, _ string) (*identity.SessionStart, error) {
	s.updatePasswordUserID = userID
	s.updatePasswordSessionID = sessionID

	if s.updatePasswordErr != nil {
		return nil, s.updatePasswordErr
	}

	return &identity.SessionStart{
		RefreshToken: "replacement-refresh-token",
		AccessToken:  authtoken.Token{Value: contractReissuedAccessToken, ExpiresAt: contractNow().Add(5 * time.Minute)},
		Session:      &model.Session{ID: "replacement-session", UserID: userID, ExpiresAt: timestamp.From(contractNow().Add(time.Hour))},
	}, nil
}

func (s *contractAuthService) RequestEmailChange(_ context.Context, userID, sessionID, newEmail string) (*identity.EmailAuthChallengeStart, error) {
	s.emailChangeUserID = userID
	s.emailChangeSessionID = sessionID
	s.emailChangeNewEmail = newEmail

	if s.emailChangeErr != nil {
		return nil, s.emailChangeErr
	}

	return &identity.EmailAuthChallengeStart{
		ChallengeID:   "00000000-0000-4000-8000-000000000004",
		BrowserSecret: "email-change-challenge-secret",
		ExpiresAt:     timestamp.From(contractNow().Add(time.Hour)),
	}, nil
}

func (s *contractAuthService) CompleteEmailChange(_ context.Context, challengeID, browserSecret, code, userID, sessionID string) (*model.User, error) {
	s.emailChangeChallengeID = challengeID
	s.emailChangeSecret = browserSecret
	s.emailChangeCode = code
	s.emailChangeUserID = userID
	s.emailChangeSessionID = sessionID

	return contractUser(), nil
}

func (s *contractAuthService) SetPassword(_ context.Context, userID, newPassword string) error {
	s.setPasswordUserID = userID
	s.setPasswordValue = newPassword

	return s.setPasswordErr
}

func (s *contractAuthService) RemovePassword(context.Context, string) (*model.User, error) {
	return contractUser(), nil
}

type contractUserReader struct {
	byID                     string
	completeOnboardingUserID string
	completeOnboardingName   string
	deleteAccountUserID      string
	deleteAccountErr         error
}

func newContractUserReader() *contractUserReader {
	return &contractUserReader{}
}

func (r *contractUserReader) ByID(_ context.Context, id string) (*model.User, error) {
	r.byID = id

	return contractUser(), nil
}

func (r *contractUserReader) CompleteOnboarding(_ context.Context, userID, name string) error {
	r.completeOnboardingUserID = userID
	r.completeOnboardingName = name

	return nil
}

func (r *contractUserReader) DeleteAccount(_ context.Context, userID string) error {
	r.deleteAccountUserID = userID

	return r.deleteAccountErr
}

type contractProfileReader struct {
	byUserID         string
	updateNameUserID string
	updateName       string
	updateNameCalls  int
	profile          *model.Profile
}

func newContractProfileReader() *contractProfileReader {
	return &contractProfileReader{profile: contractProfile()}
}

func (r *contractProfileReader) ByUserID(_ context.Context, userID string) (*model.Profile, error) {
	r.byUserID = userID
	profile := *r.profile

	return &profile, nil
}

func (r *contractProfileReader) UpdateName(_ context.Context, userID, name string) (*model.Profile, error) {
	r.updateNameCalls++
	r.updateNameUserID = userID
	r.updateName = name
	profile := contractProfile()
	profile.Name = name

	return profile, nil
}

func (contractLogoutLimiter) LimitUnmatchedLogout(http.ResponseWriter, *http.Request) bool {
	return false
}

func (contractClientIPResolver) Resolve(*http.Request) string {
	return "203.0.113.10"
}

func serveAPI(request *http.Request, next api.HandlerFunc) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	api.Handle(next).ServeHTTP(response, request)

	return response
}

func newAPIRequest(ctx context.Context, method string, target string, body string, contentType string) *http.Request {
	request := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}

	return request
}

func assertStatus(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()

	if response.Code != status {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, status, response.Body.String())
	}
}

func assertEmptyBody(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()

	if response.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", response.Body.String())
	}
}

func setCookieValue(response *httptest.ResponseRecorder, name string) string {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name {
			return cookie.Value
		}
	}

	return ""
}

func countSetCookies(response *httptest.ResponseRecorder, name string) int {
	count := 0
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name {
			count++
		}
	}

	return count
}

func assertProblemResponse(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	assertStatus(t, response, status)
	if got := response.Header().Get("Content-Type"); got != api.ProblemContentType {
		t.Fatalf("Content-Type = %q, want %q", got, api.ProblemContentType)
	}
	assertJSONPath(t, response, "code", code)
	assertJSONPath(t, response, "status", float64(status))
}

func assertJSONPath(t *testing.T, response *httptest.ResponseRecorder, path string, want any) {
	t.Helper()

	var body any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode json body: %v; body = %s", err, response.Body.String())
	}

	got := body
	for part := range strings.SplitSeq(path, ".") {
		object, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("path %q segment %q parent = %T, want object", path, part, got)
		}
		got = object[part]
	}

	if got != want {
		t.Fatalf("json path %q = %#v (%T), want %#v (%T); body = %s", path, got, got, want, want, response.Body.String())
	}
}

func assertSessionCookiesCleared(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()

	for _, name := range []string{"access_token", "refresh_token"} {
		found := false

		for _, cookie := range response.Result().Cookies() {
			if cookie.Name == name {
				found = true

				if cookie.Value != "" || cookie.MaxAge != -1 {
					t.Fatalf("%s cookie = %#v, want cleared", name, cookie)
				}
			}
		}

		if !found {
			t.Fatalf("%s cookie was not cleared; cookies = %#v", name, response.Result().Cookies())
		}
	}
}

func assertBodyNotContains(t *testing.T, response *httptest.ResponseRecorder, values ...string) {
	t.Helper()

	body := response.Body.String()
	for _, value := range values {
		if strings.Contains(body, value) {
			t.Fatalf("response body contains %q: %s", value, body)
		}
	}
}

var errContractRepositoryDown = errors.New("session repository unavailable")

func assertJSONContentType(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()

	if got := response.Header().Get("Content-Type"); got != api.JSONContentType {
		t.Fatalf("Content-Type = %q, want %q", got, api.JSONContentType)
	}
}
