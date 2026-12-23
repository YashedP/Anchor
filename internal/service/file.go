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

	"github.com/disintegration/imaging"
	"github.com/google/uuid"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	avatarDimension   = 512
	avatarJPEGQuality = 88
	centerDivisor     = 2
	avatarContentType = "image/jpeg"
)

var ErrInvalidAvatarImage = errors.New("invalid avatar image")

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

type fileModelSpec struct {
	UserID             string
	OwnerType          string
	OwnerID            string
	Type               model.FileType
	Filename           string
	OriginalName       string
	MimeType           string
	Size               int64
	StoragePath        string
	GeneratedExtension string
}

func newFileModel(spec fileModelSpec) *model.File {
	filename := spec.Filename
	if filename == "" {
		filename = fmt.Sprintf("%s%s", uuid.New().String(), spec.GeneratedExtension)
	}

	storagePath := spec.StoragePath
	if storagePath == "" {
		storagePath = path.Join(string(spec.Type)+"s", filename)
	}

	return &model.File{
		ID:           uuid.New().String(),
		UserID:       spec.UserID,
		OwnerType:    spec.OwnerType,
		OwnerID:      spec.OwnerID,
		Type:         spec.Type,
		Filename:     filename,
		OriginalName: spec.OriginalName,
		MimeType:     spec.MimeType,
		Size:         spec.Size,
		StoragePath:  storagePath,
		CreatedAt:    timestamp.Now(),
	}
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

	replacement := newFileModel(fileModelSpec{
		UserID:       userID,
		OwnerType:    "user",
		OwnerID:      userID,
		Type:         model.FileTypeAvatar,
		Filename:     "avatar.jpg",
		OriginalName: header.Filename,
		MimeType:     avatarContentType,
		Size:         int64(len(processed)),
	})
	replacement.StoragePath = path.Join("users", userID, "avatars", replacement.ID+".jpg")

	if err := s.storage.PutObject(ctx, replacement.StoragePath, bytes.NewReader(processed), putOptions(replacement)); err != nil {
		return nil, fmt.Errorf("save replacement avatar: %w", err)
	}

	previous, err := s.fileRepo.ReplaceAvatar(ctx, replacement)
	if err != nil {
		// Nothing tries again, here and below: the object is lost track of.
		if deleteErr := s.storage.DeleteObject(ctx, replacement.StoragePath); deleteErr != nil {
			slog.ErrorContext(ctx, "failed to clean up uncommitted avatar", "storage_path", replacement.StoragePath, "error", logtext.Clean(deleteErr))
			decision.Record(ctx, decision.New(decision.FollowupSkipped, "object_left_behind").LoggedElsewhere())
		}

		return nil, fmt.Errorf("replace avatar record: %w", err)
	}

	if previous != nil && previous.StoragePath != replacement.StoragePath {
		if deleteErr := s.storage.DeleteObject(ctx, previous.StoragePath); deleteErr != nil {
			slog.ErrorContext(ctx, "failed to delete replaced avatar", "storage_path", previous.StoragePath, "error", logtext.Clean(deleteErr))
			decision.Record(ctx, decision.New(decision.FollowupSkipped, "object_left_behind").LoggedElsewhere())
		}
	}

	return replacement, nil
}

func processAvatar(file multipart.File) ([]byte, error) {
	img, err := imaging.Decode(file, imaging.AutoOrientation(true))
	if err != nil {
		return nil, fmt.Errorf("%w: decode avatar image: %w", ErrInvalidAvatarImage, err)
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
	return storage.PutObjectOptions{ContentType: file.MimeType}
}

// Avatar retrieves the avatar for an owner (user, etc.)
func (s *FileService) Avatar(ctx context.Context, userID, ownerType, ownerID string) (*model.File, error) {
	file, err := s.fileRepo.FileByType(ctx, userID, ownerType, ownerID, model.FileTypeAvatar)
	if err != nil {
		return nil, fmt.Errorf("get avatar file: %w", err)
	}

	return file, nil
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
		slog.ErrorContext(ctx, "failed to delete file from storage", "storage_path", file.StoragePath, "error", logtext.Clean(delErr))
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "object_left_behind").LoggedElsewhere())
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
			decision.Record(ctx, decision.New(decision.TreatedAsEmpty, "avatar_not_there"))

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
