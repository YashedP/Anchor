package api_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/api"
)

// Hypothesis: a client that went away counts as a failure of the app, or the
// one line about an unexpected error quotes the query string of a provider's URL.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestWriteErrorLevelsAndText(t *testing.T) {
	outbound := func(cause error) error {
		return &url.Error{Op: "Get", URL: "https://api.example.com/a?key=secret-value", Err: cause}
	}

	for name, test := range map[string]struct {
		gone   bool
		err    error
		status int
		level  string
	}{
		"unexpected":                   {false, outbound(errors.New("refused")), http.StatusInternalServerError, "ERROR"}, //nolint:err113 // Any error.
		"client gone":                  {true, outbound(context.Canceled), api.StatusClientClosedRequest, "INFO"},
		"client gone, another failure": {true, outbound(errors.New("refused")), http.StatusInternalServerError, "ERROR"}, //nolint:err113 // Any error.
		"cancelled by us":              {false, outbound(context.Canceled), http.StatusInternalServerError, "ERROR"},
	} {
		t.Run(name, func(t *testing.T) {
			var lines bytes.Buffer

			previous := slog.Default()

			slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			if test.gone {
				cancel()
			}

			response := httptest.NewRecorder()
			api.WriteError(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/goals", nil), test.err)

			logged := lines.String()
			if response.Code != test.status || strings.Count(logged, "\n") != 1 || !strings.Contains(logged, `"level":"`+test.level+`"`) {
				t.Errorf("status %d, logged %s", response.Code, logged)
			}

			if strings.Contains(logged, "secret-value") || !strings.Contains(logged, "https://api.example.com/a") {
				t.Errorf("logged %s, want the URL without its query string", logged)
			}
		})
	}
}
