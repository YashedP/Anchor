package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
)

const (
	JSONContentType       = "application/json"
	MergePatchContentType = "application/merge-patch+json"
)

type StatusResponse struct {
	Status string `json:"status"`
}

func WriteJSON(ctx context.Context, w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", JSONContentType)
	w.WriteHeader(status)

	if value != nil {
		if err := json.NewEncoder(w).Encode(value); err != nil {
			slog.DebugContext(ctx, "failed to encode json response", "error", err)
		}
	}
}

func WriteNoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

func WriteAccepted(w http.ResponseWriter) {
	w.WriteHeader(http.StatusAccepted)
}
