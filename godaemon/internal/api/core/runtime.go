package core

import (
	"errors"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const Group = "core"

type Runtime struct {
	Store  *db.CoreStore
	Locks  ports.BotLock
	Emit   func(kind string, payload map[string]any)
	Caller func(r *http.Request) string
	Config ConfigWriter
	Views  Views

	BotsRuntime
	RelayRuntime
	LifeRuntime
	ProjRuntime
}

var runtime atomic.Pointer[Runtime]

var ErrMissingDeps = errors.New("api/core: missing dependency")

func Configure(rt Runtime) error {
	if rt.Store == nil || !rt.BotsRuntime.ready() || !rt.RelayRuntime.ready() || !rt.LifeRuntime.ready() {
		return ErrMissingDeps
	}
	runtime.Store(&rt)
	return nil
}

func reset() { runtime.Store(nil) }

func ready(h func(http.ResponseWriter, *http.Request, *Runtime)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := runtime.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		h(w, r, rt)
	})
}

func writeErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": err.Error()})
		return
	}
	status := lc.HTTPStatus()
	body := lc.Body
	switch lc.Kind {
	case ports.LcNotFound:
		body = map[string]any{"error": "not_found", "what": lc.Message}
	case ports.LcBad:
		body = map[string]any{"error": "bad_request", "message": lc.Message}
	case ports.LcUpstream:
		body = map[string]any{"error": "upstream", "message": upstreamMessage(lc)}
	case ports.LcUnavailable:
		retry := int64(10)
		if v, ok := asInt(body["retry_after_secs"]); ok {
			retry = v
		}
		w.Header().Set("Retry-After", strconv.FormatInt(max(retry, 1), 10))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
	}
	if body == nil {
		body = map[string]any{}
	}
	writeJSON(w, status, body)
}

func upstreamMessage(lc *ports.LcError) string {
	if lc.Message == "" && lc.Cause != nil {
		return lc.Cause.Error()
	}
	return lc.Message
}

func asInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if n == float64(int64(n)) {
			return int64(n), true
		}
	}
	return 0, false
}

func bad(msg string) *ports.LcError { return &ports.LcError{Kind: ports.LcBad, Message: msg} }

func optionalBody(r *http.Request, fields map[string]axumjson.Field) (present, ok bool) {
	if r.Header.Get("Content-Type") == "" {
		return false, true
	}
	return true, axumjson.Decode(r, fields)
}

func principal(r *http.Request) auth.Principal {
	p, _ := auth.FromContext(r.Context())
	return p
}
