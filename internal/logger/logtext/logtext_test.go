package logtext_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
)

// Hypothesis: part of a query string survives a comma, a bracket or a missing
// scheme, or an error's text breaks the line.
func TestTextCutsWhatALineMustNotHold(t *testing.T) {
	t.Parallel()

	//nolint:gosec // G101: invented credentials that must not survive.
	for given, want := range map[string]string{
		`Get "https://api.example.com/a?facets=[x:1],token2&sig=abc": EOF`: `Get "https://api.example.com/a": EOF`,
		"api.example.com/a/b?page=1,2: network_error":                      "api.example.com/a/b network_error",
		"https://user:pass@api.example.com/a#part failed":                  "https://api.example.com/a failed",
		"refused owner@example.com\nCookie: sid=abc":                       "refused [email] Cookie: [redacted]",
		"listed 9 of 10 goals; is the list empty?":                         "listed 9 of 10 goals; is the list empty?",
		"": "",
	} {
		if got := logtext.Text(given); got != want {
			t.Errorf("Text(%q) = %q, want %q", given, got, want)
		}
	}

	const limit = 1000

	if got := logtext.Text(strings.Repeat("é", 2*limit)); len([]rune(got)) != limit {
		t.Errorf("a long text keeps %d letters", len([]rune(got)))
	}

	if logtext.Error(nil) != "" {
		t.Error("no error has a text")
	}
}

// Hypothesis: a secret survives because it is written as JSON, as a header, in
// quotes, in a URL that is not http, or percent-encoded.
func TestTextCutsNamedSecrets(t *testing.T) {
	t.Parallel()

	//nolint:gosec // G101: invented credentials that must not survive.
	for given, want := range map[string]string{
		// The shapes a review found.
		`{"token":"abc123"}`:              `{"token":[redacted]}`,
		`{"api_key": "abc123"}`:           `{"api_key": [redacted]}`,
		`token: abc123`:                   `token: [redacted]`,
		`key="abc123"`:                    `key=[redacted]`,
		`parse "callback?code=abc123"`:    `parse "callback"`,
		`postgres://user:pw@host/db`:      `postgres://host/db`,
		`no account user%40example.com`:   `no account [email]`,
		`no account user%2540example.com`: `no account [email]`,
		// Every name. The stored errors' cleaning then sets its own spacing.
		`access_token=abc123 refresh_token=abc123 id_token: abc123`: `access_token=[redacted] refresh_token=[redacted] id_token: [redacted]`,
		`apikey: abc123, secret: abc123; password: abc123`:          `apikey: [redacted], secret: [redacted]; password: [redacted]`,
		`passwd = 'abc 123' session: abc123`:                        `passwd=[redacted] session: [redacted]`,
		`(signature=abc123) sig: abc123.`:                           `(signature=[redacted] sig: [redacted].`,
		`authorization: Bearer abc123`:                              `authorization: [redacted]`,
		`{"Authorization":["Bearer abc123"],"status":401}`:          `{"Authorization":[redacted],"status":401}`,
		`map[Authorization:[Basic abc123] Accept:[*/*]]`:            `map[Authorization:[redacted] Accept:[*/*]]`,
		`Cookie: sid=abc123; other=abc123 refused`:                  `Cookie: [redacted] refused`,
		`code: abc123`:               `code: [redacted]`,
		`{"code":"4/0Abc123","n":1}`: `{"code":[redacted],"n":1}`,
		`code=123456`:                `code=[redacted]`,
		`client_secret=abc123 accessToken: abc123 X-Api-Key: abc123`:       `client_secret=[redacted] accessToken: [redacted] X-Api-Key: [redacted]`,
		`answer "{\"token\":\"abc123\",\"n\":1}"`:                          `answer "{\"token\":[redacted],\"n\":1}"`,
		`{"password":"abc\"123","n":1}`:                                    `{"password":[redacted],"n":1}`,
		`{"password":"abc123`:                                              `{"password":[redacted]`,
		`dial amqp://user:p@ss@host:5672/x failed`:                         `dial amqp://host:5672/x failed`,
		`redis://:abc123@host`:                                             `redis://host`,
		`open '/callback?state=abc123'`:                                    `open '/callback'`,
		`Get "https://api.example.com/people/user%40example.com": refused`: `Get "https://api.example.com/people/[email]": refused`,
	} {
		if got := logtext.Text(given); got != want {
			t.Errorf("Text(%q)\n got %q\nwant %q", given, got, want)
		}
	}
}

// Hypothesis: cutting secrets also cuts what explains a failure.
func TestTextKeepsOrdinaryText(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		`the key was refused and the code is unknown`,
		`duplicate key value violates unique constraint "goals_pkey" (SQLSTATE 23505)`,
		`ERROR: invalid input syntax for type json (SQLSTATE 22P02)`,
		`code: 22P02`, `{"code":"40001"}`, `code=P0001`,
		`HTTP 503`, `status code: 503`, `{"code":404,"status":"NOT_FOUND"}`, `exit code: 1`, `error code: 1015.`,
		`unknown field "token"`, `missing "api_key" in the answer`, `unexpected token < in JSON at position 0`,
		`sort_key: title`, `sort-key: title`, `monkey: business`, `status_code=429`,
		`is the session over? "what?" no`, `passwords are not logged; cookies: none are kept`,
		`read tcp 10.0.0.1:443: connection reset by peer`, `postgres://host:5432/db refused`,
		`read "a/b.json": no such file`, `50% of 40 goals`, `listed 9 of 10 goals`,
	} {
		if got := logtext.Text(text); got != text {
			t.Errorf("Text(%q) = %q, want it unchanged", text, got)
		}
	}
}

// Hypothesis: an endless text is cleaned in full, or cutting it short leaves
// half a secret that is no longer recognised.
func TestTextIsBounded(t *testing.T) {
	t.Parallel()

	const bound = 16 << 10

	query := "https://api.example.com/a?x=" + strings.Repeat("a", bound-60)

	for _, text := range []string{
		query + " mail owner@example" + strings.Repeat("x", bound) + ".com",
		"https://owner:" + strings.Repeat("hunter2", bound) + "@host",
	} {
		if got := logtext.Text(text); strings.Contains(got, "owner") || strings.Contains(got, "hunter2") || got == "" {
			t.Errorf("a text of %d bytes became %q", len(text), got)
		}
	}
}

func FuzzText(f *testing.F) {
	for _, seed := range []string{
		"", `{"token":"abc123"}`, `key="abc`, `code: \"`, `Cookie: a=b; c=`, `postgres://user:pw@host/db`, `parse "callback?code=abc123"`,
		`user%40example.com`, "token:\xff\x00", `password='\`, `authorization: bearer`, `code=code=code=`, `secret:[[[`, `://@?#%`,
	} {
		f.Add(seed)
	}

	const (
		marker = "Zq7Zq7Zq7"
		limit  = 1000
	)

	f.Fuzz(func(t *testing.T, text string) {
		if strings.Contains(text, marker) {
			t.Skip()
		}

		got := logtext.Text(text + " token=" + marker)
		if strings.Contains(got, marker) {
			t.Errorf("Text(%q) keeps the token: %q", text, got)
		}

		if len([]rune(got)) > limit || strings.ContainsAny(got, "\r\n\x00") {
			t.Errorf("Text(%q) = %q, want one bounded line", text, got)
		}
	})
}

// Hypothesis: a cleaned error is no error value any more, or still leads to the
// raw text through its chain.
func TestCleanStaysAnErrorWithoutItsChain(t *testing.T) {
	t.Parallel()

	if logtext.Clean(nil) != nil {
		t.Error("no error became one")
	}

	raw := &url.Error{Op: "Get", URL: "https://api.example.com/a?key=abc123", Err: context.DeadlineExceeded}
	got := logtext.Clean(raw)

	if got == nil || errors.Unwrap(got) != nil || got.Error() != logtext.Error(raw) {
		t.Fatalf("Clean() = %v", got)
	}

	var line bytes.Buffer

	slog.New(slog.NewJSONHandler(&line, nil)).ErrorContext(t.Context(), "failed", "error", got)

	if !strings.Contains(line.String(), "https://api.example.com/a") || strings.Contains(line.String(), "abc123") {
		t.Errorf("logged %s", line.String())
	}
}
