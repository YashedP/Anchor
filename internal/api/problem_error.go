package api

import (
	"errors"
	"net/http"
	"strings"
	"unicode"
)

const ProblemContentType = "application/problem+json"

type ProblemError struct {
	problem Problem
}

type Problem struct {
	Type   string            `json:"type"`
	Title  string            `json:"title"`
	Status int               `json:"status"`
	Detail string            `json:"detail,omitempty"`
	Code   string            `json:"code"`
	Fields map[string]string `json:"fields,omitempty"`
}

func (e *ProblemError) Error() string {
	return e.problem.Detail
}

func (e *ProblemError) Problem() Problem {
	return e.problem
}

func Error(status int, code, title, detail string) error {
	return &ProblemError{problem: NewProblem(status, code, title, detail)}
}

func Validation(fields map[string]string) error {
	return &ProblemError{problem: ValidationProblem(fields)}
}

func IsProblem(err error, status int, code string) bool {
	var problemErr *ProblemError
	if !errors.As(err, &problemErr) {
		return false
	}

	problem := problemErr.Problem()

	return problem.Status == status && problem.Code == code
}

func NewProblem(status int, code, title, detail string) Problem {
	return Problem{
		Type:   "about:blank",
		Title:  title,
		Status: status,
		Detail: detail,
		Code:   code,
	}
}

func ValidationProblem(fields map[string]string) Problem {
	return Problem{
		Type:   "about:blank",
		Title:  "Validation error",
		Status: http.StatusUnprocessableEntity,
		Detail: "One or more fields are invalid.",
		Code:   "validation_error",
		Fields: formatValidationFields(fields),
	}
}

func formatValidationFields(fields map[string]string) map[string]string {
	formatted := make(map[string]string, len(fields))
	for field, message := range fields {
		formatted[field] = formatValidationMessage(message)
	}

	return formatted
}

func formatValidationMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return "Invalid value."
	}

	runes := []rune(message)
	runes[0] = unicode.ToUpper(runes[0])
	message = string(runes)

	if !strings.ContainsRune(".!?", runes[len(runes)-1]) {
		message += "."
	}

	return message
}

func Unauthorized() error {
	return Error(
		http.StatusUnauthorized,
		"unauthorized",
		"Authentication required",
		"Sign in before accessing this resource.",
	)
}

func Forbidden(code, detail string) error {
	return Error(
		http.StatusForbidden,
		code,
		"Forbidden",
		detail,
	)
}

func BadRequest(detail string) error {
	return Error(
		http.StatusBadRequest,
		"bad_request",
		"Bad request",
		detail,
	)
}

func RateLimited(detail string) error {
	return Error(
		http.StatusTooManyRequests,
		"rate_limited",
		"Too many requests",
		detail,
	)
}
