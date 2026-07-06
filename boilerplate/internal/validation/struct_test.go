//nolint:testpackage,wsl_v5 // Same-package tests assert ValidationError details and custom validator behavior.
package validation

import (
	"errors"
	"strings"
	"testing"
)

var errContractCustomValidation = errors.New("not a validation error")

func TestValidateUsesPublicFieldNames(t *testing.T) {
	t.Parallel()

	type fieldNameRequest struct {
		JSONName  string `json:"json_name"    validate:"required"`
		QueryName string `query:"query_name"  validate:"required"`
		Ignored   string `json:"-"            query:"-"           validate:"required"`
		Fallback  string `validate:"required"`
	}

	err := Validate(fieldNameRequest{})
	fields := validationFields(t, err)

	wantFields := map[string]string{
		"json_name":  "This field is required.",
		"query_name": "This field is required.",
		"ignored":    "This field is required.",
		"fallback":   "This field is required.",
	}

	for field, message := range wantFields {
		if fields[field] != message {
			t.Fatalf("field %q = %q, want %q; fields = %#v", field, fields[field], message, fields)
		}
	}
}

func TestValidatePublicMessages(t *testing.T) {
	t.Parallel()

	type messageRequest struct {
		Required  string `json:"required"   validate:"required"`
		Email     string `json:"email"      validate:"email"`
		URL       string `json:"url"        validate:"url"`
		UUID      string `json:"uuid"       validate:"uuid4"`
		DateTime  string `json:"date_time"  validate:"datetime=2006-01-02"`
		CIDR      string `json:"cidr"       validate:"cidr"`
		Enum      string `json:"enum"       validate:"oneof=alpha beta"`
		Minimum   int    `json:"minimum"    validate:"min=3"`
		Maximum   int    `json:"maximum"    validate:"max=2"`
		Exact     string `json:"exact"      validate:"len=3"`
		Equal     string `json:"equal"      validate:"eq=DELETE"`
		Confirm   string `json:"confirm"    validate:"eqfield=Required"`
		CrossLow  int    `json:"cross_low"  validate:"ltfield=CrossHigh"`
		CrossHigh int    `json:"cross_high"`
	}

	err := Validate(messageRequest{
		Email:     "not-email",
		URL:       "not-url",
		UUID:      "not-uuid",
		DateTime:  "not-date",
		CIDR:      "not-cidr",
		Enum:      "gamma",
		Minimum:   2,
		Maximum:   3,
		Exact:     "abcd",
		Equal:     "NOPE",
		Confirm:   "different",
		CrossLow:  10,
		CrossHigh: 1,
	})
	fields := validationFields(t, err)

	wantFields := map[string]string{
		"required":  "This field is required.",
		"email":     "Enter a valid email address.",
		"url":       "Enter a valid URL.",
		"uuid":      "Enter a valid identifier.",
		"date_time": "Enter a valid date and time.",
		"cidr":      "Enter a valid network address.",
		"enum":      "Must be one of: alpha, beta.",
		"minimum":   "Must be at least 3.",
		"maximum":   "Must be 2 or less.",
		"exact":     "Must be exactly 3.",
		"equal":     "Must equal DELETE.",
		"confirm":   "Values do not match.",
		"cross_low": "Invalid value.",
	}

	for field, message := range wantFields {
		if fields[field] != message {
			t.Fatalf("field %q = %q, want %q; fields = %#v", field, fields[field], message, fields)
		}
	}
}

func TestValidateMergesCustomErrorsWithTagErrors(t *testing.T) {
	t.Parallel()

	err := Validate(customValidationRequest{})
	fields := validationFields(t, err)

	if fields["name"] != "This field is required." {
		t.Fatalf("name field = %q, want required; fields = %#v", fields["name"], fields)
	}
	if fields["custom_field"] != "custom failed" {
		t.Fatalf("custom field = %q, want custom failed; fields = %#v", fields["custom_field"], fields)
	}
	if errorText := err.Error(); strings.Contains(errorText, "customValidationRequest") {
		t.Fatalf("validation error exposed Go type name: %s", errorText)
	}
}

func TestValidateCustomNonValidationError(t *testing.T) {
	t.Parallel()

	err := Validate(badCustomValidationRequest{})
	if err == nil {
		t.Fatal("Validate() error = nil, want wrapped custom error")
	}
	if !strings.Contains(err.Error(), "validate custom rules") {
		t.Fatalf("Validate() error = %q, want custom validation wrapper", err.Error())
	}
}

func TestValidationErrorFieldsReturnsCopy(t *testing.T) {
	t.Parallel()

	err := Fields(map[string]string{"email": "bad"})
	validationErr := validationError(t, err)

	fields := validationErr.Fields()
	fields["email"] = "mutated"

	if got := validationErr.Fields()["email"]; got != "bad" {
		t.Fatalf("Fields() returned mutable backing map, got %q", got)
	}
}

func TestValidateNilCustomFieldsIsNoop(t *testing.T) {
	t.Parallel()

	if err := Fields(nil); err != nil {
		t.Fatalf("Fields(nil) error = %v, want nil", err)
	}
	if err := Fields(map[string]string{}); err != nil {
		t.Fatalf("Fields(empty) error = %v, want nil", err)
	}
}

type customValidationRequest struct {
	Name string `json:"name" validate:"required"`
}

func (customValidationRequest) Validate() error {
	return Field("custom_field", "custom failed")
}

type badCustomValidationRequest struct{}

func (badCustomValidationRequest) Validate() error {
	return errContractCustomValidation
}

func validationFields(t *testing.T, err error) map[string]string {
	t.Helper()

	return validationError(t, err).Fields()
}

func validationError(t *testing.T, err error) *ValidationError {
	t.Helper()

	var validationErr *ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("error = %T %v, want *ValidationError", err, err)
	}

	return validationErr
}
