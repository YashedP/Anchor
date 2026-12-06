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

const fileColumns = "id, user_id, owner_type, owner_id, type, filename, original_name, mime_type, size, storage_path, created_at"

// FileRepository defines persistence operations for files.
// consumeriface:ignore
type FileRepository interface {
	ByID(ctx context.Context, userID, id string) (*model.File, error)
	FileByType(ctx context.Context, userID, ownerType, ownerID string, fileType model.FileType) (*model.File, error)
	AllUserFiles(ctx context.Context, userID string) ([]*model.File, error)
	Delete(ctx context.Context, userID, id string) error
	ReplaceAvatar(ctx context.Context, file *model.File) (*model.File, error)
}

type fileRepository struct {
	db       *sqlx.DB
	accounts AccountLocker
}

var _ FileRepository = (*fileRepository)(nil)

func NewFileRepository(db *sqlx.DB, accounts AccountLocker) *fileRepository {
	return &fileRepository{db: db, accounts: accounts}
}

func (r *fileRepository) ByID(ctx context.Context, userID, id string) (*model.File, error) {
	file := &model.File{}
	query := `SELECT ` + fileColumns + ` FROM files WHERE id = $1 AND user_id = $2`

	err := r.db.GetContext(ctx, file, query, id, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrFileNotFound
	case err != nil:
		return nil, fmt.Errorf("get file by id: %w", err)
	}

	return file, nil
}

func (r *fileRepository) FileByType(ctx context.Context, userID, ownerType, ownerID string, fileType model.FileType) (*model.File, error) {
	file := &model.File{}
	query := `SELECT ` + fileColumns + ` FROM files WHERE user_id = $1 AND owner_type = $2 AND owner_id = $3 AND type = $4 ORDER BY created_at DESC LIMIT 1`

	err := r.db.GetContext(ctx, file, query, userID, ownerType, ownerID, fileType)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrFileNotFound
	case err != nil:
		return nil, fmt.Errorf("get file by type: %w", err)
	}

	return file, nil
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

	return requireAffectedRows(result, ErrFileNotFound)
}

func (r *fileRepository) ReplaceAvatar(ctx context.Context, file *model.File) (*model.File, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin avatar replacement transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockUser(ctx, r.accounts, tx, file.UserID); err != nil {
		return nil, fmt.Errorf("lock avatar owner: %w", err)
	}

	previous := &model.File{}

	err = tx.GetContext(ctx, previous, `
		SELECT `+fileColumns+`
		FROM files
		WHERE user_id = $1 AND owner_type = $2 AND owner_id = $3 AND type = $4
	`, file.UserID, file.OwnerType, file.OwnerID, model.FileTypeAvatar)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		previous = nil
	case err != nil:
		return nil, fmt.Errorf("load previous avatar record: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM files
		WHERE user_id = $1 AND owner_type = $2 AND owner_id = $3 AND type = $4
	`, file.UserID, file.OwnerType, file.OwnerID, model.FileTypeAvatar); err != nil {
		return nil, fmt.Errorf("delete previous avatar record: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO files (
			id, user_id, owner_type, owner_id, type, filename, original_name,
			mime_type, size, storage_path, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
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
		file.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("insert replacement avatar: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit avatar replacement transaction: %w", err)
	}

	return previous, nil
}
