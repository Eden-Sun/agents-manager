package panes

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const Group = "panes"

var ErrMissingDeps = errors.New("api/panes: every dependency is required")

type Service interface {
	Focus(ctx context.Context, paneID, host string) (map[string]any, error)
	Adopt(ctx context.Context, paneID, host string, in reconcile.AdoptIn) (map[string]any, error)
	CloseTracked(ctx context.Context, host, paneID string, confirmed bool) (map[string]any, error)
	SetAlias(ctx context.Context, paneID, host, alias string) (map[string]any, error)
}

var _ Service = (*reconcile.Panes)(nil)

type Runtime struct {
	Panes     Service
	Authority *Authority
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	if rt.Panes == nil || rt.Authority == nil {
		return ErrMissingDeps
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/panes/{id}/adopt", Group, deps.UserOnly, pane(adopt))
	deps.RouteWrite(http.MethodPost, "/api/panes/{id}/close", Group, deps.UserOnly, pane(closePane))
	deps.RouteWrite(http.MethodPost, "/api/panes/{id}/focus", Group, deps.UserOnly, pane(focus))
	deps.RouteWrite(http.MethodPut, "/api/panes/{id}/alias", Group, deps.UserOnly, pane(alias))
	deps.RouteWrite(http.MethodPost, "/api/pane-authorize", Group, deps.UserAndBot, http.HandlerFunc(authorize))
}

var errForward = errors.New("api/panes: the request is left to Rust")

type paneHandler func(rt *Runtime, r *http.Request, paneID, host string, query url.Values) (map[string]any, error)

func pane(h paneHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		paneID := r.PathValue("id")
		query, ok := validQuery(r)
		if rt == nil || !ok || !utf8.ValidString(paneID) {
			deps.Proxy(w, r)
			return
		}
		host, given := last(query, "host")
		if !given {
			host = dbview.LocalHost
		}
		out, err := h(rt, r, paneID, host, query)
		reply(w, r, out, err)
	})
}

func focus(rt *Runtime, r *http.Request, paneID, host string, _ url.Values) (map[string]any, error) {
	return rt.Panes.Focus(r.Context(), paneID, host)
}

func adopt(rt *Runtime, r *http.Request, paneID, host string, _ url.Values) (map[string]any, error) {
	var in reconcile.AdoptIn
	if len(r.Header.Values("Content-Type")) > 0 && !axumjson.Decode(r, map[string]axumjson.Field{
		"owner_bot_id": {Dst: &in.OwnerBotID},
		"purpose":      {Dst: &in.Purpose},
		"allow_gc":     {Dst: &in.AllowGC},
	}) {
		return nil, errForward
	}
	return rt.Panes.Adopt(r.Context(), paneID, host, in)
}

func closePane(rt *Runtime, r *http.Request, paneID, host string, query url.Values) (map[string]any, error) {
	confirm, _ := last(query, "confirm")
	return rt.Panes.CloseTracked(r.Context(), host, paneID, confirm == "true" || confirm == "1")
}

func alias(rt *Runtime, r *http.Request, paneID, host string, _ url.Values) (map[string]any, error) {
	var name string
	if !axumjson.Decode(r, map[string]axumjson.Field{"alias": {Dst: &name, Required: true}}) {
		return nil, errForward
	}
	return rt.Panes.SetAlias(r.Context(), paneID, host, name)
}

func authorize(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if rt == nil {
		deps.Proxy(w, r)
		return
	}
	var in Request
	if !axumjson.Decode(r, map[string]axumjson.Field{
		"kind":    {Dst: &in.Kind, Required: true},
		"target":  {Dst: &in.Target},
		"session": {Dst: &in.Session},
		"machine": {Dst: &in.Machine},
	}) {
		deps.Proxy(w, r)
		return
	}
	p, ok := auth.FromContext(r.Context())
	id, isBot := p.CallerBot()
	if !ok || !isBot {
		reply(w, r, nil, forbidden(map[string]any{"error": "forbidden"}))
		return
	}
	out, err := rt.Authority.Authorize(r.Context(), Caller{BotID: id, IsChildPrincipal: p.Kind == auth.Child}, in)
	reply(w, r, out, err)
}

func validQuery(r *http.Request) (url.Values, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	for key, values := range query {
		if !utf8.ValidString(key) {
			return nil, false
		}
		for _, v := range values {
			if !utf8.ValidString(v) {
				return nil, false
			}
		}
	}
	return query, true
}

func last(query url.Values, key string) (string, bool) {
	values := query[key]
	if len(values) == 0 {
		return "", false
	}
	return values[len(values)-1], true
}

func forbidden(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: body}
}

func reply(w http.ResponseWriter, r *http.Request, out map[string]any, err error) {
	if errors.Is(err, errForward) {
		deps.Proxy(w, r)
		return
	}
	if err == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	body := lc.Body
	switch lc.Kind {
	case ports.LcNotFound:
		body = map[string]any{"error": "not_found", "what": lc.Message}
	case ports.LcBad:
		body = map[string]any{"error": "bad_request", "message": lc.Message}
	case ports.LcUpstream:
		body = map[string]any{"error": "upstream", "message": lc.Error()}
	case ports.LcUnavailable:
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfter(body), 10))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
	}
	writeJSON(w, lc.HTTPStatus(), body)
}

func retryAfter(body map[string]any) int64 {
	switch n := body["retry_after_secs"].(type) {
	case int:
		return max(int64(n), 1)
	case int64:
		return max(n, 1)
	}
	return 10
}

func writeJSON(w http.ResponseWriter, status int, body map[string]any) {
	raw, err := serdejson.MarshalSorted(body)
	if err != nil {
		slog.Warn("api/panes 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
