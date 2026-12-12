package miscreads

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const defaultRetrySecs = 10

type Runtime struct {
	Judge  *Judge
	Mem    Mem
	Models *Models
	Known  func(ctx context.Context, host string) bool
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	switch {
	case rt.Judge == nil || rt.Judge.Config == nil || rt.Judge.Keys == nil || rt.Judge.Store == nil:
		return errors.New("miscreads: judge settings source is not wired")
	case rt.Mem == nil:
		return errors.New("miscreads: mem service is not wired")
	case rt.Models == nil || rt.Models.Cache == nil || rt.Models.Lister == nil || rt.Models.Refresher == nil || rt.Models.Prefs == nil || rt.Models.BotHost == nil || rt.Models.HasRole == nil:
		return errors.New("miscreads: model lists are not wired")
	case rt.Known == nil:
		return errors.New("miscreads: host table is not wired")
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

var errToRust = errors.New("miscreads: left to Rust")

func serve(h func(rt *Runtime, r *http.Request) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		out, err := h(rt, r)
		switch {
		case errors.Is(err, errToRust):
			deps.Proxy(w, r)
		case err != nil:
			writeErr(w, err)
		default:
			write(w, http.StatusOK, out)
		}
	})
}

func write(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.MarshalSorted(v)
	if err != nil {
		slog.Warn("misc-reads response was not serialized", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, err error) {
	if axumjson.WriteRefused(w, err) {
		return
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = upstream(err)
	}
	if lc.Kind == ports.LcUnavailable {
		secs, ok := lc.Body["retry_after_secs"].(int)
		if !ok {
			secs = defaultRetrySecs
		}
		w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
	}
	body := lc.Body
	if body == nil {
		switch lc.Kind {
		case ports.LcNotFound:
			body = map[string]any{"error": "not_found", "what": lc.Message}
		case ports.LcBad:
			body = map[string]any{"error": "bad_request", "message": lc.Message}
		case ports.LcUpstream, ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
			body = map[string]any{"error": "upstream", "message": lc.Error()}
		}
	}
	write(w, lc.HTTPStatus(), body)
}

func bad(message string) *ports.LcError { return &ports.LcError{Kind: ports.LcBad, Message: message} }

func upstream(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}
