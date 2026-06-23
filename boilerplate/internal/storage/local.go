package storage

//nolint:godox // The local-storage validation TODO remains intentionally tracked.
// TODO: Validate that local storage works.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	localDirMode   = 0o755
	LocalRoot      = "uploads"
	LocalURLPrefix = "/uploads/"
)

var ErrInvalidLocalPath = errors.New("invalid local storage path")

var _ Storage = (*LocalStorage)(nil)

// LocalStorage stores files on the local filesystem for development.
type LocalStorage struct {
	root string
}

// NewLocalStorage creates local storage rooted at the provided directory.
func NewLocalStorage(root string) (*LocalStorage, error) {
	if err := os.MkdirAll(filepath.Join(root, "public"), localDirMode); err != nil {
		return nil, fmt.Errorf("create local storage root: %w", err)
	}

	return &LocalStorage{root: root}, nil
}

func (s *LocalStorage) Save(_ context.Context, path string, file io.Reader) error {
	target, err := s.resolve(path)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(target), localDirMode); err != nil {
		return fmt.Errorf("create local storage directory: %w", err)
	}

	out, err := os.Create(target)
	if err != nil {
		return fmt.Errorf("create local storage file: %w", err)
	}

	defer func() {
		_ = out.Close()
	}()

	if _, err := io.Copy(out, file); err != nil {
		return fmt.Errorf("write local storage file: %w", err)
	}

	return nil
}

func (s *LocalStorage) Delete(_ context.Context, path string) error {
	target, err := s.resolve(path)
	if err != nil {
		return err
	}

	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete local storage file: %w", err)
	}

	return nil
}

func (s *LocalStorage) URL(_ context.Context, path string) string {
	cleanPath := filepath.ToSlash(filepath.Clean(path))

	publicPath, found := strings.CutPrefix(cleanPath, "public/")
	if !found {
		return ""
	}

	return LocalURLPrefix + publicPath
}

func (s *LocalStorage) resolve(path string) (string, error) {
	cleanPath := filepath.Clean(path)
	if cleanPath == "." || filepath.IsAbs(cleanPath) || cleanPath == ".." || strings.HasPrefix(cleanPath, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q", ErrInvalidLocalPath, path)
	}

	return filepath.Join(s.root, cleanPath), nil
}
