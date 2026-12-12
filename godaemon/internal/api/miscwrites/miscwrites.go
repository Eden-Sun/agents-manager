package miscwrites

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

const (
	group     = "misc-writes"
	localHost = "local"
	maxBody   = 2 << 20
)

type Push interface {
	Subscribe(ctx context.Context, p auth.Principal, input webpush.SubInput) (map[string]any, error)
	Unsubscribe(ctx context.Context, p auth.Principal, endpoint string) (map[string]any, error)
	TestPush(ctx context.Context, p auth.Principal) (map[string]any, error)
	PutSettings(ctx context.Context, p auth.Principal, input webpush.SettingsInput) (map[string]any, error)
	PostPresence(ctx context.Context, p auth.Principal, input webpush.PresenceInput) (map[string]any, error)
}

type Runtime struct {
	Push      Push
	Judge     *JudgeSettings
	Collision *Collision
	Mem       *Mem
	StopHook  *StopHook
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/push/subscriptions", group, deps.UserOnly, push(subscribe))
	deps.RouteWrite(http.MethodDelete, "/api/push/subscriptions", group, deps.UserOnly, push(unsubscribe))
	deps.RouteWrite(http.MethodPost, "/api/push/test", group, deps.UserOnly, push(testPush))
	deps.RouteWrite(http.MethodPut, "/api/push/settings", group, deps.UserOnly, push(putPushSettings))
	deps.RouteWrite(http.MethodPost, "/api/push/presence", group, deps.UserOnly, push(postPresence))

	deps.RouteWrite(http.MethodPut, "/api/judge/settings", group, deps.UserAndProxiedBot, serve(
		func(rt *Runtime) bool { return rt.Judge != nil }, putJudgeSettings))
	deps.RouteWrite(http.MethodPost, "/api/judge/collision-check", group, deps.UserAndBot, serve(
		func(rt *Runtime) bool { return rt.Collision != nil }, postCollisionCheck))

	deps.RouteWrite(http.MethodPost, "/api/mem/processes/kill", group, deps.UserAndProxiedBot, serve(
		func(rt *Runtime) bool { return rt.Mem != nil }, killProcess))
	deps.RouteGroup("/api/mem/processes/pane", group, deps.UserOnly, serve(
		func(rt *Runtime) bool { return rt.Mem != nil }, panePreview))

	stop := func(rt *Runtime) bool { return rt.StopHook != nil }
	deps.RouteGroup("/api/codex/stop-hook", group, deps.UserAndProxiedBot, serve(stop, stopHookReport))
	deps.RouteWrite(http.MethodPost, "/api/codex/stop-hook/trust", group, deps.UserAndProxiedBot, serve(stop, stopHookTrust))
}

var errToRust = errors.New("miscwrites: left to Rust")

type response struct {
	status int
	body   any
	asIs   bool
}

type handler func(rt *Runtime, r *http.Request) (response, error)

func serve(ready func(*Runtime) bool, h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil || !ready(rt) {
			deps.Proxy(w, r)
			return
		}
		out, err := h(rt, r)
		if axumbody.Refuse(w, r, err) {
			return
		}
		switch {
		case errors.Is(err, errToRust):
			deps.Proxy(w, r)
		case err != nil:
			writeErr(w, err)
		default:
			write(w, out)
		}
	})
}

func push(h func(p Push, who auth.Principal, r *http.Request) (map[string]any, error)) http.Handler {
	return serve(func(rt *Runtime) bool { return rt.Push != nil }, func(rt *Runtime, r *http.Request) (response, error) {
		who, _ := auth.FromContext(r.Context())
		out, err := h(rt.Push, who, r)
		return response{status: http.StatusOK, body: out}, err
	})
}

func subscribe(p Push, who auth.Principal, r *http.Request) (map[string]any, error) {
	var in webpush.SubInput
	if err := axumbody.Decode(r, &in); err != nil {
		return nil, err
	}
	return p.Subscribe(r.Context(), who, in)
}

func unsubscribe(p Push, who auth.Principal, r *http.Request) (map[string]any, error) {
	q, ok := plainQuery(r)
	endpoint, given := q["endpoint"]
	if !ok || !given {
		return nil, axumbody.QueryRefusal(r, axumjson.Need("endpoint", new(string)))
	}
	return p.Unsubscribe(r.Context(), who, endpoint)
}

func testPush(p Push, who auth.Principal, r *http.Request) (map[string]any, error) {
	return p.TestPush(r.Context(), who)
}

func putPushSettings(p Push, who auth.Principal, r *http.Request) (map[string]any, error) {
	var in webpush.SettingsInput
	if err := axumbody.Decode(r, &in); err != nil {
		return nil, err
	}
	return p.PutSettings(r.Context(), who, in)
}

func postPresence(p Push, who auth.Principal, r *http.Request) (map[string]any, error) {
	var in webpush.PresenceInput
	if err := axumbody.Decode(r, &in); err != nil {
		return nil, err
	}
	return p.PostPresence(r.Context(), who, in)
}

func plainQuery(r *http.Request) (map[string]string, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		if len(v) != 1 || !utf8.ValidString(k) || !utf8.ValidString(v[0]) {
			return nil, false
		}
		out[k] = v[0]
	}
	return out, true
}

func write(w http.ResponseWriter, out response) {
	marshal := serdejson.MarshalSorted
	if out.asIs {
		marshal = serdejson.Marshal
	}
	raw, err := marshal(out.body)
	if err != nil {
		slog.Warn("misc-writes response was not serialized", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(out.status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = upstream(err)
	}
	if lc.Body != nil {
		write(w, response{status: lc.HTTPStatus(), body: lc.Body})
		return
	}
	switch lc.Kind {
	case ports.LcNotFound:
		write(w, response{status: http.StatusNotFound, body: map[string]any{"error": "not_found", "what": lc.Message}})
	case ports.LcBad:
		write(w, response{status: http.StatusBadRequest, body: map[string]any{"error": "bad_request", "message": lc.Message}})
	case ports.LcUpstream, ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
		write(w, response{status: http.StatusBadGateway, body: map[string]any{"error": "upstream", "message": lc.Error()}})
	}
}

func bad(message string) *ports.LcError { return &ports.LcError{Kind: ports.LcBad, Message: message} }

func upstream(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}
