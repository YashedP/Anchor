package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/storage"
)

type FileService struct {
	fileRepo repository.FileRepository
	storage  fileStorage
}

type fileStorage interface {
	Save(ctx context.Context, path string, file io.Reader) error
	Delete(ctx context.Context, path string) error
	URL(ctx context.Context, path string) string
}

type presignedFileStorage interface {
	PublicURL(ctx context.Context, path string) string
	PresignedURL(ctx context.Context, path string, expiry time.Duration) (string, error)
	GetPresignExpiryPrivate() time.Duration
}

func NewFileService(fileRepo repository.FileRepository, storage storage.Storage) *FileService {
	return &FileService{
		fileRepo: fileRepo,
		storage:  storage,
	}
}

// Upload uploads a file and creates a database record
// Note: File validation (type, size, content) should be done by the caller before calling Upload
func (s *FileService) Upload(ctx context.Context, userID, ownerType, ownerID, fileType string, file multipart.File, header *multipart.FileHeader, isPublic bool) (*model.File, error) {
	fileModel := newFileModel(userID, ownerType, ownerID, fileType, header, isPublic)

	if err := s.storage.Save(ctx, fileModel.StoragePath, file); err != nil {
		return nil, fmt.Errorf("failed to save file: %w", err)
	}

	err := s.fileRepo.Create(ctx, fileModel)
	if err != nil {
		// If DB insert fails, try to cleanup the uploaded file
		delErr := s.storage.Delete(ctx, fileModel.StoragePath)
		if delErr != nil {
			slog.ErrorContext(ctx, "failed to delete file from storage during cleanup", "error", delErr, "path", fileModel.StoragePath)
		}

		return nil, fmt.Errorf("failed to create file record: %w", err)
	}

	return fileModel, nil
}

func (s *FileService) ReplaceAvatar(
	ctx context.Context,
	userID string,
	file multipart.File,
	header *multipart.FileHeader,
) (*model.File, error) {
	replacement := newFileModel(userID, "user", userID, model.FileTypeAvatar, header, true)

	if err := s.storage.Save(ctx, replacement.StoragePath, file); err != nil {
		return nil, fmt.Errorf("save replacement avatar: %w", err)
	}

	previous, err := s.fileRepo.ReplaceAvatar(ctx, replacement)
	if err != nil {
		if cleanupErr := s.storage.Delete(ctx, replacement.StoragePath); cleanupErr != nil {
			slog.WarnContext(ctx, "failed to clean up replacement avatar", "error", cleanupErr, "path", replacement.StoragePath)
		}

		return nil, fmt.Errorf("replace avatar record: %w", err)
	}

	if previous != nil {
		if cleanupErr := s.storage.Delete(ctx, previous.StoragePath); cleanupErr != nil {
			slog.WarnContext(ctx, "failed to delete previous avatar", "error", cleanupErr, "path", previous.StoragePath)
		}
	}

	return replacement, nil
}

func newFileModel(
	userID, ownerType, ownerID, fileType string,
	header *multipart.FileHeader,
	isPublic bool,
) *model.File {
	ext := filepath.Ext(header.Filename)
	filename := fmt.Sprintf("%s%s", uuid.New().String(), ext)

	prefix := "private"
	if isPublic {
		prefix = "public"
	}

	return &model.File{
		ID:           uuid.New().String(),
		UserID:       userID,
		OwnerType:    ownerType,
		OwnerID:      ownerID,
		Type:         fileType,
		Filename:     filename,
		OriginalName: header.Filename,
		MimeType:     header.Header.Get("Content-Type"),
		Size:         header.Size,
		StoragePath:  filepath.Join(prefix, fileType+"s", filename),
		Public:       isPublic,
		CreatedAt:    time.Now(),
	}
}

// Avatar retrieves the avatar for an owner (user, etc.)
func (s *FileService) Avatar(ctx context.Context, userID, ownerType, ownerID string) (*model.File, error) {
	file, err := s.fileRepo.FileByType(ctx, userID, ownerType, ownerID, model.FileTypeAvatar)
	if err != nil {
		return nil, fmt.Errorf("get avatar file: %w", err)
	}

	return file, nil
}

// URL returns the appropriate URL for a file (public or presigned).
func (s *FileService) URL(ctx context.Context, file *model.File) (string, error) {
	if file == nil {
		return "", nil
	}

	// Use richer storage URLs when the backend supports presigning.
	presignedStorage, ok := s.storage.(presignedFileStorage)
	if ok {
		if file.Public {
			// Public files: presigned URL with long expiry (7 days)
			return presignedStorage.PublicURL(ctx, file.StoragePath), nil
		}
		// Private files: presigned URL with short expiry (1 hour)
		url, err := presignedStorage.PresignedURL(ctx, file.StoragePath, presignedStorage.GetPresignExpiryPrivate())
		if err != nil {
			return "", fmt.Errorf("presign private file URL: %w", err)
		}

		return url, nil
	}

	// Local storage or other: use default URL method
	return s.storage.URL(ctx, file.StoragePath), nil
}

// Delete removes a file from storage and database
func (s *FileService) Delete(ctx context.Context, userID, fileID string) error {
	// Get file record
	file, err := s.fileRepo.ByID(ctx, userID, fileID)
	if err != nil {
		return fmt.Errorf("failed to get file: %w", err)
	}

	// Delete from storage (best effort)
	delErr := s.storage.Delete(ctx, file.StoragePath)
	if delErr != nil {
		slog.ErrorContext(ctx, "failed to delete file from storage", "error", delErr, "path", file.StoragePath)
	}

	// Delete from database
	err = s.fileRepo.Delete(ctx, userID, fileID)
	if err != nil {
		return fmt.Errorf("failed to delete file record: %w", err)
	}

	return nil
}

// DeleteUserAvatar deletes the user's avatar
func (s *FileService) DeleteUserAvatar(ctx context.Context, userID string) error {
	file, err := s.Avatar(ctx, userID, "user", userID)
	if err != nil {
		if errors.Is(err, repository.ErrFileNotFound) {
			return nil // No avatar to delete
		}

		return err
	}

	return s.Delete(ctx, userID, file.ID)
}

// AllUserFiles retrieves all files owned by a user (regardless of owner_type)
func (s *FileService) AllUserFiles(ctx context.Context, userID string) ([]*model.File, error) {
	files, err := s.fileRepo.AllUserFiles(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list user files: %w", err)
	}

	return files, nil
}

// DeleteAllUserFilesFromStorage deletes all user files owned by a user
func (s *FileService) DeleteAllUserFilesFromStorage(ctx context.Context, userID string) error {
	files, err := s.fileRepo.AllUserFiles(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to get user files: %w", err)
	}

	return s.DeleteFilesFromStorage(ctx, files)
}

func (s *FileService) DeleteFilesFromStorage(ctx context.Context, files []*model.File) error {
	for _, file := range files {
		err := s.storage.Delete(ctx, file.StoragePath)
		if err != nil {
			// Log but continue - physical file may already be gone
			slog.WarnContext(ctx, "failed to delete file from storage", "storage_path", file.StoragePath, "error", err)
		}
	}

	return nil
}
