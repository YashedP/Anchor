//nolint:testpackage // Package-local test exercises the file-service transaction choreography.
package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/textproto"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
)

var (
	errAvatarSave      = errors.New("avatar save failed")
	errAvatarSwap      = errors.New("avatar swap failed")
	errOldAvatarDelete = errors.New("old avatar delete failed")
	errPrivatePresign  = errors.New("private presign failed")
)

const oldAvatarPath = "public/avatars/old.png"

func TestReplaceAvatarFailureAndCleanupBehavior(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		saveErr          error
		swapErr          error
		previous         *model.File
		wantSwapCalled   bool
		wantDeletedNew   bool
		wantDeletedOld   bool
		wantError        bool
		oldDeleteFailure bool
	}{
		{
			name:      "storage failure preserves database",
			saveErr:   errAvatarSave,
			wantError: true,
		},
		{
			name:           "database failure cleans new object",
			swapErr:        errAvatarSwap,
			wantSwapCalled: true,
			wantDeletedNew: true,
			wantError:      true,
		},
		{
			name:           "success cleans previous object",
			previous:       &model.File{StoragePath: oldAvatarPath},
			wantSwapCalled: true,
			wantDeletedOld: true,
		},
		{
			name:             "old object cleanup failure does not fail replacement",
			previous:         &model.File{StoragePath: oldAvatarPath},
			wantSwapCalled:   true,
			wantDeletedOld:   true,
			oldDeleteFailure: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			repo := &stubFileRepository{previous: test.previous, replaceErr: test.swapErr}
			storage := &recordingStorage{saveErr: test.saveErr, failOldDelete: test.oldDeleteFailure}
			service := NewFileService(repo, storage)
			header := &multipart.FileHeader{
				Filename: "avatar.png",
				Size:     3,
				Header:   textproto.MIMEHeader{"Content-Type": []string{"image/png"}},
			}

			file := &multipartBuffer{Reader: bytes.NewReader([]byte("png"))}
			replacement, err := service.ReplaceAvatar(context.Background(), "user", file, header)

			if (err != nil) != test.wantError {
				t.Fatalf("error = %v, wantError %t", err, test.wantError)
			}

			if repo.replaceCalled != test.wantSwapCalled {
				t.Fatalf("swap called = %t, want %t", repo.replaceCalled, test.wantSwapCalled)
			}

			deletedNew := replacement == nil && len(storage.deleted) > 0 && storage.deleted[0] != oldAvatarPath
			if deletedNew != test.wantDeletedNew {
				t.Fatalf("new object deleted = %t, want %t; paths=%v", deletedNew, test.wantDeletedNew, storage.deleted)
			}

			deletedOld := false

			for _, path := range storage.deleted {
				if path == oldAvatarPath {
					deletedOld = true
				}
			}

			if deletedOld != test.wantDeletedOld {
				t.Fatalf("old object deleted = %t, want %t; paths=%v", deletedOld, test.wantDeletedOld, storage.deleted)
			}
		})
	}
}

func TestPrivateFileURLDoesNotFallbackToPublicURL(t *testing.T) {
	t.Parallel()

	storage := &recordingStorage{presignErr: errPrivatePresign}
	service := NewFileService(&stubFileRepository{}, storage)

	url, err := service.URL(t.Context(), &model.File{
		StoragePath: "private/documents/report.pdf",
		Public:      false,
	})
	if !errors.Is(err, errPrivatePresign) {
		t.Fatalf("expected presign error, got %v", err)
	}

	if url != "" {
		t.Fatalf("private URL = %q, want empty", url)
	}

	if storage.publicURLCalls != 0 {
		t.Fatalf("public URL fallback called %d times", storage.publicURLCalls)
	}
}

type multipartBuffer struct {
	*bytes.Reader
}

func (multipartBuffer) Close() error {
	return nil
}

type recordingStorage struct {
	saveErr        error
	failOldDelete  bool
	deleted        []string
	presignErr     error
	publicURLCalls int
}

func (s *recordingStorage) Save(context.Context, string, io.Reader) error {
	return s.saveErr
}

func (s *recordingStorage) Delete(_ context.Context, path string) error {
	s.deleted = append(s.deleted, path)
	if s.failOldDelete && path == oldAvatarPath {
		return errOldAvatarDelete
	}

	return nil
}

func (s *recordingStorage) URL(context.Context, string) string {
	return ""
}

func (s *recordingStorage) PublicURL(context.Context, string) string {
	s.publicURLCalls++

	return "https://public.example/file"
}

func (s *recordingStorage) PresignedURL(context.Context, string, time.Duration) (string, error) {
	if s.presignErr != nil {
		return "", s.presignErr
	}

	return "https://private.example/file", nil
}

func (s *recordingStorage) GetPresignExpiryPrivate() time.Duration {
	return time.Hour
}

type stubFileRepository struct {
	previous      *model.File
	replaceErr    error
	replaceCalled bool
}

func (r *stubFileRepository) Create(context.Context, *model.File) error {
	return nil
}

func (r *stubFileRepository) ByID(context.Context, string, string) (*model.File, error) {
	return nil, repository.ErrFileNotFound
}

func (r *stubFileRepository) FileByType(context.Context, string, string, string, string) (*model.File, error) {
	return nil, repository.ErrFileNotFound
}

func (r *stubFileRepository) Files(context.Context, string, string, string) ([]*model.File, error) {
	return nil, nil
}

func (r *stubFileRepository) AllUserFiles(context.Context, string) ([]*model.File, error) {
	return nil, nil
}

func (r *stubFileRepository) Delete(context.Context, string, string) error {
	return nil
}

func (r *stubFileRepository) ReplaceAvatar(context.Context, *model.File) (*model.File, error) {
	r.replaceCalled = true

	return r.previous, r.replaceErr
}
