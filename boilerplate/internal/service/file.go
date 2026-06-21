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
	// Generate unique filename
	ext := filepath.Ext(header.Filename)
	filename := fmt.Sprintf("%s%s", uuid.New().String(), ext)

	// Generate storage path with public/private prefix
	prefix := "private"
	if isPublic {
		prefix = "public"
	}

	folderName := fileType + "s" // avatar -> avatars
	storagePath := filepath.Join(prefix, folderName, filename)

	// Save file to storage
	err := s.storage.Save(ctx, storagePath, file)
	if err != nil {
		return nil, fmt.Errorf("failed to save file: %w", err)
	}

	// Create database record
	fileModel := &model.File{
		ID:           uuid.New().String(),
		UserID:       userID,
		OwnerType:    ownerType,
		OwnerID:      ownerID,
		Type:         fileType,
		Filename:     filename,
		OriginalName: header.Filename,
		MimeType:     header.Header.Get("Content-Type"),
		Size:         header.Size,
		StoragePath:  storagePath,
		Public:       isPublic,
		CreatedAt:    time.Now(),
	}

	err = s.fileRepo.Create(ctx, fileModel)
	if err != nil {
		// If DB insert fails, try to cleanup the uploaded file
		delErr := s.storage.Delete(ctx, storagePath)
		if delErr != nil {
			slog.ErrorContext(ctx, "failed to delete file from storage during cleanup", "error", delErr, "path", storagePath)
		}

		return nil, fmt.Errorf("failed to create file record: %w", err)
	}

	return fileModel, nil
}

// Avatar retrieves the avatar for an owner (user, etc.)
func (s *FileService) Avatar(ctx context.Context, ownerType, ownerID string) (*model.File, error) {
	file, err := s.fileRepo.FileByType(ctx, ownerType, ownerID, model.FileTypeAvatar)
	if err != nil {
		return nil, fmt.Errorf("get avatar file: %w", err)
	}

	return file, nil
}

// URL returns the appropriate URL for a file (public or presigned)
func (s *FileService) URL(ctx context.Context, file *model.File) string {
	if file == nil {
		return ""
	}

	// Use richer storage URLs when the backend supports presigning.
	presignedStorage, ok := s.storage.(presignedFileStorage)
	if ok {
		if file.Public {
			// Public files: presigned URL with long expiry (7 days)
			return presignedStorage.PublicURL(ctx, file.StoragePath)
		}
		// Private files: presigned URL with short expiry (1 hour)
		url, err := presignedStorage.PresignedURL(ctx, file.StoragePath, presignedStorage.GetPresignExpiryPrivate())
		if err != nil {
			// Fallback to public URL if presigning fails
			return presignedStorage.PublicURL(ctx, file.StoragePath)
		}

		return url
	}

	// Local storage or other: use default URL method
	return s.storage.URL(ctx, file.StoragePath)
}

// Delete removes a file from storage and database
func (s *FileService) Delete(ctx context.Context, fileID string) error {
	// Get file record
	file, err := s.fileRepo.ByID(ctx, fileID)
	if err != nil {
		return fmt.Errorf("failed to get file: %w", err)
	}

	// Delete from storage (best effort)
	delErr := s.storage.Delete(ctx, file.StoragePath)
	if delErr != nil {
		slog.ErrorContext(ctx, "failed to delete file from storage", "error", delErr, "path", file.StoragePath)
	}

	// Delete from database
	err = s.fileRepo.Delete(ctx, fileID)
	if err != nil {
		return fmt.Errorf("failed to delete file record: %w", err)
	}

	return nil
}

// DeleteUserAvatar deletes the user's avatar
func (s *FileService) DeleteUserAvatar(ctx context.Context, userID string) error {
	file, err := s.Avatar(ctx, "user", userID)
	if err != nil {
		if errors.Is(err, repository.ErrFileNotFound) {
			return nil // No avatar to delete
		}

		return err
	}

	return s.Delete(ctx, file.ID)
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

	for _, file := range files {
		err = s.storage.Delete(ctx, file.StoragePath)
		if err != nil {
			// Log but continue - physical file may already be gone
			slog.WarnContext(ctx, "failed to delete file from storage", "storage_path", file.StoragePath, "error", err)
		}
	}

	return nil
}

func (s *FileService) GetStorage() fileStorage {
	return s.storage
}