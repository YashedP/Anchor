package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

const (
	FileTypeAvatar = "avatar"
)

type File struct {
	ID           string         `db:"id"`
	UserID       string         `db:"user_id"`    // Who owns/created this file
	OwnerType    string         `db:"owner_type"` // "user", "goal", etc.
	OwnerID      string         `db:"owner_id"`   // Polymorphic FK
	Type         string         `db:"type"`
	Filename     string         `db:"filename"`
	OriginalName string         `db:"original_name"`
	MimeType     string         `db:"mime_type"`
	Size         int64          `db:"size"`
	StoragePath  string         `db:"storage_path"`
	CreatedAt    timestamp.Time `db:"created_at"`
}
