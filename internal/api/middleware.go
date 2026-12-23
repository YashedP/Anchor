package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// StatusClientClosedRequest is the status logged for a request its client
// cancelled (nginx's 499); the client never sees it.
const StatusClientClosedRequest = 499

// ErrClientGone marks a failure to write the answer because the client closed
// the connection: nothing failed on this side.
var ErrClientGone = errors.New("client closed the connection")

const internalErrorCode = "internal_error"

type HandlerFunc func(http.ResponseWriter, *http.Request) error

func Handle(next HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := next(w, r); err != nil {
			WriteError(w, r, err)
		}
	}
}

// WriteError answers a request with its problem. It is the one place that
// records why a request was refused or failed: the problem's code goes on the
// request's span and line.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	if apiErr, ok := errors.AsType[*ProblemError](err); ok {
		telemetry.RecordProblem(r.Context(), apiErr.Problem().Code)
		writeProblem(r.Context(), w, apiErr.Problem())

		return
	}

	// A client that went away (a page left, a filter changed) cancels its
	// request's context: nobody reads the answer and nothing failed.
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil || errors.Is(err, ErrClientGone) {
		telemetry.RecordProblem(r.Context(), "client_closed_request")
		slog.InfoContext(r.Context(), "api request cancelled by the client", "error", logtext.Error(err))
		w.WriteHeader(StatusClientClosedRequest)

		return
	}

	telemetry.RecordProblem(r.Context(), internalErrorCode)
	slog.ErrorContext(r.Context(), "unhandled api error", "error_kind", telemetry.ErrorKind(err), "error", logtext.Clean(err))
	writeProblem(r.Context(), w, NewProblem(
		http.StatusInternalServerError,
		internalErrorCode,
		"Internal server error",
		"An unexpected error occurred.",
	))
}

func writeProblem(ctx context.Context, w http.ResponseWriter, problem Problem) {
	w.Header().Set("Content-Type", ProblemContentType)
	w.WriteHeader(problem.Status)

	if err := json.NewEncoder(w).Encode(problem); err != nil {
		slog.DebugContext(ctx, "failed to encode problem response", "error", err)
	}
}
