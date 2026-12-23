//nolint:paralleltest // Shares the fixtures of the tests that replace process-wide providers.
package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func bearerRequest(key string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
	request.Header.Set("Authorization", "Bearer "+key)

	return request
}

// refusedAPIKeys stores keys that may not be used, and returns the raw keys by the
// reason each is refused for. Of every one the caller has a well-formed key.
func refusedAPIKeys(t *testing.T, fixture *authenticatedSecurityRouteFixture) map[string]string {
	t.Helper()

	create := func(change func(*service.APIKeyCreateInput)) *service.APIKeyCreateResult {
		input := service.APIKeyCreateInput{UserID: fixture.userID, Name: "Worker", Actions: []string{string(model.APIActionAccountRead)}}
		change(&input)

		made, err := fixture.apiKeys.Create(t.Context(), input)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		return made
	}
	past, future := timestamp.Now().Add(-time.Hour), timestamp.Now().Add(time.Hour)

	usable := create(func(*service.APIKeyCreateInput) {})
	revoked := create(func(*service.APIKeyCreateInput) {})
	suspended := create(func(*service.APIKeyCreateInput) {})

	if err := fixture.apiKeys.Revoke(t.Context(), fixture.userID, revoked.APIKey.ID, ""); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}

	fixture.mustExec(t, "UPDATE api_keys SET status = 'suspended' WHERE id = ?", suspended.APIKey.ID)

	response := httptest.NewRecorder()
	if fixture.handler.ServeHTTP(response, bearerRequest(usable.Secret)); response.Code != http.StatusOK {
		t.Fatalf("the key that may be used is answered %d: %s", response.Code, response.Body)
	}

	return map[string]string{
		"api_key_revoked":             revoked.Secret,
		"api_key_suspended":           suspended.Secret,
		"api_key_expired":             create(func(input *service.APIKeyCreateInput) { input.ExpiresAt = &past }).Secret,
		"api_key_not_yet_valid":       create(func(input *service.APIKeyCreateInput) { input.NotBefore = &future }).Secret,
		"api_key_address_not_allowed": create(func(input *service.APIKeyCreateInput) { input.IPAllowlist = []string{"198.51.100.0/24"} }).Secret,
		// Both are api_key_not_recognised.
		"wrong secret": routeRawAPIKey(usable.APIKey.KeyID),
		"no such key":  validRouteRawAPIKeyForTest(),
	}
}

// answered is everything the caller sees, but for the two values that are random
// in every answer: the request's id and the page's nonce.
type answered struct {
	status int
	body   string
	header http.Header
}

var nonce = regexp.MustCompile(`'nonce-[^']+'`)

func answerOf(response *httptest.ResponseRecorder) answered {
	header := response.Header().Clone()
	header.Del("X-Request-ID")

	if policy := header.Get("Content-Security-Policy"); policy != "" {
		header.Set("Content-Security-Policy", nonce.ReplaceAllString(policy, "'nonce'"))
	}

	return answered{response.Code, response.Body.String(), header}
}

// Hypothesis: with the real service and database, the answer to a refused API key
// tells why it was refused, or that its public part exists.
func TestRefusedAPIKeysAreAnsweredAlike(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	const (
		malformed = "The bearer token is malformed."
		invalid   = `{"type":"about:blank","title":"Invalid token","status":401,"detail":"The bearer token is invalid.","code":"invalid_token"}`
	)

	keys := refusedAPIKeys(t, fixture)
	unknown := keys["no such key"]

	response, _ := decisionsOf(fixture.handler, bearerRequest(unknown))

	want := answerOf(response)
	if want.status != http.StatusUnauthorized || strings.TrimSpace(want.body) != invalid || want.header.Get("WWW-Authenticate") != `Bearer error="invalid_token"` {
		t.Fatalf("no such key is answered %+v", want)
	}

	checksum := "0"
	if strings.HasSuffix(unknown, checksum) {
		checksum = "1"
	}

	keys["bad checksum"] = unknown[:len(unknown)-1] + checksum
	keys["garbage"] = "not-a-key"

	reasons := map[string]string{ //nolint:gosec // Names of causes, no credentials.
		"wrong secret": "api_key_not_recognised", "no such key": "api_key_not_recognised",
		"bad checksum": "api_key_malformed", "garbage": "api_key_malformed",
	}

	for name, key := range keys {
		response, notes := decisionsOf(fixture.handler, bearerRequest(key))
		if got := answerOf(response); !reflect.DeepEqual(got, want) {
			t.Errorf("%s is answered %+v\nno such key: %+v", name, got, want)
		}

		// The refusals were the ones this test is about.
		reason := name
		if other, ok := reasons[name]; ok {
			reason = other
		}

		decisiontest.Want(t, notes, "credential_rejected "+reason)
	}

	// A header that is not one word after "Bearer" has a detail of its own, and had
	// it before reasons were recorded. It depends on nothing but what was sent.
	response, notes := decisionsOf(fixture.handler, bearerRequest("two words"))
	decisiontest.Want(t, notes, "credential_rejected bearer_malformed")

	want.body = strings.Replace(want.body, "The bearer token is invalid.", malformed, 1)
	if got := answerOf(response); !reflect.DeepEqual(got, want) {
		t.Errorf("two words are answered %+v, want %+v", got, want)
	}
}
