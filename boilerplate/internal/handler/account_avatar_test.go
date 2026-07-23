//nolint:wsl_v5 // Endpoint tests keep response assertions grouped for readability.
package handler_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/handler"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/storage"
)

const (
	avatarTestUserID       = "avatar-user-1"
	avatarTestCacheControl = "private, max-age=3600"
	avatarTestETag         = `"avatar-etag"`
)

var errUnexpectedAvatarMethod = errors.New("unexpected avatar service method")

func TestAPIAvatarStreamsCacheableResponse(t *testing.T) {
	t.Parallel()

	lastModified := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	body := &trackingReadCloser{Reader: bytes.NewReader([]byte("avatar"))}
	fileService := &avatarFileService{
		avatar: avatarTestFile(),
		object: &storage.Object{
			Body:          body,
			ContentType:   "image/jpeg",
			ContentLength: 6,
			ETag:          avatarTestETag,
			LastModified:  lastModified,
		},
	}

	response := serveAvatar(t, fileService, nil)

	if response.Code != http.StatusOK || response.Body.String() != "avatar" {
		t.Fatalf("avatar response = %d/%q, want 200/avatar", response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != avatarTestCacheControl ||
		response.Header().Get("ETag") != avatarTestETag ||
		response.Header().Get("Last-Modified") != lastModified.Format(http.TimeFormat) {
		t.Fatalf("avatar cache headers = %#v", response.Header())
	}
	if response.Header().Get("Pragma") != "" {
		t.Fatalf("Pragma = %q, want empty for cacheable avatar", response.Header().Get("Pragma"))
	}
	if vary := response.Header().Get("Vary"); !strings.Contains(vary, "Cookie") {
		t.Fatalf("Vary = %q, want Cookie", vary)
	}
	if !body.closed {
		t.Fatal("avatar object body was not closed")
	}
}

func TestAPIAvatarConditionalRequests(t *testing.T) {
	t.Parallel()

	lastModified := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		headers    map[string]string
		wantStatus int
		wantBody   string
	}{
		{name: "exact etag", headers: map[string]string{"If-None-Match": avatarTestETag}, wantStatus: http.StatusNotModified},
		{name: "weak etag", headers: map[string]string{"If-None-Match": `W/"avatar-etag"`}, wantStatus: http.StatusNotModified},
		{name: "etag list", headers: map[string]string{"If-None-Match": `"other", W/"avatar-etag"`}, wantStatus: http.StatusNotModified},
		{name: "etag wildcard", headers: map[string]string{"If-None-Match": "*"}, wantStatus: http.StatusNotModified},
		{
			name: "etag takes precedence",
			headers: map[string]string{
				"If-None-Match":     `"other"`,
				"If-Modified-Since": lastModified.Add(time.Hour).Format(http.TimeFormat),
			},
			wantStatus: http.StatusOK,
			wantBody:   "avatar",
		},
		{
			name:       "matching modified since",
			headers:    map[string]string{"If-Modified-Since": lastModified.Format(http.TimeFormat)},
			wantStatus: http.StatusNotModified,
		},
		{
			name:       "older modified since",
			headers:    map[string]string{"If-Modified-Since": lastModified.Add(-time.Hour).Format(http.TimeFormat)},
			wantStatus: http.StatusOK,
			wantBody:   "avatar",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			body := &trackingReadCloser{Reader: bytes.NewReader([]byte("avatar"))}
			fileService := &avatarFileService{
				avatar: avatarTestFile(),
				object: &storage.Object{
					Body:          body,
					ContentType:   "image/jpeg",
					ContentLength: 6,
					ETag:          avatarTestETag,
					LastModified:  lastModified,
				},
			}

			response := serveAvatar(t, fileService, test.headers)

			if response.Code != test.wantStatus || response.Body.String() != test.wantBody {
				t.Fatalf("avatar response = %d/%q, want %d/%q", response.Code, response.Body.String(), test.wantStatus, test.wantBody)
			}
			if response.Header().Get("Cache-Control") != avatarTestCacheControl {
				t.Fatalf("Cache-Control = %q, want %q", response.Header().Get("Cache-Control"), avatarTestCacheControl)
			}
			if !body.closed {
				t.Fatal("avatar object body was not closed")
			}
		})
	}
}

func serveAvatar(t *testing.T, fileService *avatarFileService, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	ctx := ctxkeys.Set(context.Background(), ctxkeys.AuthKind, model.AuthKindSession)
	ctx = ctxkeys.Set(ctx, ctxkeys.SessionID, "avatar-session-1")
	ctx = ctxkeys.Set(ctx, ctxkeys.UserID, avatarTestUserID)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/account/avatar", nil)
	for name, value := range headers {
		request.Header.Set(name, value)
	}

	response := httptest.NewRecorder()
	accountHandler := handler.NewAccountHandler(nil, nil, fileService, nil)
	api.Handle(middleware.RequireAPIAuth(accountHandler.APIAvatar)).ServeHTTP(response, request)

	return response
}

func avatarTestFile() *model.File {
	return &model.File{
		UserID:      avatarTestUserID,
		OwnerType:   "user",
		OwnerID:     avatarTestUserID,
		Type:        model.FileTypeAvatar,
		MimeType:    "image/jpeg",
		StoragePath: "users/" + avatarTestUserID + "/avatar.jpg",
	}
}

type avatarFileService struct {
	avatar *model.File
	object *storage.Object
}

func (s *avatarFileService) ReplaceAvatar(context.Context, string, multipart.File, *multipart.FileHeader) (*model.File, error) {
	return nil, errUnexpectedAvatarMethod
}

func (s *avatarFileService) Avatar(context.Context, string, string, string) (*model.File, error) {
	return s.avatar, nil
}

func (s *avatarFileService) Open(context.Context, *model.File) (*storage.Object, error) {
	return s.object, nil
}

func (s *avatarFileService) DeleteUserAvatar(context.Context, string) error {
	return nil
}

type trackingReadCloser struct {
	io.Reader

	closed bool
}

func (r *trackingReadCloser) Close() error {
	r.closed = true

	return nil
}
