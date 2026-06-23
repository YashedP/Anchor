//nolint:testpackage // Package-local tests exercise OAuth parsing and error mapping helpers.
package handler

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/service"
)

var errAuthInfrastructure = errors.New("auth infrastructure failure")

func TestParseGoogleVerifiedEmail(t *testing.T) {
	t.Parallel()

	email, err := parseGoogleVerifiedEmail(strings.NewReader(`{
		"email": " USER@Example.COM ",
		"verified_email": true
	}`))
	if err != nil {
		t.Fatalf("parse verified email: %v", err)
	}

	if email != "user@example.com" {
		t.Fatalf("email = %q", email)
	}

	if _, err := parseGoogleVerifiedEmail(strings.NewReader(`{
		"email": "user@example.com",
		"verified_email": false
	}`)); !errors.Is(err, ErrProviderVerifiedEmailMissing) {
		t.Fatalf("expected unverified rejection, got %v", err)
	}
}

func TestFetchGitHubPrimaryVerifiedEmail(t *testing.T) {
	t.Parallel()

	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body: io.NopCloser(strings.NewReader(`[
				{"email":"primary-unverified@example.com","primary":true,"verified":false},
				{"email":"secondary@example.com","primary":false,"verified":true},
				{"email":" VERIFIED@Example.COM ","primary":true,"verified":true}
			]`)),
			Request: request,
		}, nil
	})}

	email, err := fetchGitHubPrimaryEmail(t.Context(), client)
	if err != nil {
		t.Fatalf("fetch github email: %v", err)
	}

	if email != "verified@example.com" {
		t.Fatalf("email = %q", email)
	}
}

func TestMapPasswordLoginError(t *testing.T) {
	t.Parallel()

	publicErrors := []error{
		service.ErrInvalidCredentials,
		service.ErrEmailNotVerified,
		service.ErrPasswordlessAccount,
	}

	var expected api.Problem

	for index, input := range publicErrors {
		var problemErr *api.ProblemError
		if err := mapPasswordLoginError(input); !errors.As(err, &problemErr) {
			t.Fatalf("input %v did not map to Problem Details: %v", input, err)
		} else if index == 0 {
			expected = problemErr.Problem()
		} else if !reflect.DeepEqual(problemErr.Problem(), expected) {
			t.Fatalf("input %v mapped differently: %#v != %#v", input, problemErr.Problem(), expected)
		}
	}

	if err := mapPasswordLoginError(errAuthInfrastructure); !errors.Is(err, errAuthInfrastructure) {
		t.Fatalf("infrastructure error was not preserved: %v", err)
	}
}

type roundTripFunc func(request *http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}
