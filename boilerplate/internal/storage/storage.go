package storage

import (
	"context"
	"io"
	"time"
)

// Storage defines the interface for file storage operations.
// consumeriface:ignore
type Storage interface {
	PutObject(ctx context.Context, key string, body io.Reader, opts PutObjectOptions) error
	GetObject(ctx context.Context, key string) (*Object, error)
	DeleteObject(ctx context.Context, key string) error
}

type PutObjectOptions struct {
	ContentType  string
	CacheControl string
}

type Object struct {
	Body          io.ReadCloser
	ContentType   string
	ContentLength int64
	ETag          string
	LastModified  time.Time
}
