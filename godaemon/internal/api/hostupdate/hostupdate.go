package hostupdate

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const Group = "hostupdate"

type Updater interface {
	Start(ctx context.Context, h http.Header, host string, kind, target *string, runner cliupdate.Runner) (map[string]any, error)
}

type Runtime struct {
	Updates      Updater
	Runner       cliupdate.Runner
	ClearAttempt func(ctx context.Context, host, kind string)
	Gaps         func() []string
}

func (rt *Runtime) ready() bool { return rt != nil && (rt.Gaps == nil || len(rt.Gaps()) == 0) }

var current atomic.Pointer[Runtime]

var ErrMissingDeps = errors.New("hostupdate: every dependency is required")

func Configure(rt Runtime) error {
	if rt.Updates == nil || rt.Runner == nil || rt.ClearAttempt == nil {
		return ErrMissingDeps
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/cli-update", Group, deps.UserAndBot, http.HandlerFunc(postCLIUpdate))
}

type updateBody struct {
	_             struct{} `serde:"CliUpdateIn"`
	Kind          *string  `json:"kind"`
	TargetVersion *string  `json:"target_version"`
}

func postCLIUpdate(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if !rt.ready() {
		deps.Proxy(w, r)
		return
	}
	var body updateBody
	if err := axumjson.OptionalBody(r, &body); err != nil {
		if !axumjson.WriteRefused(w, err) {
			deps.Proxy(w, r)
		}
		return
	}
	if err := allowed(r); err != nil {
		writeErr(w, err)
		return
	}
	host := r.PathValue("name")
	if body.Kind != nil {
		rt.ClearAttempt(r.Context(), host, *body.Kind)
	}
	out, err := rt.Updates.Start(r.Context(), r.Header, host, body.Kind, body.TargetVersion, rt.Runner)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

func allowed(r *http.Request) error {
	if err := cliupdate.RefuseBotCaller(r.Header); err != nil {
		return err
	}
	p, ok := auth.FromContext(r.Context())
	if !ok {
		return forbidden("principal_unknown")
	}
	if p.Kind != auth.User {
		return forbidden("user_only")
	}
	return nil
}

func writeErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	writeLc(w, lc)
}

func forbidden(reason string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("hostupdate 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeLc(w http.ResponseWriter, e *ports.LcError) {
	switch e.Kind {
	case ports.LcNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": e.Message})
	case ports.LcBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": e.Message})
	case ports.LcUpstream:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": e.Error()})
	case ports.LcUnavailable:
		retry := int64(10)
		if n, ok := e.Body["retry_after_secs"].(int64); ok {
			retry = max(n, 1)
		}
		w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
		writeJSON(w, http.StatusServiceUnavailable, e.Body)
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
		writeJSON(w, e.HTTPStatus(), e.Body)
	default:
		writeJSON(w, e.HTTPStatus(), e.Body)
	}
}
