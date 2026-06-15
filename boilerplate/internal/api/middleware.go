package api

import (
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

func WriteError(w http.ResponseWriter, _ *http.Request, err error) {
	var apiErr *ProblemError
	if errors.As(err, &apiErr) {
		WriteProblem(w, apiErr.Problem())

		return
	}

	slog.Error("unhandled api error", "error", err)
	WriteProblem(w, NewProblem(
		http.StatusInternalServerError,
		"internal_error",
		"Internal server error",
		"An unexpected error occurred.",
	))
}

func WriteProblem(w http.ResponseWriter, problem Problem) {
	w.Header().Set("Content-Type", ProblemContentType)
	w.WriteHeader(problem.Status)

	if err := json.NewEncoder(w).Encode(problem); err != nil {
		slog.Debug("failed to encode problem response", "error", err)
	}
}
