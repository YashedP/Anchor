package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const bytesPerMegabyte = 1 << 20

const (
	avatarMaxMegabytes int64 = 5
	avatarMaxBytes           = avatarMaxMegabytes * bytesPerMegabyte
	contentSniffBytes        = 512
)

type apiChangeEmailRequest struct {
	Email string `json:"email" validate:"required,email,max=255"`
}

// Enforces NIST recommendations: minimum 12 characters, blocks common patterns
// Maximum length: 72 bytes (bcrypt limitation)
// bcrypt silently truncates passwords longer than 72 bytes, which is a security risk
type apiChangePasswordRequest struct {
	CurrentPassword string `json:"current_password" validate:"required"`
	NewPassword     string `json:"new_password"     validate:"required,min=12,max=72"`
	ConfirmPassword string `json:"confirm_password" validate:"required,eqfield=NewPassword"`
}

func (r apiChangePasswordRequest) Validate() error {
	return validateNewPassword(r.NewPassword)
}

// Enforces NIST recommendations: minimum 12 characters, blocks common patterns
// Maximum length: 72 bytes (bcrypt limitation)
// bcrypt silently truncates passwords longer than 72 bytes, which is a security risk
type apiSetPasswordRequest struct {
	NewPassword     string `json:"new_password"     validate:"required,min=12,max=72"`
	ConfirmPassword string `json:"confirm_password" validate:"required,eqfield=NewPassword"`
}

func (r apiSetPasswordRequest) Validate() error {
	return validateNewPassword(r.NewPassword)
}

func validateNewPassword(password string) error {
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
	ID         string          `json:"id"`
	Current    bool            `json:"current"`
	Status     string          `enums:"active,expired,revoked" json:"status"`
	UserAgent  string          `json:"user_agent"`
	IPAddress  string          `json:"ip_address"`
	CreatedAt  timestamp.Time  `json:"created_at"`
	LastSeenAt timestamp.Time  `json:"last_seen_at"`
	ExpiresAt  timestamp.Time  `json:"expires_at"`
	RevokedAt  *timestamp.Time `json:"revoked_at"`
}

const (
	accountSessionStatusActive  = "active"
	accountSessionStatusExpired = "expired"
	accountSessionStatusRevoked = "revoked"
)

type AccountHandler struct {
	authService accountAuthService
	userService accountUserService
	fileService accountFileService
	authCookies *httpcookie.AuthCookies
}

type accountAuthService interface {
	RequestEmailChange(ctx context.Context, user *model.User, newEmail string) (*model.User, error)
	SetPassword(ctx context.Context, userID, newPassword string) (*model.User, error)
	RemovePassword(ctx context.Context, userID, sessionID string) (*model.User, error)
	RevokeSession(ctx context.Context, rawSessionToken string) error
	ListUserSessions(ctx context.Context, userID string) ([]*model.Session, error)
	RevokeUserSession(ctx context.Context, userID, sessionID string) error
}

type accountUserService interface {
	ByID(ctx context.Context, id string) (*model.User, error)
	UpdatePassword(ctx context.Context, userID, currentSessionID, currentPassword, newPassword string) (*model.User, error)
	DeleteAccount(ctx context.Context, userID string) error
}

type accountFileService interface {
	ReplaceAvatar(ctx context.Context, userID string, file multipart.File, header *multipart.FileHeader) (*model.File, error)
	Avatar(ctx context.Context, userID, ownerType, ownerID string) (*model.File, error)
	Open(ctx context.Context, file *model.File) (*storage.Object, error)
	DeleteUserAvatar(ctx context.Context, userID string) error
}

var (
	_ accountAuthService = (*service.AuthService)(nil)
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

// APIAccountSessions lists stored sessions for the current account.
//
//	@Summary		List account sessions
//	@Description	Lists active, expired, and revoked browser sessions owned by the authenticated user.
//	@Tags			account
//	@Produce		json
//	@Security		SessionCookie
//	@Success		200	{object}	apiAccountSessionListResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/account/sessions [get]
func (h *AccountHandler) APIAccountSessions(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	currentSessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	sessions, err := h.authService.ListUserSessions(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("list account sessions: %w", err)
	}

	items := make([]apiAccountSessionResponse, 0, len(sessions))

	now := time.Now()
	for _, session := range sessions {
		items = append(items, newAPIAccountSessionResponse(session, currentSessionID, now))
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, apiAccountSessionListResponse{Items: items})

	return nil
}

// APIRevokeAccountSession revokes one stored session for the current account.
//
//	@Summary		Revoke account session
//	@Description	Soft-revokes one browser session owned by the authenticated user.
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
//	@Router			/api/v1/account/sessions/{id} [delete]
func (h *AccountHandler) APIRevokeAccountSession(w http.ResponseWriter, r *http.Request) error {
	path := apiAccountSessionPathRequest{ID: r.PathValue("id")}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	currentSessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	if err := h.authService.RevokeUserSession(r.Context(), userID, path.ID); err != nil {
		if errors.Is(err, repository.ErrSessionNotFound) {
			return api.Error(http.StatusNotFound, "session_not_found", "Session not found", "The requested session was not found.") //nolint:wrapcheck
		}

		return fmt.Errorf("revoke account session: %w", err)
	}

	if path.ID == currentSessionID {
		h.authCookies.ClearSession(w)
	}

	api.WriteNoContent(w)

	return nil
}

func newAPIAccountSessionResponse(session *model.Session, currentSessionID string, now time.Time) apiAccountSessionResponse {
	return apiAccountSessionResponse{
		ID:         session.ID,
		Current:    session.ID == currentSessionID,
		Status:     accountSessionStatus(session, now),
		UserAgent:  session.UserAgent,
		IPAddress:  session.IPAddress,
		CreatedAt:  session.CreatedAt,
		LastSeenAt: session.LastSeenAt,
		ExpiresAt:  session.ExpiresAt,
		RevokedAt:  session.RevokedAt,
	}
}

func accountSessionStatus(session *model.Session, now time.Time) string {
	if session.RevokedAt != nil {
		return accountSessionStatusRevoked
	}

	if !session.ExpiresAt.After(now) {
		return accountSessionStatusExpired
	}

	return accountSessionStatusActive
}

// APIChangeEmail requests an email address change.
//
//	@Summary		Request email change
//	@Description	Stores a pending email address and sends a verification message. The account email changes only after token verification.
//	@Tags			account
//	@Produce		json
//	@Param			request	body	apiChangeEmailRequest	true	"Email change request"
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	model.UserResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/account/email [patch]
func (h *AccountHandler) APIChangeEmail(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load account user: %w", err)
	}

	var userEmail apiChangeEmailRequest

	err = api.DecodeJSON(r, &userEmail)
	if err != nil {
		return err //nolint:wrapcheck
	}

	userEmail.Email = strings.TrimSpace(strings.ToLower(userEmail.Email))
	if err := api.Validate(userEmail); err != nil {
		return err //nolint:wrapcheck
	}

	user, err = h.authService.RequestEmailChange(r.Context(), user, userEmail.Email)
	if err != nil {
		slog.WarnContext(r.Context(), "api email change failed", "error", err, "user_id", userID)

		switch {
		case errors.Is(err, service.ErrEmailAlreadyExists):
			return api.Validation(map[string]string{"email": "email already exists"}) //nolint:wrapcheck
		case errors.Is(err, service.ErrEmailAlreadySet):
			return api.Validation(map[string]string{"email": "email is already set to this value"}) //nolint:wrapcheck
		default:
			return fmt.Errorf("request email change: %w", err)
		}
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, model.NewUserResponse(user))

	return nil
}

// APIChangePassword changes the current user's password.
//
//	@Summary		Change password
//	@Description	Changes password for an authenticated password account.
//	@Tags			account
//	@Produce		json
//	@Param			request	body	apiChangePasswordRequest	true	"Password change request"
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	model.UserResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/account/password [post]
func (h *AccountHandler) APIChangePassword(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	var body apiChangePasswordRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	user, err := h.userService.UpdatePassword(r.Context(), userID, sessionID, body.CurrentPassword, body.NewPassword)
	if err != nil {
		slog.WarnContext(r.Context(), "api password change failed", "error", err, "user_id", userID)

		switch {
		case errors.Is(err, service.ErrInvalidCurrentPassword):
			return api.Validation(map[string]string{"current_password": "current password is incorrect"}) //nolint:wrapcheck
		case errors.Is(err, service.ErrPasswordlessPasswordUpdate):
			return api.Validation(map[string]string{"password": "passwordless account cannot update password"}) //nolint:wrapcheck
		default:
			return fmt.Errorf("change password: %w", err)
		}
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, model.NewUserResponse(user))

	return nil
}

// APISetPassword sets password auth for a passwordless account.
//
//	@Summary		Set password
//	@Description	Adds password authentication to the authenticated user's account.
//	@Tags			account
//	@Produce		json
//	@Param			request	body	apiSetPasswordRequest	true	"Password set request"
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	model.UserResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/account/password/set [post]
func (h *AccountHandler) APISetPassword(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	var body apiSetPasswordRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	user, err := h.authService.SetPassword(r.Context(), userID, body.NewPassword)
	if err != nil {
		slog.WarnContext(r.Context(), "api set password failed", "error", err, "user_id", userID)

		switch {
		case errors.Is(err, service.ErrPasswordAlreadySet):
			return api.Validation(map[string]string{"new_password": "password already set"}) //nolint:wrapcheck
		default:
			return fmt.Errorf("set password: %w", err)
		}
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, model.NewUserResponse(user))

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
//	@Router			/api/v1/account/password [delete]
func (h *AccountHandler) APIRemovePassword(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)
	sessionID := ctxkeys.Get(r.Context(), ctxkeys.SessionID)

	if _, err := h.authService.RemovePassword(r.Context(), userID, sessionID); err != nil {
		slog.WarnContext(r.Context(), "api remove password failed", "error", err, "user_id", userID)

		switch {
		case errors.Is(err, service.ErrAlreadyPasswordless):
			return api.Validation(map[string]string{"password": "account is already passwordless"}) //nolint:wrapcheck
		case errors.Is(err, service.ErrLastSignInMethod):
			return api.Error(http.StatusUnprocessableEntity, "last_sign_in_method", "Last sign-in method", "Add another sign-in method before removing this one.") //nolint:wrapcheck
		case errors.Is(err, service.ErrRecentAuthRequired):
			return api.Error(http.StatusForbidden, "recent_auth_required", "Recent authentication required", "Sign in again before changing sign-in methods.") //nolint:wrapcheck
		}

		return fmt.Errorf("remove password: %w", err)
	}

	api.WriteNoContent(w)

	return nil
}

// APIAvatar streams the authenticated user's profile avatar.
//
//	@Summary		Get avatar
//	@Description	Streams the authenticated user's profile avatar. Supports conditional requests and returns 304 when the cached avatar is current.
//	@Tags			account
//	@Produce		octet-stream
//	@Security		SessionCookie
//	@Success		200	{file}	file
//	@Success		304	"Not Modified"
//	@Failure		401	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/account/avatar [get]
func (h *AccountHandler) APIAvatar(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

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
	w.Header().Set("Cache-Control", "private, no-cache")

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

	if _, err := io.Copy(w, object.Body); err != nil {
		return fmt.Errorf("stream account avatar: %w", err)
	}

	return nil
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
//	@Router			/api/v1/account/avatar [post]
func (h *AccountHandler) APIUploadAvatar(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	r.Body = http.MaxBytesReader(w, r.Body, avatarMaxBytes)

	if err := r.ParseMultipartForm(avatarMaxBytes); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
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

		slog.ErrorContext(r.Context(), "api avatar upload failed", "error", err, "user_id", userID)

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
//	@Router			/api/v1/account/avatar [delete]
func (h *AccountHandler) APIDeleteAvatar(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	if err := h.fileService.DeleteUserAvatar(r.Context(), userID); err != nil {
		slog.ErrorContext(r.Context(), "api avatar delete failed", "error", err, "user_id", userID)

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
//	@Router			/api/v1/account [delete]
func (h *AccountHandler) APIDeleteAccount(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	var body apiDeleteAccountRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	body.DeleteConfirmation = strings.TrimSpace(body.DeleteConfirmation)
	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	if err := h.userService.DeleteAccount(r.Context(), userID); err != nil {
		slog.ErrorContext(r.Context(), "api account delete failed", "error", err, "user_id", userID)

		if errors.Is(err, service.ErrActiveSubscription) {
			return api.Error(http.StatusConflict, "active_subscription", "Active subscription", "Cancel your paid subscription before deleting your account.") //nolint:wrapcheck
		}

		return fmt.Errorf("delete account: %w", err)
	}

	sessionToken, _ := h.authCookies.SessionToken(r)
	if err := h.authService.RevokeSession(r.Context(), sessionToken); err != nil {
		slog.WarnContext(r.Context(), "failed to revoke deleted account session", "error", err, "user_id", userID)
	}

	h.authCookies.ClearSession(w)
	api.WriteNoContent(w)

	return nil
}
