package hostgh

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/ghauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const group = "hostgh"

const maxBody = 2 << 20

type GitHubAuth interface {
	Status(ctx context.Context, host string) (map[string]any, error)
	Login(ctx context.Context, host string, mode, user *string) (map[string]any, error)
	Cancel(ctx context.Context, host string) (map[string]any, error)
}

var _ GitHubAuth = ghauth.Service{}

type Runtime struct {
	GitHub GitHubAuth
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

func init() {
	deps.RouteGroup("/api/hosts/{name}/gh", group, deps.UserOnly, serve(status))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/gh/login", group, deps.UserOnly, serve(login))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/gh/cancel", group, deps.UserOnly, serve(cancel))
}

type handler func(gh GitHubAuth, r *http.Request) (map[string]any, error)

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil || rt.GitHub == nil {
			deps.Proxy(w, r)
			return
		}
		p, ok := auth.FromContext(r.Context())
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "principal_unknown"})
			return
		}
		if p.Kind != auth.User {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "user_only"})
			return
		}
		out, err := h(rt.GitHub, r)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func status(gh GitHubAuth, r *http.Request) (map[string]any, error) {
	return gh.Status(r.Context(), r.PathValue("name"))
}

type loginBody struct {
	Mode *string `json:"mode"`
	User *string `json:"user"`
}

func login(gh GitHubAuth, r *http.Request) (map[string]any, error) {
	var b loginBody
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	return gh.Login(r.Context(), r.PathValue("name"), b.Mode, b.User)
}

func cancel(gh GitHubAuth, r *http.Request) (map[string]any, error) {
	return gh.Cancel(r.Context(), r.PathValue("name"))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("hostgh 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, err error) {
	var br *bodyRejection
	if errors.As(err, &br) {
		writeJSON(w, br.status, map[string]any{"error": "bad_request", "message": br.message})
		return
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = &ports.LcError{Kind: ports.LcUpstream, Message: ghauth.RedactSecrets(err.Error())}
	}
	if lc.Body != nil {
		writeJSON(w, lc.HTTPStatus(), lc.Body)
		return
	}
	switch lc.Kind {
	case ports.LcNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": lc.Message})
	case ports.LcBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": lc.Message})
	case ports.LcUpstream, ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": lc.Error()})
	}
}

type bodyRejection struct {
	status  int
	message string
}

func (b *bodyRejection) Error() string { return b.message }

func decodeBody(r *http.Request, v any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return &bodyRejection{status: http.StatusRequestEntityTooLarge, message: "Failed to buffer the request body: length limit exceeded"}
	}
	mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if perr != nil || !(mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))) {
		return &bodyRejection{status: http.StatusUnsupportedMediaType, message: "Expected request with `Content-Type: application/json`"}
	}
	if !json.Valid(raw) {
		return &bodyRejection{status: http.StatusBadRequest, message: "Failed to parse the request body as JSON"}
	}
	if err := serdejson.Unmarshal(raw, v); err != nil {
		return &bodyRejection{status: http.StatusUnprocessableEntity, message: "Failed to deserialize the JSON body into the target type: " + strings.TrimPrefix(err.Error(), "serdejson: ")}
	}
	return nil
}
