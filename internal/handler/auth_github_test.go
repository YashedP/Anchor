//nolint:testpackage // This file tests private GitHub OAuth helpers without exporting them.
package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/authredirect"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/model"
)

type githubRoundTripFunc func(*http.Request) (*http.Response, error)

func (f githubRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

var errUnexpectedGitHubRequest = errors.New("unexpected GitHub request")

func TestFetchGitHubIdentitySubjectOnlyWhenVerifiedPrimaryEmailMissing(t *testing.T) {
	t.Parallel()

	client := &http.Client{
		Transport: githubRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case "https://api.github.com/user":
				return githubJSONResponse(http.StatusOK, `{"id":12345}`), nil
			case "https://api.github.com/user/emails":
				return githubJSONResponse(http.StatusOK, `[{"email":"user@example.com","primary":true,"verified":false}]`), nil
			default:
				t.Fatalf("unexpected GitHub request URL %q", r.URL.String())

				return nil, errUnexpectedGitHubRequest
			}
		}),
	}

	got, err := (&authHandler{}).fetchGitHubIdentity(context.Background(), nil, client, "")
	if err != nil {
		t.Fatalf("fetchGitHubIdentity() error = %v", err)
	}

	want := identity.OAuthIdentityInput{
		Provider:        model.OAuthProviderGitHub,
		ProviderSubject: "12345",
	}
	if got != want {
		t.Fatalf("fetchGitHubIdentity() = %#v, want %#v", got, want)
	}
}

func TestFetchGitHubIdentityEmailEndpointFailureIsProviderUnavailable(t *testing.T) {
	t.Parallel()

	client := &http.Client{
		Transport: githubRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case "https://api.github.com/user":
				return githubJSONResponse(http.StatusOK, `{"id":12345}`), nil
			case "https://api.github.com/user/emails":
				return githubJSONResponse(http.StatusInternalServerError, `{"message":"failed"}`), nil
			default:
				t.Fatalf("unexpected GitHub request URL %q", r.URL.String())

				return nil, errUnexpectedGitHubRequest
			}
		}),
	}

	_, err := (&authHandler{}).fetchGitHubIdentity(context.Background(), nil, client, "")
	if err == nil {
		t.Fatal("fetchGitHubIdentity() error = nil, want provider error")
	}

	if errors.Is(err, ErrProviderVerifiedEmailMissing) {
		t.Fatalf("fetchGitHubIdentity() error = %v, want provider unavailable not verified-email-missing", err)
	}

	if got := oauthIdentityErrorCode(err); got != authredirect.ErrorOAuthIdentityUnavailable {
		t.Fatalf("oauthIdentityErrorCode() = %q, want %q", got, authredirect.ErrorOAuthIdentityUnavailable)
	}
}

func githubJSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}
