package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
)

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

	slog.ErrorContext(r.Context(), "unhandled api error", "error", err)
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
