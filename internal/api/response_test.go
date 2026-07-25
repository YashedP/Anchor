//nolint:testpackage,wsl_v5 // Same-package tests reuse local ProblemError assertions with grouped checks.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

var (
	errContractUnexpected = errors.New("database password leaked in wrapped error")
	errPlainProblemTest   = errors.New("plain error")
)

func TestWriteJSONContract(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()

	WriteJSON(t.Context(), response, http.StatusCreated, StatusResponse{Status: "ok"})

	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusCreated)
	}
	if got := response.Header().Get("Content-Type"); got != JSONContentType {
		t.Fatalf("Content-Type = %q, want %q", got, JSONContentType)
	}

	var body StatusResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Status != "ok" {
		t.Fatalf("body status = %q, want ok", body.Status)
	}
}

func TestWriteNoContentContract(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()

	WriteNoContent(response)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if response.Body.Len() != 0 {
		t.Fatalf("body length = %d, want 0", response.Body.Len())
	}
}

func TestWriteAcceptedContract(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()

	WriteAccepted(response)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusAccepted)
	}

	if response.Body.Len() != 0 {
		t.Fatalf("body length = %d, want 0", response.Body.Len())
	}
}

func TestWriteErrorContract(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		wantDetail string
	}{
		{
			name:       "problem error passed through",
			err:        Forbidden("recent_auth_required", "Sign in again."),
			wantStatus: http.StatusForbidden,
			wantCode:   "recent_auth_required",
			wantDetail: "Sign in again.",
		},
		{
			name:       "unexpected internal error is sanitized",
			err:        errContractUnexpected,
			wantStatus: http.StatusInternalServerError,
			wantCode:   "internal_error",
			wantDetail: "An unexpected error occurred.",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/test", nil)
			response := httptest.NewRecorder()

			WriteError(response, request, test.err)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}
			if got := response.Header().Get("Content-Type"); got != ProblemContentType {
				t.Fatalf("Content-Type = %q, want %q", got, ProblemContentType)
			}

			var problem Problem
			if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
				t.Fatalf("decode problem: %v", err)
			}

			if problem.Type != "about:blank" {
				t.Fatalf("problem type = %q, want about:blank", problem.Type)
			}
			if problem.Status != test.wantStatus {
				t.Fatalf("problem status = %d, want %d", problem.Status, test.wantStatus)
			}

			if problem.Code != test.wantCode {
				t.Fatalf("problem code = %q, want %q", problem.Code, test.wantCode)
			}

			if problem.Detail != test.wantDetail {
				t.Fatalf("problem detail = %q, want %q", problem.Detail, test.wantDetail)
			}

			if test.name == "unexpected internal error is sanitized" && response.Body.String() == test.err.Error() {
				t.Fatal("internal error response exposed raw error text")
			}
		})
	}
}

func TestProblemConstructors(t *testing.T) {
	t.Parallel()

	validation := ValidationProblem(map[string]string{
		"email":    "Enter a valid email address.",
		"password": " password is too common ",
		"empty":    "",
	})
	if validation.Status != http.StatusUnprocessableEntity {
		t.Fatalf("validation status = %d, want %d", validation.Status, http.StatusUnprocessableEntity)
	}

	if validation.Code != "validation_error" {
		t.Fatalf("validation code = %q, want validation_error", validation.Code)
	}
	if validation.Fields["email"] != "Enter a valid email address." {
		t.Fatalf("validation email field = %q", validation.Fields["email"])
	}
	if validation.Fields["password"] != "Password is too common." {
		t.Fatalf("validation password field = %q", validation.Fields["password"])
	}
	if validation.Fields["empty"] != "Invalid value." {
		t.Fatalf("validation empty field = %q", validation.Fields["empty"])
	}

	unauthorized := Unauthorized()
	assertProblem(t, unauthorized, http.StatusUnauthorized, "unauthorized", "Sign in before accessing this resource.")

	rateLimited := RateLimited("Too many requests. Try again later.")
	assertProblem(t, rateLimited, http.StatusTooManyRequests, "rate_limited", "Too many requests. Try again later.")

	if !IsProblem(rateLimited, http.StatusTooManyRequests, "rate_limited") {
		t.Fatal("IsProblem(rate_limited) = false, want true")
	}
	if IsProblem(rateLimited, http.StatusUnauthorized, "rate_limited") {
		t.Fatal("IsProblem(wrong status) = true, want false")
	}
	if IsProblem(errPlainProblemTest, http.StatusTooManyRequests, "rate_limited") {
		t.Fatal("IsProblem(plain error) = true, want false")
	}
}
