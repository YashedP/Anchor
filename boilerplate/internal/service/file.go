package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"log/slog"
	"mime/multipart"
	"path"
	"time"

	"github.com/disintegration/imaging"
	"github.com/google/uuid"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/storage"
)

const (
	avatarDimension        = 512
	avatarJPEGQuality      = 88
	centerDivisor          = 2
	avatarContentType      = "image/jpeg"
	publicFileCacheControl = "public, max-age=31536000, immutable"
)

type FileService struct {
	fileRepo repository.FileRepository
	storage  storage.Storage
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
	fileModel := newFileModel(userID, ownerType, ownerID, fileType, header.Filename, header.Header.Get("Content-Type"), header.Size, path.Ext(header.Filename), isPublic)

	if err := s.storage.PutObject(ctx, fileModel.StoragePath, file, putOptions(fileModel)); err != nil {
		return nil, fmt.Errorf("failed to save file: %w", err)
	}

	err := s.fileRepo.Create(ctx, fileModel)
	if err != nil {
		// If DB insert fails, try to cleanup the uploaded file
		delErr := s.storage.DeleteObject(ctx, fileModel.StoragePath)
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
	processed, err := processAvatar(file)
	if err != nil {
		return nil, fmt.Errorf("process avatar: %w", err)
	}

	replacement := newFileModel(userID, "user", userID, model.FileTypeAvatar, header.Filename, avatarContentType, int64(len(processed)), ".jpg", true)

	if err := s.storage.PutObject(ctx, replacement.StoragePath, bytes.NewReader(processed), putOptions(replacement)); err != nil {
		return nil, fmt.Errorf("save replacement avatar: %w", err)
	}

	previous, err := s.fileRepo.ReplaceAvatar(ctx, replacement)
	if err != nil {
		if cleanupErr := s.storage.DeleteObject(ctx, replacement.StoragePath); cleanupErr != nil {
			slog.WarnContext(ctx, "failed to clean up replacement avatar", "error", cleanupErr, "path", replacement.StoragePath)
		}

		return nil, fmt.Errorf("replace avatar record: %w", err)
	}

	if previous != nil {
		if cleanupErr := s.storage.DeleteObject(ctx, previous.StoragePath); cleanupErr != nil {
			slog.WarnContext(ctx, "failed to delete previous avatar", "error", cleanupErr, "path", previous.StoragePath)
		}
	}

	return replacement, nil
}

func newFileModel(
	userID, ownerType, ownerID, fileType, originalName, contentType string,
	size int64,
	ext string,
	isPublic bool,
) *model.File {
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
		OriginalName: originalName,
		MimeType:     contentType,
		Size:         size,
		StoragePath:  path.Join(prefix, fileType+"s", filename),
		Public:       isPublic,
		CreatedAt:    time.Now(),
	}
}

func processAvatar(file multipart.File) ([]byte, error) {
	img, err := imaging.Decode(file, imaging.AutoOrientation(true))
	if err != nil {
		return nil, fmt.Errorf("decode avatar image: %w", err)
	}

	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()
	side := min(width, height)
	x0 := bounds.Min.X + (width-side)/centerDivisor
	y0 := bounds.Min.Y + (height-side)/centerDivisor
	src := image.Rect(x0, y0, x0+side, y0+side)
	dst := image.NewRGBA(image.Rect(0, 0, avatarDimension, avatarDimension))

	draw.CatmullRom.Scale(dst, dst.Bounds(), img, src, draw.Over, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: avatarJPEGQuality}); err != nil {
		return nil, fmt.Errorf("encode avatar jpeg: %w", err)
	}

	return buf.Bytes(), nil
}

func putOptions(file *model.File) storage.PutObjectOptions {
	opts := storage.PutObjectOptions{ContentType: file.MimeType}
	if file.Public {
		opts.CacheControl = publicFileCacheControl
	}

	return opts
}

// Avatar retrieves the avatar for an owner (user, etc.)
func (s *FileService) Avatar(ctx context.Context, userID, ownerType, ownerID string) (*model.File, error) {
	file, err := s.fileRepo.FileByType(ctx, userID, ownerType, ownerID, model.FileTypeAvatar)
	if err != nil {
		return nil, fmt.Errorf("get avatar file: %w", err)
	}

	return file, nil
}

// URL returns the app-owned URL for the current user's avatar.
func (s *FileService) URL(_ context.Context, file *model.File) (string, error) {
	if file == nil {
		return "", nil
	}

	if !file.Public {
		return "", nil
	}

	if file.Type != model.FileTypeAvatar {
		return "", nil
	}

	return "/api/v1/account/avatar", nil
}

func (s *FileService) Open(ctx context.Context, file *model.File) (*storage.Object, error) {
	object, err := s.storage.GetObject(ctx, file.StoragePath)
	if err != nil {
		return nil, fmt.Errorf("get file object: %w", err)
	}

	return object, nil
}

// Delete removes a file from storage and database
func (s *FileService) Delete(ctx context.Context, userID, fileID string) error {
	// Get file record
	file, err := s.fileRepo.ByID(ctx, userID, fileID)
	if err != nil {
		return fmt.Errorf("failed to get file: %w", err)
	}

	// Delete from storage (best effort)
	delErr := s.storage.DeleteObject(ctx, file.StoragePath)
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
		err := s.storage.DeleteObject(ctx, file.StoragePath)
		if err != nil {
			// Log but continue - physical file may already be gone
			slog.WarnContext(ctx, "failed to delete file from storage", "storage_path", file.StoragePath, "error", err)
		}
	}

	return nil
}
