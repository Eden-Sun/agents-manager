package projects

import (
	"encoding/json"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type endpoint func(d deps.Deps, w http.ResponseWriter, r *http.Request) *apiError

type apiError struct {
	status int
	body   any
}

func (e *apiError) write(w http.ResponseWriter) {
	writeJSON(w, e.status, e.body)
}

func dbError(err error) *apiError {
	return &apiError{status: http.StatusBadGateway, body: map[string]any{"error": "upstream", "message": err.Error()}}
}

func notFound(what string) *apiError {
	return &apiError{status: http.StatusNotFound, body: map[string]any{"error": "not_found", "what": what}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func register(pattern string, a deps.Access, ep endpoint) {
	deps.Route(pattern, a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e := ep(*deps.Current(), w, r); e != nil {
			e.write(w)
		}
	}))
}
