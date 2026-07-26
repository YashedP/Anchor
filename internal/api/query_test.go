//nolint:testpackage,wsl_v5 // Same-package tests reuse local ProblemError assertions.
package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type queryRequest struct {
	Limit  int    `query:"limit"`
	Cursor int    `query:"cursor"`
	Sort   string `query:"sort"`
}

func TestParseQueryContract(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		rawQuery   string
		initial    queryRequest
		want       queryRequest
		wantFields map[string]string
	}{
		{
			name:     "preserves caller defaults and ignores unknown keys",
			rawQuery: "unknown=value",
			initial:  queryRequest{Limit: DefaultLimit, Sort: "recent"},
			want:     queryRequest{Limit: DefaultLimit, Sort: "recent"},
		},
		{
			name:     "decodes known keys",
			rawQuery: "limit=10&cursor=20&sort=title",
			initial:  queryRequest{Limit: DefaultLimit, Sort: "recent"},
			want:     queryRequest{Limit: 10, Cursor: 20, Sort: "title"},
		},
		{
			name:     "empty value zeroes numeric field",
			rawQuery: "limit=",
			initial:  queryRequest{Limit: DefaultLimit, Sort: "recent"},
			want:     queryRequest{Sort: "recent"},
		},
		{
			name:     "invalid conversion maps to query field",
			rawQuery: "limit=NaN",
			initial:  queryRequest{Limit: DefaultLimit, Sort: "recent"},
			wantFields: map[string]string{
				"limit": "Must be a valid value.",
			},
		},
		{
			name:     "multiple invalid conversions map every field",
			rawQuery: "limit=NaN&cursor=bad",
			initial:  queryRequest{Limit: DefaultLimit, Sort: "recent"},
			wantFields: map[string]string{
				"limit":  "Must be a valid value.",
				"cursor": "Must be a valid value.",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/test?"+test.rawQuery, nil)
			got := test.initial
			err := ParseQuery(request, &got)
			if test.wantFields != nil {
				assertValidationProblem(t, err, test.wantFields)

				return
			}

			if err != nil {
				t.Fatalf("ParseQuery() error = %v", err)
			}

			if got != test.want {
				t.Fatalf("parsed query = %#v, want %#v", got, test.want)
			}
		})
	}
}

func assertValidationProblem(t *testing.T, err error, fields map[string]string) {
	t.Helper()

	var problemErr *ProblemError
	if !errors.As(err, &problemErr) {
		t.Fatalf("error = %T %v, want *ProblemError", err, err)
	}

	problem := problemErr.Problem()
	if problem.Status != http.StatusUnprocessableEntity {
		t.Fatalf("problem status = %d, want %d", problem.Status, http.StatusUnprocessableEntity)
	}
	if problem.Code != "validation_error" {
		t.Fatalf("problem code = %q, want validation_error", problem.Code)
	}
	for field, message := range fields {
		if problem.Fields[field] != message {
			t.Fatalf("problem field %q = %q, want %q; fields = %#v", field, problem.Fields[field], message, problem.Fields)
		}
	}
}
