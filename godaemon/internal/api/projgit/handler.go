package projgit

import (
	"errors"
	"log/slog"
	"net/http"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const Group = "projgit"

func init() {
	deps.RouteGroup("/api/projects/{id}/git", Group, deps.UserAndBot, serve(getGit))
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/git/commit", Group, deps.UserAndBot, serve(postCommit))
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/git/push", Group, deps.UserAndBot, serve(postPush))
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/git/pull", Group, deps.UserAndBot, serve(postPull))
}

var errToRust = errors.New("projgit: request goes to rust")

func serve(h func(s *Service, r *http.Request, id string) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := current.Load()
		id := r.PathValue("id")
		if s == nil || !utf8.ValidString(id) {
			deps.Proxy(w, r)
			return
		}
		body, err := h(s, r, id)
		var lc *ports.LcError
		switch {
		case errors.Is(err, errToRust):
			deps.Proxy(w, r)
		case err == nil:
			writeJSON(w, http.StatusOK, body)
		case errors.As(err, &lc):
			writeLc(w, lc)
		default:
			writeLc(w, upstream(err))
		}
	})
}

func getGit(s *Service, r *http.Request, id string) (any, error) {
	return s.Summary(r.Context(), id)
}

func postCommit(s *Service, r *http.Request, id string) (any, error) {
	var message string
	if !axumjson.Decode(r, map[string]axumjson.Field{"message": {Dst: &message, Required: true}}) {
		return nil, errToRust
	}
	return s.Commit(r.Context(), id, message)
}

func postPush(s *Service, r *http.Request, id string) (any, error) {
	return s.Push(r.Context(), id)
}

func postPull(s *Service, r *http.Request, id string) (any, error) {
	return s.Pull(r.Context(), id)
}

func writeLc(w http.ResponseWriter, e *ports.LcError) {
	body := e.Body
	switch e.Kind {
	case ports.LcNotFound:
		body = map[string]any{"error": "not_found", "what": e.Message}
	case ports.LcBad:
		body = map[string]any{"error": "bad_request", "message": e.Message}
	case ports.LcUpstream:
		body = map[string]any{"error": "upstream", "message": e.Message}
	default:
	}
	writeJSON(w, e.HTTPStatus(), body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.MarshalSorted(v)
	if err != nil {
		slog.Warn("projgit 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
