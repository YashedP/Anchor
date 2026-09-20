//nolint:testpackage,wsl_v5 // Same-package tests cover unexported request helper classifications.
package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type jsonDecodeRequest struct {
	Name string `json:"name"`
}

func TestDecodeJSONContract(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		body        string
		bodyIsNil   bool
		contentType string
		wantErr     bool
	}{
		{
			name:        "valid json with content type parameters",
			body:        `{"name":"Ada"}`,
			contentType: "application/json; charset=utf-8",
		},
		{
			name:      "missing body",
			bodyIsNil: true,
			wantErr:   true,
		},
		{
			name:    "empty body",
			body:    "",
			wantErr: true,
		},
		{
			name:    "malformed json",
			body:    `{"name":`,
			wantErr: true,
		},
		{
			name:        "wrong content type",
			body:        `{"name":"Ada"}`,
			contentType: "text/plain",
			wantErr:     true,
		},
		{
			name:    "unknown field",
			body:    `{"name":"Ada","role":"admin"}`,
			wantErr: true,
		},
		{
			name:    "multiple json objects",
			body:    `{"name":"Ada"} {"name":"Grace"}`,
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/test", strings.NewReader(test.body))
			if test.bodyIsNil {
				request.Body = nil
			}
			if test.contentType != "" {
				request.Header.Set("Content-Type", test.contentType)
			}

			var body jsonDecodeRequest
			err := DecodeJSON(request, &body)

			if test.wantErr {
				assertProblem(t, err, http.StatusBadRequest, "bad_request", "Invalid JSON")

				return
			}

			if err != nil {
				t.Fatalf("DecodeJSON() error = %v", err)
			}

			if body.Name != "Ada" {
				t.Fatalf("decoded name = %q, want Ada", body.Name)
			}
		})
	}
}

func TestDecodeJSONInternalErrorClassification(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		headers map[string]string
		wantErr error
	}{
		{
			name:    "wrong content type",
			body:    `{"name":"Ada"}`,
			headers: map[string]string{"Content-Type": "application/xml"},
			wantErr: ErrInvalidContentType,
		},
		{
			name:    "multiple json objects",
			body:    `{"name":"Ada"} {"name":"Grace"}`,
			wantErr: ErrMultipleJSONObjects,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/test", strings.NewReader(test.body))
			for key, value := range test.headers {
				request.Header.Set(key, value)
			}

			var body jsonDecodeRequest
			err := decodeJSON(request, &body)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("decodeJSON() error = %v, want errors.Is(%v)", err, test.wantErr)
			}
		})
	}
}

type mergePatchResource struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
	Status      string  `json:"status"`
}

type mergePatchRequest struct {
	Name        string  `json:"name"`
	Description *string `json:"description"`
}

func TestMergePatchContract(t *testing.T) {
	t.Parallel()

	description := "initial"
	current := mergePatchResource{
		ID:          "resource-1",
		Name:        "Original",
		Description: &description,
		Status:      "active",
	}

	tests := []struct {
		name            string
		body            string
		contentType     string
		wantErr         bool
		wantName        string
		wantDescription *string
		wantStatus      string
	}{
		{
			name:            "valid patch preserves omitted fields",
			body:            `{"name":"Updated"}`,
			contentType:     MergePatchContentType,
			wantName:        "Updated",
			wantDescription: &description,
			wantStatus:      "active",
		},
		{
			name:        "null clears nullable fields",
			body:        `{"description":null}`,
			contentType: MergePatchContentType,
			wantName:    "Original",
			wantStatus:  "active",
		},
		{
			name:            "content type parameter accepted",
			body:            `{"name":"Updated"}`,
			contentType:     MergePatchContentType + "; charset=utf-8",
			wantName:        "Updated",
			wantDescription: &description,
			wantStatus:      "active",
		},
		{
			name:        "missing merge patch content type rejected",
			body:        `{"name":"Updated"}`,
			contentType: "",
			wantErr:     true,
		},
		{
			name:        "wrong merge patch content type rejected",
			body:        `{"name":"Updated"}`,
			contentType: JSONContentType,
			wantErr:     true,
		},
		{
			name:        "empty patch rejected",
			body:        "",
			contentType: MergePatchContentType,
			wantErr:     true,
		},
		{
			name:        "malformed patch rejected",
			body:        `{"name":`,
			contentType: MergePatchContentType,
			wantErr:     true,
		},
		{
			name:        "non object patch rejected",
			body:        `[]`,
			contentType: MergePatchContentType,
			wantErr:     true,
		},
		{
			name:        "server managed field rejected",
			body:        `{"status":"deleted"}`,
			contentType: MergePatchContentType,
			wantErr:     true,
		},
		{
			name:        "resource id field rejected",
			body:        `{"id":"attacker-controlled"}`,
			contentType: MergePatchContentType,
			wantErr:     true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(context.Background(), http.MethodPatch, "/test", strings.NewReader(test.body))
			if test.contentType != "" {
				request.Header.Set("Content-Type", test.contentType)
			}

			result, patchBody, err := MergePatch[mergePatchResource, mergePatchRequest](request, current)
			if test.wantErr {
				assertProblem(t, err, http.StatusBadRequest, "bad_request", invalidMergePatchDetail)

				return
			}

			if err != nil {
				t.Fatalf("MergePatch() error = %v", err)
			}

			if result.ID != current.ID {
				t.Fatalf("result ID = %q, want preserved %q", result.ID, current.ID)
			}
			if result.Name != test.wantName {
				t.Fatalf("result Name = %q, want %q", result.Name, test.wantName)
			}
			if result.Status != test.wantStatus {
				t.Fatalf("result Status = %q, want %q", result.Status, test.wantStatus)
			}
			if !sameStringPointer(result.Description, test.wantDescription) {
				t.Fatalf("result Description = %v, want %v", result.Description, test.wantDescription)
			}
			if patchBody.Name != result.Name {
				t.Fatalf("request shape Name = %q, want result name %q", patchBody.Name, result.Name)
			}
		})
	}
}

func TestMergePatchWithFieldsReportsExplicitTopLevelFields(t *testing.T) {
	t.Parallel()

	current := mergePatchResource{Name: "Original", Status: "active"}
	request := httptest.NewRequestWithContext(
		context.Background(),
		http.MethodPatch,
		"/test",
		strings.NewReader(`{"name":"Updated","description":null}`),
	)
	request.Header.Set("Content-Type", MergePatchContentType)

	result, _, fields, err := MergePatchWithFields[mergePatchResource, mergePatchRequest](request, current)
	if err != nil {
		t.Fatalf("MergePatchWithFields() error = %v", err)
	}
	if result.Name != "Updated" || result.Description != nil {
		t.Fatalf("MergePatchWithFields() result = %#v", result)
	}
	if !fields.Has("name") || !fields.Has("description") {
		t.Fatalf("MergePatchWithFields() fields = %#v", fields)
	}
	if fields.Has("status") {
		t.Fatalf("MergePatchWithFields() reported omitted status: %#v", fields)
	}
}

func sameStringPointer(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}

	return *a == *b
}

func assertProblem(t *testing.T, err error, status int, code string, detail string) {
	t.Helper()

	var problemErr *ProblemError
	if !errors.As(err, &problemErr) {
		t.Fatalf("error = %T %v, want *ProblemError", err, err)
	}

	problem := problemErr.Problem()
	if problem.Status != status {
		t.Fatalf("problem status = %d, want %d", problem.Status, status)
	}
	if problem.Code != code {
		t.Fatalf("problem code = %q, want %q", problem.Code, code)
	}
	if problem.Detail != detail {
		t.Fatalf("problem detail = %q, want %q", problem.Detail, detail)
	}
}
