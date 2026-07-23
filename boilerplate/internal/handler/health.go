package handler

import (
	"io"
	"net/http"
)

// Health reports whether the HTTP process is accepting requests.
//
//	@Summary		Service health check
//	@Description	Returns OK when the HTTP process is accepting requests.
//	@Tags			operations
//	@Produce		plain
//	@Success		200	{string}	string	"ok"
//	@Router			/health [get]
func Health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ok\n")
}
