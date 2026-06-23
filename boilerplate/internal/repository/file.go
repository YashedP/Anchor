package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
)

var ErrFileNotFound = errors.New("file not found")

const fileColumns = "id, user_id, owner_type, owner_id, type, filename, original_name, mime_type, size, storage_path, public, created_at"

// FileRepository defines persistence operations for files.
// consumeriface:ignore
type FileRepository interface {
	Create(ctx context.Context, file *model.File) error
	ByID(ctx context.Context, userID, id string) (*model.File, error)
	FileByType(ctx context.Context, userID, ownerType, ownerID, fileType string) (*model.File, error)
	Files(ctx context.Context, userID, ownerType, ownerID string) ([]*model.File, error)
	AllUserFiles(ctx context.Context, userID string) ([]*model.File, error)
	Delete(ctx context.Context, userID, id string) error
	ReplaceAvatar(ctx context.Context, file *model.File) (*model.File, error)
}

func (r *fileRepository) ReplaceAvatar(ctx context.Context, file *model.File) (*model.File, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin avatar replacement transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	previous := &model.File{}

	err = tx.GetContext(ctx, previous, `
		SELECT `+fileColumns+`
		FROM files
		WHERE user_id = $1 AND owner_type = $2 AND owner_id = $3 AND type = $4
		LIMIT 1
	`, file.UserID, file.OwnerType, file.OwnerID, model.FileTypeAvatar)
	if errors.Is(err, sql.ErrNoRows) {
		previous = nil
	} else if err != nil {
		return nil, fmt.Errorf("load previous avatar: %w", err)
	}

	if previous != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE id = $1 AND user_id = $2`, previous.ID, file.UserID); err != nil {
			return nil, fmt.Errorf("delete previous avatar record: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO files (
			id, user_id, owner_type, owner_id, type, filename, original_name,
			mime_type, size, storage_path, public, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	`,
		file.ID,
		file.UserID,
		file.OwnerType,
		file.OwnerID,
		file.Type,
		file.Filename,
		file.OriginalName,
		file.MimeType,
		file.Size,
		file.StoragePath,
		file.Public,
		file.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("insert replacement avatar: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit avatar replacement transaction: %w", err)
	}

	return previous, nil
}

type fileRepository struct {
	db *sqlx.DB
}

var _ FileRepository = (*fileRepository)(nil)

//nolint:funcorder // Constructor remains beside the repository declaration.
func NewFileRepository(db *sqlx.DB) *fileRepository {
	return &fileRepository{db: db}
}

func (r *fileRepository) Create(ctx context.Context, file *model.File) error {
	query := `INSERT INTO files (id, user_id, owner_type, owner_id, type, filename, original_name, mime_type, size, storage_path, public, created_at)
	          VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`

	_, err := r.db.ExecContext(ctx, query,
		file.ID,
		file.UserID,
		file.OwnerType,
		file.OwnerID,
		file.Type,
		file.Filename,
		file.OriginalName,
		file.MimeType,
		file.Size,
		file.StoragePath,
		file.Public,
		file.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("create file record: %w", err)
	}

	return nil
}

func (r *fileRepository) ByID(ctx context.Context, userID, id string) (*model.File, error) {
	file := &model.File{}
	query := `SELECT ` + fileColumns + ` FROM files WHERE id = $1 AND user_id = $2`

	err := r.db.GetContext(ctx, file, query, id, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFileNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("get file by id: %w", err)
	}

	return file, nil
}

func (r *fileRepository) FileByType(ctx context.Context, userID, ownerType, ownerID, fileType string) (*model.File, error) {
	file := &model.File{}
	query := `SELECT ` + fileColumns + ` FROM files WHERE user_id = $1 AND owner_type = $2 AND owner_id = $3 AND type = $4 ORDER BY created_at DESC LIMIT 1`

	err := r.db.GetContext(ctx, file, query, userID, ownerType, ownerID, fileType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFileNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("get file by type: %w", err)
	}

	return file, nil
}

func (r *fileRepository) Files(ctx context.Context, userID, ownerType, ownerID string) ([]*model.File, error) {
	var files []*model.File

	query := `SELECT ` + fileColumns + ` FROM files WHERE user_id = $1 AND owner_type = $2 AND owner_id = $3`

	err := r.db.SelectContext(ctx, &files, query, userID, ownerType, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list files by owner: %w", err)
	}

	return files, nil
}

func (r *fileRepository) AllUserFiles(ctx context.Context, userID string) ([]*model.File, error) {
	var files []*model.File

	query := `SELECT ` + fileColumns + ` FROM files WHERE user_id = $1 ORDER BY created_at DESC`

	err := r.db.SelectContext(ctx, &files, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list user files: %w", err)
	}

	return files, nil
}

func (r *fileRepository) Delete(ctx context.Context, userID, id string) error {
	query := `DELETE FROM files WHERE id = $1 AND user_id = $2`

	result, err := r.db.ExecContext(ctx, query, id, userID)
	if err != nil {
		return fmt.Errorf("delete file record: %w", err)
	}

	return requireAffected(result, ErrFileNotFound)
}
