package projgit

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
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

var errAnswered = errors.New("projgit: the response is already written")

func serve(h func(s *Service, w http.ResponseWriter, r *http.Request, id string) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := current.Load()
		if s == nil {
			deps.Proxy(w, r)
			return
		}
		if !axumbody.Path(w, r, "id") {
			return
		}
		body, err := h(s, w, r, r.PathValue("id"))
		var lc *ports.LcError
		switch {
		case errors.Is(err, errAnswered):
		case err == nil:
			writeJSON(w, http.StatusOK, body)
		case errors.As(err, &lc):
			writeLc(w, lc)
		default:
			writeLc(w, upstream(err))
		}
	})
}

func getGit(s *Service, _ http.ResponseWriter, r *http.Request, id string) (any, error) {
	return s.Summary(r.Context(), id)
}

type commitBody struct {
	_       struct{} `serde:"CommitBody"`
	Message string   `json:"message"`
}

func postCommit(s *Service, w http.ResponseWriter, r *http.Request, id string) (any, error) {
	var b commitBody
	if !axumbody.Read(w, r, &b) {
		return nil, errAnswered
	}
	return s.Commit(r.Context(), id, b.Message)
}

func postPush(s *Service, _ http.ResponseWriter, r *http.Request, id string) (any, error) {
	return s.Push(r.Context(), id)
}

func postPull(s *Service, _ http.ResponseWriter, r *http.Request, id string) (any, error) {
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
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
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
