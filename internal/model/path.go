package model

import (
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
)

type PathRequest struct {
	Path string `json:"path" validate:"required"`
}

func (r PathRequest) Validate() error {
	if strings.HasPrefix(r.Path, "/") || strings.Contains(r.Path, "\\") {
		return api.ValidationField("path", "Content paths must be relative and cannot contain path traversal.") //nolint:wrapcheck
	}

	for part := range strings.SplitSeq(r.Path, "/") {
		if part == "" || part == "." || part == ".." {
			return api.ValidationField("path", "Content paths must be relative and cannot contain path traversal.") //nolint:wrapcheck
		}
	}

	return nil
}
