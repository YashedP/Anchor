package api

import (
	"errors"
	"fmt"

	"github.com/YashedP/go-boilerplate/internal/validation"
)

func Validate(request any) error {
	err := validation.Validate(request)
	if err == nil {
		return nil
	}

	var validationErr *validation.ValidationError
	if errors.As(err, &validationErr) {
		return Validation(validationErr.Fields())
	}

	return fmt.Errorf("validate api request: %w", err)
}

func ValidationField(field string, message string) error {
	if err := validation.Field(field, message); err != nil {
		return fmt.Errorf("validate api field %s: %w", field, err)
	}

	return nil
}
