package validation

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
)

type Validator struct {
	validate *validator.Validate
}

type CustomValidator interface {
	Validate() error
}

type ValidationError struct {
	err     error
	fields  map[string]string
	details []string
}

type validationState struct {
	unwrapErr error
	tagFailed bool
	fields    map[string]string
	details   []string
}

var errValidationFailed = errors.New("validation failed")

//nolint:gochecknoglobals // DefaultValidator is immutable package validation infrastructure.
var DefaultValidator = NewValidator()

func NewValidator() *Validator {
	validate := validator.New(validator.WithRequiredStructEnabled())
	validate.RegisterTagNameFunc(validationFieldName)

	return &Validator{
		validate: validate,
	}
}

func Validate(value any) error {
	return DefaultValidator.Validate(value)
}

func (v *Validator) Validate(value any) error {
	state := validationState{
		unwrapErr: errValidationFailed,
		fields:    map[string]string{},
	}

	if err := v.validateTags(value, &state); err != nil {
		return err
	}

	if err := validateCustom(value, &state); err != nil {
		return err
	}

	if len(state.fields) == 0 {
		return nil
	}

	return &ValidationError{
		err:     state.unwrapErr,
		fields:  state.fields,
		details: state.details,
	}
}

func (v *Validator) validateTags(value any, state *validationState) error {
	err := v.validate.Struct(value)
	if err == nil {
		return nil
	}

	var validationErrors validator.ValidationErrors
	if !errors.As(err, &validationErrors) {
		return fmt.Errorf("validate struct: %w", err)
	}

	state.unwrapErr = fmt.Errorf("validate struct fields: %w", err)
	state.tagFailed = true

	for _, fieldErr := range validationErrors {
		state.fields[fieldErr.Field()] = publicValidationMessage(fieldErr)
		state.details = append(state.details, developerValidationMessage(fieldErr))
	}

	return nil
}

func validateCustom(value any, state *validationState) error {
	custom, ok := value.(CustomValidator)
	if !ok {
		return nil
	}

	err := custom.Validate()
	if err == nil {
		return nil
	}

	var validationErr *ValidationError
	if !errors.As(err, &validationErr) {
		return fmt.Errorf("validate custom rules: %w", err)
	}

	maps.Copy(state.fields, validationErr.Fields())
	state.details = append(state.details, validationErr.details...)

	if !state.tagFailed {
		state.unwrapErr = validationErr.err
	}

	return nil
}

func Field(name string, message string) error {
	return Fields(map[string]string{name: message})
}

func Fields(fields map[string]string) error {
	if len(fields) == 0 {
		return nil
	}

	clonedFields := maps.Clone(fields)

	details := make([]string, 0, len(clonedFields))
	for field, message := range clonedFields {
		details = append(details, fmt.Sprintf("%s (%s)", field, message))
	}

	return &ValidationError{
		err:     errValidationFailed,
		fields:  clonedFields,
		details: details,
	}
}

func (e *ValidationError) Error() string {
	if len(e.details) > 0 {
		return strings.Join(e.details, ", ")
	}

	var validationErrors validator.ValidationErrors
	if errors.As(e.err, &validationErrors) {
		failures := make([]string, len(validationErrors))
		for i, fieldErr := range validationErrors {
			failures[i] = developerValidationMessage(fieldErr)
		}

		return strings.Join(failures, ", ")
	}

	return e.err.Error()
}

func (e *ValidationError) Unwrap() error {
	return e.err
}

func (e *ValidationError) Fields() map[string]string {
	return maps.Clone(e.fields)
}

func validationFieldName(field reflect.StructField) string {
	for _, tagName := range []string{"json", "query"} {
		tag := field.Tag.Get(tagName)
		if tag == "" || tag == "-" {
			continue
		}

		name := strings.Split(tag, ",")[0]
		if name != "" {
			return name
		}
	}

	return strings.ToLower(field.Name)
}

func developerValidationMessage(fieldErr validator.FieldError) string {
	field := fieldErr.Field()
	tag := fieldErr.Tag()
	param := fieldErr.Param()

	if param != "" {
		return fmt.Sprintf("%s (%s=%s)", field, tag, param)
	}

	return fmt.Sprintf("%s (%s)", field, tag)
}

func publicValidationMessage(fieldErr validator.FieldError) string {
	switch fieldErr.Tag() {
	case "required", "required_if", "required_unless", "required_with", "required_with_all",
		"required_without", "required_without_all":
		return "This field is required."
	case "email":
		return "Enter a valid email address."
	case "url", "uri":
		return "Enter a valid URL."
	case "uuid", "uuid4", "ulid":
		return "Enter a valid identifier."
	case "datetime":
		return "Enter a valid date and time."
	case "timezone":
		return "Enter a valid timezone."
	case "hostname", "fqdn":
		return "Enter a valid hostname."
	case "ip", "ipv4", "ipv6", "cidr":
		return "Enter a valid network address."
	case "port":
		return "Enter a valid port."
	case "min", "gte":
		return fmt.Sprintf("Must be at least %s.", fieldErr.Param())
	case "max", "lte":
		return fmt.Sprintf("Must be %s or less.", fieldErr.Param())
	case "len":
		return fmt.Sprintf("Must be exactly %s.", fieldErr.Param())
	case "oneof", "oneofci":
		return fmt.Sprintf("Must be one of: %s.", strings.ReplaceAll(fieldErr.Param(), " ", ", "))
	case "eq":
		return fmt.Sprintf("Must equal %s.", fieldErr.Param())
	case "eqfield":
		return "Values do not match."
	case "gt":
		return fmt.Sprintf("Must be greater than %s.", fieldErr.Param())
	case "lt":
		return fmt.Sprintf("Must be less than %s.", fieldErr.Param())
	case "gtfield", "gtefield", "ltfield", "ltefield":
		return "Invalid value."
	default:
		return "Invalid value."
	}
}
