package quotaapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	readGroup  = "misc-reads"
	writeGroup = "quota"
	localHost  = "local"
	maxBody    = 2 << 20

	refreshWait   = 20 * time.Second
	refreshHeader = "x-am-quota-refresh"
)

type Snooze interface {
	Annotate(ctx context.Context, snap map[string]any, now time.Time)
	Set(ctx context.Context, key string, until, now time.Time) (string, error)
	Clear(ctx context.Context, key string, now time.Time) (bool, error)
}

type Refresher struct {
	Kind string
	Run  func(ctx context.Context, host string) (bool, error)
}

type ForceProbe func(ctx context.Context, host string, account *string) (string, qm.Quota, error)

type Redeem struct {
	Get          func(key string) (qm.Quota, bool)
	Base         func(host string, identity *string) string
	Home         func(ctx context.Context, host, identity string) (*string, error)
	Consume      func(ctx context.Context, host string, home *string, method string, params map[string]any) (any, error)
	RefreshCodex func(ctx context.Context, host string) (bool, error)
	Held         func(ctx context.Context) []db.Bot
	BotHost      func(ctx context.Context, botID string) (string, error)
	Prompt       func(ctx context.Context, botID, text, clientRequestID string) error
}

type Runtime struct {
	Known      func(ctx context.Context, host string) bool
	Snapshot   func(ctx context.Context) map[string]any
	Snooze     Snooze
	Now        func() time.Time
	Hosts      func(ctx context.Context) []string
	Background func(name string, fn func(context.Context))
	NewTimer   func(time.Duration) ports.Timer
	Refreshers []Refresher
	Probe      ForceProbe
	Redeem     *Redeem
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	if rt.Known == nil || rt.Snapshot == nil || rt.Snooze == nil || rt.Now == nil || rt.Hosts == nil || rt.Background == nil {
		return errors.New("quotaapi: the quota store, host table or reset snooze is not wired")
	}
	if len(rt.Refreshers) > 0 && rt.NewTimer == nil {
		return errors.New("quotaapi: refresh timer is not wired")
	}
	if r := rt.Redeem; r != nil && (r.Get == nil || r.Base == nil || r.Home == nil || r.Consume == nil || r.RefreshCodex == nil || r.Held == nil || r.BotHost == nil || r.Prompt == nil) {
		return errors.New("quotaapi: reset credit redemption is only partly wired")
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteGroup("/api/quota", readGroup, deps.UserAndBot, serve(always, getQuota))
	deps.RouteWrite(http.MethodPost, "/api/quota/probe", writeGroup, deps.UserAndProxiedBot, serve(
		func(rt *Runtime) bool { return rt.Probe != nil }, probeQuota))
	deps.RouteWrite(http.MethodPost, "/api/quota/reset-credit/use", writeGroup, deps.UserOnly, serve(
		func(rt *Runtime) bool { return rt.Redeem != nil }, useResetCredit))
	deps.RouteWrite(http.MethodPut, "/api/quota/reset-credit/snooze", writeGroup, deps.UserOnly, serve(always, putSnooze))
	deps.RouteWrite(http.MethodDelete, "/api/quota/reset-credit/snooze", writeGroup, deps.UserOnly, serve(always, deleteSnooze))
}

var errToRust = errors.New("quotaapi: left to Rust")

type response struct {
	body    any
	pending bool
}

type handler func(rt *Runtime, r *http.Request) (response, error)

func always(*Runtime) bool { return true }

func serve(ready func(*Runtime) bool, h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil || !ready(rt) {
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
			if out.pending {
				w.Header().Set(refreshHeader, "pending")
			}
			write(w, http.StatusOK, out.body)
		}
	})
}

func (rt *Runtime) refresh(hosts []string) (finished bool) {
	done := make(chan struct{})
	rt.Background("quota-refresh", func(ctx context.Context) {
		defer close(done)
		qm.ForEachHost(hosts, func(host string) {
			finish := make(chan struct{}, len(rt.Refreshers))
			for _, f := range rt.Refreshers {
				go func() {
					defer gosafe.Recover("quotaapi.Runtime.refresh")
					defer func() { finish <- struct{}{} }()
					if _, err := f.Run(ctx, host); err != nil {
						slog.Warn("quota refresh failed", "host", host, "kind", f.Kind, "error", err)
					}
				}()
			}
			for range rt.Refreshers {
				<-finish
			}
		})
	})
	timer := rt.NewTimer(refreshWait)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C():
		return false
	}
}

func getQuota(rt *Runtime, r *http.Request) (response, error) {
	q, ok := plainQuery(r)
	if !ok {
		return response{}, errToRust
	}
	ctx, pending := r.Context(), false
	if flag(q["refresh"]) {
		if len(rt.Refreshers) == 0 {
			return response{}, errToRust
		}
		hosts := []string{q["host"]}
		if q["host"] == "" {
			hosts = rt.Hosts(ctx)
		} else if !rt.Known(ctx, q["host"]) {
			return response{}, unknownHost(q["host"])
		}
		pending = !rt.refresh(hosts)
	}
	snap := rt.Snapshot(ctx)
	rt.Snooze.Annotate(ctx, snap, rt.Now())
	return response{body: snap, pending: pending}, nil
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

func flag(v string) bool {
	switch strings.TrimSpace(v) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func decodeBody(r *http.Request, v any) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	rest := r.Body
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), rest}
	if err != nil || len(raw) > maxBody {
		return false
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mt != "application/json" && (!strings.HasPrefix(mt, "application/") || !strings.HasSuffix(mt, "+json"))) {
		return false
	}
	return serdejson.Unmarshal(raw, v) == nil
}

func write(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.MarshalSorted(v)
	if err != nil {
		slog.Warn("quota response was not serialized", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = upstream(err.Error())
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

func upstream(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func badValue(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBadValue, Body: body}
}

func unknownHost(host string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{
		"error": "not_found", "what": "host", "host": host, "message": "unknown host `" + host + "`",
	}}
}
