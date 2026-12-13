package c1

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	httpx.EncodeJSON(w, status, v)
}

func notFound(w http.ResponseWriter, what string) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "what": what})
}
