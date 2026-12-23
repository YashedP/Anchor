package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const bytesPerMegabyte = 1 << 20

const (
	bcryptPasswordMaxBytes       = 72
	avatarMaxMegabytes     int64 = 5
	avatarMaxBytes               = avatarMaxMegabytes * bytesPerMegabyte
	avatarCacheControl           = "private, max-age=3600"
	contentSniffBytes            = 512
)

type apiChangeEmailRequest struct {
	Email string `json:"email" validate:"required,email,max=255"`
}

// Enforces NIST recommendations: minimum 12 characters, blocks common patterns
// Maximum length: 72 bytes (bcrypt limitation)
// bcrypt silently truncates passwords longer than 72 bytes, which is a security risk
type apiChangePasswordRequest struct {
	CurrentPassword string `json:"current_password" validate:"required"`
	NewPassword     string `json:"new_password"     validate:"required,min=12"`
	ConfirmPassword string `json:"confirm_password" validate:"required,eqfield=NewPassword"`
}

func (r apiChangePasswordRequest) Validate() error {
	return validateNewPassword(r.NewPassword)
}

// Enforces NIST recommendations: minimum 12 characters, blocks common patterns
// Maximum length: 72 bytes (bcrypt limitation)
// bcrypt silently truncates passwords longer than 72 bytes, which is a security risk
type apiSetPasswordRequest struct {
	NewPassword     string `json:"new_password"     validate:"required,min=12"`
	ConfirmPassword string `json:"confirm_password" validate:"required,eqfield=NewPassword"`
}

func (r apiSetPasswordRequest) Validate() error {
	return validateNewPassword(r.NewPassword)
}

func validateNewPassword(password string) error {
	if len([]byte(password)) > bcryptPasswordMaxBytes {
		return api.ValidationField("new_password", "password must be at most 72 bytes") //nolint:wrapcheck
	}

	lower := strings.ToLower(password)
	for _, pattern := range []string{
		"password",
		"123456",
		"qwerty",
		"admin",
		"letmein",
		"welcome",
		"monkey",
		"dragon",
		"master",
		"sunshine",
	} {
		if strings.Contains(lower, pattern) {
			return api.ValidationField("new_password", "password is too common") //nolint:wrapcheck
		}
	}

	return nil
}

type apiDeleteAccountRequest struct {
	DeleteConfirmation string `json:"delete_confirmation" validate:"required,eq=DELETE"`
}

type apiAccountSessionPathRequest struct {
	ID string `json:"id" validate:"required,uuid4"`
}

type apiAccountSessionListResponse struct {
	Items []apiAccountSessionResponse `json:"items"`
}

type apiAccountSessionResponse struct {
	ID         string         `json:"id"`
	Current    bool           `json:"current"`
	Status     string         `enums:"active"      json:"status"`
	UserAgent  string         `json:"user_agent"`
	IPAddress  string         `json:"ip_address"`
	CreatedAt  timestamp.Time `json:"created_at"`
	LastSeenAt timestamp.Time `json:"last_seen_at"`
	ExpiresAt  timestamp.Time `json:"expires_at"`
}

const (
	accountSessionStatusActive = "active"
)

type AccountHandler struct {
	authService accountAuthService
	userService accountUserService
	fileService accountFileService
	authCookies *httpcookie.AuthCookies
}

type accountAuthService interface {
	UpdatePassword(ctx context.Context, userID, currentSessionID, currentPassword, newPassword string) (*identity.SessionStart, error)
	RequestEmailChange(ctx context.Context, userID, sessionID, newEmail string) (*identity.EmailAuthChallengeStart, error)
	CompleteEmailChange(ctx context.Context, challengeID, browserSecret, code, userID, sessionID string) (*model.User, error)
	SetPassword(ctx context.Context, userID, newPassword string) error
	RemovePassword(ctx context.Context, userID string) (*model.User, error)
	ListUserSessions(ctx context.Context, userID string) ([]*model.Session, error)
	DeleteUserSession(ctx context.Context, userID, sessionID string) error
}

type accountUserService interface {
	CompleteOnboarding(ctx context.Context, userID, name string) error
	DeleteAccount(ctx context.Context, userID string) error
}

type accountFileService interface {
	ReplaceAvatar(ctx context.Context, userID string, file multipart.File, header *multipart.FileHeader) (*model.File, error)
	Avatar(ctx context.Context, userID, ownerType, ownerID string) (*model.File, error)
	Open(ctx context.Context, file *model.File) (*storage.Object, error)
	DeleteUserAvatar(ctx context.Context, userID string) error
}

var (
	_ accountAuthService = (*identity.Service)(nil)
	_ accountUserService = (*service.UserService)(nil)
	_ accountFileService = (*service.FileService)(nil)
)

func NewAccountHandler(
	authService accountAuthService,
	userService accountUserService,
	fileService accountFileService,
	authCookies *httpcookie.AuthCookies,
) *AccountHandler {
	return &AccountHandler{
		authService: authService,
		userService: userService,
		fileService: fileService,
		authCookies: authCookies,
	}
}

type apiOnboardingRequest struct {
	Name string `json:"name" validate:"required,max=100"`
}

// APICompleteOnboarding completes onboarding for the current user.
//
//	@Summary		Complete onboarding
//	@Description	Sets the current user's display name and onboarding state.
//	@Tags			auth
//	@Param			request	body	apiOnboardingRequest	true	"Onboarding request"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/auth/onboarding [post]
func (h *AccountHandler) APICompleteOnboarding(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	var body apiOnboardingRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Name = strings.TrimSpace(body.Name)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.userService.CompleteOnboarding(r.Context(), userID, body.Name); err != nil {
		return fmt.Errorf("complete onboarding: %w", err)
	}

	api.WriteNoContent(w)

	return nil
}

// APIAccountSessions lists stored sessions for the current account.
//
//	@Summary		List account sessions
//	@Description	Lists active browser sessions owned by the authenticated user.
//	@Tags			account
//	@Produce		json
//	@Security		SessionCookie
//	@Success		200	{object}	apiAccountSessionListResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/sessions [get]
func (h *AccountHandler) APIAccountSessions(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	currentSessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	sessions, err := h.authService.ListUserSessions(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("list account sessions: %w", err)
	}

	items := make([]apiAccountSessionResponse, 0, len(sessions))

	for _, session := range sessions {
		items = append(items, newAPIAccountSessionResponse(session, currentSessionID))
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, apiAccountSessionListResponse{Items: items})

	return nil
}

// APIDeleteAccountSession deletes one stored session for the current account.
//
//	@Summary		Delete account session
//	@Description	Deletes one active browser session owned by the authenticated user.
//	@Tags			account
//	@Produce		json
//	@Param			id	path	string	true	"Session ID"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/sessions/{id} [delete]
func (h *AccountHandler) APIDeleteAccountSession(w http.ResponseWriter, r *http.Request) error {
	path := apiAccountSessionPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	currentSessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	if err := h.authService.DeleteUserSession(r.Context(), userID, path.ID); err != nil {
		if errors.Is(err, identity.ErrSessionNotFound) {
			return api.Error(http.StatusNotFound, "session_not_found", "Session not found", "The requested session was not found.") //nolint:wrapcheck
		}

		return fmt.Errorf("delete account session: %w", err)
	}

	if path.ID == currentSessionID {
		h.authCookies.ClearAuthTokens(w)
	}

	api.WriteNoContent(w)

	return nil
}

func newAPIAccountSessionResponse(session *model.Session, currentSessionID string) apiAccountSessionResponse {
	return apiAccountSessionResponse{
		ID:         session.ID,
		Current:    session.ID == currentSessionID,
		Status:     accountSessionStatusActive,
		UserAgent:  session.UserAgent,
		IPAddress:  session.IPAddress,
		CreatedAt:  session.CreatedAt,
		LastSeenAt: session.LastSeenAt,
		ExpiresAt:  session.ExpiresAt,
	}
}

// APIStartEmailChangeChallenge requests an email address change code.
//
//	@Summary		Start email change challenge
//	@Description	Stores a pending email address and sends a browser- and session-bound verification code.
//	@Tags			account
//	@Param			request	body	apiChangeEmailRequest	true	"Email change request"
//	@Security		SessionCookie && CSRFToken
//	@Success		202	{object}	model.EmailChallengeResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/email-challenges [post]
func (h *AccountHandler) APIStartEmailChangeChallenge(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	var userEmail apiChangeEmailRequest

	err := api.DecodeJSON(r, &userEmail)
	if err != nil {
		return err //nolint:wrapcheck
	}

	userEmail.Email = strings.TrimSpace(strings.ToLower(userEmail.Email))
	if err := api.Validate(userEmail); err != nil {
		return err //nolint:wrapcheck
	}

	start, err := h.authService.RequestEmailChange(r.Context(), userID, sessionID, userEmail.Email)
	if err != nil {
		answer := mapEmailChangeError(err)
		logRefusal(r.Context(), answer, "api email change failed", "error", err, "user_id", userID)

		return answer
	}

	h.authCookies.SetEmailChangeChallenge(w, start.BrowserSecret, start.ExpiresAt.Time)
	api.WriteJSON(r.Context(), w, http.StatusAccepted, model.EmailChallengeResponse{
		Status:      "accepted",
		ChallengeID: start.ChallengeID,
		ExpiresAt:   start.ExpiresAt,
	})

	return nil
}

// APIVerifyEmailChangeChallenge completes an email change with a browser-bound code.
//
//	@Summary	Verify email change challenge
//	@Tags		account
//	@Accept		json
//	@Produce	json
//	@Param		id		path	string						true	"Email challenge ID"
//	@Param		request	body	apiEmailCodeVerifyRequest	true	"Email change code"
//	@Security	SessionCookie && CSRFToken
//	@Success	200	{object}	model.UserResponse
//	@Failure	401	{object}	api.Problem
//	@Failure	422	{object}	api.Problem
//	@Failure	429	{object}	api.Problem
//	@Failure	500	{object}	api.Problem
//	@Router		/v1/account/email-challenges/{id}/verify [post]
func (h *AccountHandler) APIVerifyEmailChangeChallenge(w http.ResponseWriter, r *http.Request) error {
	path := apiEmailChallengePathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	var body apiEmailCodeVerifyRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.Code = normalizeEmailCode(body.Code)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	secret, ok := h.authCookies.EmailChangeChallengeSecret(r)
	if !ok {
		recordChallengeCookieMissing(r.Context(), path.ID, model.EmailAuthChallengePurposeEmailChange)
		h.authCookies.ClearEmailChangeChallenge(w)

		return invalidEmailCodeError()
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	user, err := h.authService.CompleteEmailChange(r.Context(), path.ID, secret, body.Code, userID, sessionID)
	if err != nil {
		if errors.Is(err, identity.ErrEmailAuthChallengeInvalid) ||
			errors.Is(err, identity.ErrPendingEmailMissing) ||
			errors.Is(err, identity.ErrPendingEmailMismatch) {
			h.authCookies.ClearEmailChangeChallenge(w)
		}

		switch {
		case errors.Is(err, identity.ErrEmailAuthCodeInvalid),
			errors.Is(err, identity.ErrEmailAuthChallengeInvalid),
			errors.Is(err, identity.ErrPendingEmailMissing),
			errors.Is(err, identity.ErrPendingEmailMismatch):
			return invalidEmailCodeError()
		case errors.Is(err, identity.ErrEmailAlreadyExists):
			return api.Validation(map[string]string{"email": "email already exists"}) //nolint:wrapcheck
		default:
			return fmt.Errorf("verify email change challenge: %w", err)
		}
	}

	h.authCookies.ClearEmailChangeChallenge(w)
	api.WriteJSON(r.Context(), w, http.StatusOK, model.NewUserResponse(user))

	return nil
}

// APIChangePassword changes the current user's password.
//
//	@Summary		Change password
//	@Description	Changes password for an authenticated password account. Reads the current session row: a revoked or expired session returns 401 unauthorized and clears both auth cookies without checking the password. On success every session of the user ends, the current one included, and the current browser continues in a new session: the response sets new access-token and refresh-token cookies, and every token of the old session, its refresh chain included, stops working (other services may accept a remaining access token until it expires).
//	@Tags			account
//	@Param			request	body	apiChangePasswordRequest	true	"Password change request"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/password [post]
func (h *AccountHandler) APIChangePassword(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.Principal).SessionID

	var body apiChangePasswordRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	start, err := h.authService.UpdatePassword(r.Context(), userID, sessionID, body.CurrentPassword, body.NewPassword)
	if err != nil {
		if errors.Is(err, identity.ErrSessionNotActive) {
			decision.Record(r.Context(), decision.New(decision.SessionEnded, "session_row_gone"))
			h.authCookies.ClearAuthTokens(w)
		}

		answer := mapPasswordChangeError(err)
		logRefusal(r.Context(), answer, "api password change failed", "error", err, "user_id", userID)

		return answer
	}

	h.authCookies.SetAccessToken(w, start.AccessToken.Value, start.AccessToken.ExpiresAt)
	h.authCookies.SetRefreshToken(w, start.RefreshToken, start.Session.ExpiresAt.Time)
	api.WriteNoContent(w)

	return nil
}

// APISetPassword sets password auth for a passwordless account.
//
//	@Summary		Set password
//	@Description	Adds password authentication to the authenticated user's account.
//	@Tags			account
//	@Param			request	body	apiSetPasswordRequest	true	"Password set request"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/password/set [post]
func (h *AccountHandler) APISetPassword(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	var body apiSetPasswordRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.authService.SetPassword(r.Context(), userID, body.NewPassword); err != nil {
		switch {
		case errors.Is(err, identity.ErrPasswordAlreadySet):
			slog.WarnContext(r.Context(), "api set password failed", "error", err, "user_id", userID)

			return api.Validation(map[string]string{"new_password": "password already set"}) //nolint:wrapcheck
		default:
			return fmt.Errorf("set password: %w", err)
		}
	}

	api.WriteNoContent(w)

	return nil
}

// APIRemovePassword removes password auth from the current account.
//
//	@Summary		Remove password
//	@Description	Removes password authentication from the authenticated user's account.
//	@Tags			account
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/password [delete]
func (h *AccountHandler) APIRemovePassword(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	if _, err := h.authService.RemovePassword(r.Context(), userID); err != nil {
		if errors.Is(err, identity.ErrAlreadyPasswordless) {
			slog.WarnContext(r.Context(), "api remove password failed", "error", err, "user_id", userID)

			return api.Validation(map[string]string{"password": "account is already passwordless"}) //nolint:wrapcheck
		}

		return fmt.Errorf("remove password: %w", err)
	}

	api.WriteNoContent(w)

	return nil
}

// APIAvatar streams the authenticated user's profile avatar.
//
//	@Summary		Get avatar
//	@Description	Streams the avatar with one-hour private caching and conditional request support.
//	@Tags			account
//	@Produce		octet-stream
//	@Security		SessionCookie
//	@Success		200	{file}	file
//	@Success		304	"Not Modified"
//	@Failure		401	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/avatar [get]
func (h *AccountHandler) APIAvatar(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	avatar, err := h.fileService.Avatar(r.Context(), userID, "user", userID)
	if err != nil {
		if errors.Is(err, repository.ErrFileNotFound) {
			return api.Error(http.StatusNotFound, "avatar_not_found", "Avatar not found", "The current user does not have an avatar.") //nolint:wrapcheck
		}

		return fmt.Errorf("load account avatar: %w", err)
	}

	object, err := h.fileService.Open(r.Context(), avatar)
	if err != nil {
		return fmt.Errorf("open account avatar: %w", err)
	}

	defer func() { _ = object.Body.Close() }()

	contentType := object.ContentType
	if contentType == "" {
		contentType = avatar.MimeType
	}

	if contentType == "" {
		contentType = "application/octet-stream"
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", avatarCacheControl)
	// Avatar bytes are intentionally cacheable in the private browser cache.
	// The authentication guard's Vary: Cookie remains in place to separate users.
	w.Header().Del("Pragma")

	if object.ETag != "" {
		w.Header().Set("ETag", object.ETag)
	}

	if !object.LastModified.IsZero() {
		w.Header().Set("Last-Modified", object.LastModified.UTC().Format(http.TimeFormat))
	}

	if avatarNotModified(r, object) {
		w.WriteHeader(http.StatusNotModified)

		return nil
	}

	if object.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(object.ContentLength, 10))
	}

	client := &clientWriter{Writer: w}
	if _, err := io.Copy(client, object.Body); err != nil {
		if client.gone {
			return fmt.Errorf("stream account avatar: %w: %w", api.ErrClientGone, err)
		}

		return fmt.Errorf("stream account avatar: %w", err)
	}

	return nil
}

// clientWriter tells a client that went away from a store that stopped sending:
// io.Copy returns the same kind of error for both.
type clientWriter struct {
	io.Writer

	gone bool
}

func (w *clientWriter) Write(body []byte) (int, error) {
	written, err := w.Writer.Write(body)
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, net.ErrClosed) {
		w.gone = true
	}

	return written, err //nolint:wrapcheck // A writer returns the base's error unchanged.
}

func avatarNotModified(r *http.Request, object *storage.Object) bool {
	if ifNoneMatch := r.Header.Get("If-None-Match"); ifNoneMatch != "" {
		return etagMatches(ifNoneMatch, object.ETag)
	}

	if object.LastModified.IsZero() {
		return false
	}

	ifModifiedSince := r.Header.Get("If-Modified-Since")
	if ifModifiedSince == "" {
		return false
	}

	since, err := http.ParseTime(ifModifiedSince)
	if err != nil {
		return false
	}

	return !object.LastModified.UTC().After(since)
}

func etagMatches(headerValue, current string) bool {
	if current == "" {
		return false
	}

	current = normalizeETag(current)

	for candidate := range strings.SplitSeq(headerValue, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || normalizeETag(candidate) == current {
			return true
		}
	}

	return false
}

func normalizeETag(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "W/") || strings.HasPrefix(value, "w/") {
		value = strings.TrimSpace(value[2:])
	}

	return value
}

// APIUploadAvatar uploads a profile avatar.
//
//	@Summary		Upload avatar
//	@Description	Uploads a profile avatar using multipart form field avatar.
//	@Tags			account
//	@Accept			multipart/form-data
//	@Param			avatar	formData	file	true	"Avatar image"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/avatar [post]
func (h *AccountHandler) APIUploadAvatar(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	r.Body = http.MaxBytesReader(w, r.Body, avatarMaxBytes)

	if err := r.ParseMultipartForm(avatarMaxBytes); err != nil { //nolint:gosec // G120: the body is bounded by MaxBytesReader above.
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return api.Validation(map[string]string{ //nolint:wrapcheck
				"avatar": fmt.Sprintf("avatar must be %dMB or smaller", avatarMaxMegabytes),
			})
		}

		return api.BadRequest("failed to parse multipart form") //nolint:wrapcheck
	}

	file, header, err := r.FormFile("avatar")
	if err != nil {
		return api.Validation(map[string]string{"avatar": "avatar file is required"}) //nolint:wrapcheck
	}

	defer func() { _ = file.Close() }()

	if err := validateAvatarFile(header); err != nil {
		return err
	}

	if _, err := h.fileService.ReplaceAvatar(r.Context(), userID, file, header); err != nil {
		if errors.Is(err, service.ErrInvalidAvatarImage) {
			return api.Validation(map[string]string{"avatar": "invalid image file"}) //nolint:wrapcheck
		}

		return fmt.Errorf("upload avatar: %w", err)
	}

	api.WriteNoContent(w)

	return nil
}

func validateAvatarFile(header *multipart.FileHeader) error {
	if header.Size > avatarMaxBytes {
		return api.Validation(map[string]string{"avatar": fmt.Sprintf("file too large: maximum size is %d MB", avatarMaxMegabytes)}) //nolint:wrapcheck
	}

	file, err := header.Open()
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}

	defer func() { _ = file.Close() }()

	buffer := make([]byte, contentSniffBytes)

	n, err := file.Read(buffer)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("failed to read file: %w", err)
	}

	if seeker, ok := file.(io.Seeker); ok {
		if _, err := seeker.Seek(0, 0); err != nil {
			return fmt.Errorf("failed to reset file pointer: %w", err)
		}
	}

	detectedType := http.DetectContentType(buffer[:n])
	switch detectedType {
	case "image/jpeg", "image/png", "image/webp":
	default:
		return api.Validation(map[string]string{"avatar": "invalid file type: detected " + detectedType}) //nolint:wrapcheck
	}

	ext := strings.ToLower(filepath.Ext(header.Filename))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp":
	default:
		return api.Validation(map[string]string{"avatar": "invalid file extension: " + ext}) //nolint:wrapcheck
	}

	return nil
}

// APIDeleteAvatar deletes the current profile avatar.
//
//	@Summary		Delete avatar
//	@Description	Deletes the authenticated user's profile avatar if present.
//	@Tags			account
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		401	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account/avatar [delete]
func (h *AccountHandler) APIDeleteAvatar(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	if err := h.fileService.DeleteUserAvatar(r.Context(), userID); err != nil {
		return fmt.Errorf("delete avatar: %w", err)
	}

	api.WriteNoContent(w)

	return nil
}

// APIDeleteAccount deletes the current account.
//
//	@Summary		Delete account
//	@Description	Deletes the authenticated user's account after confirmation.
//	@Tags			account
//	@Produce		json
//	@Param			request	body	apiDeleteAccountRequest	true	"Account deletion request"
//	@Security		SessionCookie && CSRFToken
//	@Success		204
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		409	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/account [delete]
func (h *AccountHandler) APIDeleteAccount(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	var body apiDeleteAccountRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.DeleteConfirmation = strings.TrimSpace(body.DeleteConfirmation)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.userService.DeleteAccount(r.Context(), userID); err != nil {
		if errors.Is(err, service.ErrActiveSubscription) {
			return api.Error(http.StatusConflict, "active_subscription", "Active subscription", "Cancel your paid subscription before deleting your account.") //nolint:wrapcheck
		}

		if errors.Is(err, service.ErrCheckoutPending) {
			return api.Error(http.StatusConflict, "checkout_pending", "Checkout pending", "Expire or complete the pending Checkout session before deleting your account.") //nolint:wrapcheck
		}

		return fmt.Errorf("delete account: %w", err)
	}

	h.authCookies.ClearAuthTokens(w)
	api.WriteNoContent(w)

	return nil
}

func mapEmailChangeError(err error) error {
	switch {
	case errors.Is(err, identity.ErrEmailAlreadyExists):
		return api.Validation(map[string]string{"email": "email already exists"}) //nolint:wrapcheck
	case errors.Is(err, identity.ErrEmailAlreadySet):
		return api.Validation(map[string]string{"email": "email is already set to this value"}) //nolint:wrapcheck
	default:
		return fmt.Errorf("request email change: %w", err)
	}
}

func mapPasswordChangeError(err error) error {
	switch {
	case errors.Is(err, identity.ErrSessionNotActive):
		return api.Unauthorized() //nolint:wrapcheck
	case errors.Is(err, identity.ErrInvalidCurrentPassword):
		return api.Validation(map[string]string{"current_password": "current password is incorrect"}) //nolint:wrapcheck
	case errors.Is(err, identity.ErrPasswordlessPasswordUpdate):
		return api.Validation(map[string]string{"password": "passwordless account cannot update password"}) //nolint:wrapcheck
	default:
		return fmt.Errorf("change password: %w", err)
	}
}
