package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
)

// StatusClientClosedRequest is the status logged for a request its client
// cancelled (nginx's 499); the client never sees it.
const StatusClientClosedRequest = 499

type HandlerFunc func(http.ResponseWriter, *http.Request) error

func Handle(next HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := next(w, r); err != nil {
			WriteError(w, r, err)
		}
	}
}

func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	if apiErr, ok := errors.AsType[*ProblemError](err); ok {
		writeProblem(r.Context(), w, apiErr.Problem())

		return
	}

	// A client that went away (a page left, a filter changed) cancels its
	// request's context: nobody reads the answer and nothing failed.
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		slog.InfoContext(r.Context(), "api request cancelled by the client", "error", logtext.Error(err))
		w.WriteHeader(StatusClientClosedRequest)

		return
	}

	slog.ErrorContext(r.Context(), "unhandled api error", "error", logtext.Clean(err))
	writeProblem(r.Context(), w, NewProblem(
		http.StatusInternalServerError,
		"internal_error",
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
