package quotaapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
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
	History    func(ctx context.Context, identity string, since, until time.Time) (qm.History, error)
	Snooze     Snooze
	Now        func() time.Time
	Hosts      func(ctx context.Context) []string
	Background func(name string, fn func(context.Context))
	NewTimer   func(time.Duration) ports.Timer
	Refreshers []Refresher
	HasRole    func(ctx context.Context, botID string) (bool, error)
	Probe      ForceProbe
	Redeem     *Redeem
	Forecast   func(ctx context.Context, snap map[string]any)
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	if rt.Known == nil || rt.Snapshot == nil || rt.Snooze == nil || rt.Now == nil || rt.Hosts == nil || rt.Background == nil {
		return errors.New("quotaapi: the quota store, host table or reset snooze is not wired")
	}
	if len(rt.Refreshers) > 0 && rt.NewTimer == nil {
		return errors.New("quotaapi: refresh timer is not wired")
	}
	if len(rt.Refreshers) > 0 && rt.HasRole == nil {
		return errors.New("quotaapi: refresh role lookup is not wired")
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
	deps.RouteGroup("/api/quota/history", readGroup, deps.UserAndBot, serve(
		func(rt *Runtime) bool { return rt.History != nil }, getQuotaHistory))
	deps.RouteWrite(http.MethodPost, "/api/quota/probe", writeGroup, deps.UserAndBot, serve(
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
			deps.NotReady(w, r)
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

func (rt *Runtime) mayRefresh(ctx context.Context) error {
	denied := &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "user_only"}}
	p, _ := auth.FromContext(ctx)
	switch p.Kind {
	case auth.User:
		return nil
	case auth.Bot:
		if rt.HasRole == nil {
			return denied
		}
		role, err := rt.HasRole(ctx, p.BotID)
		if err != nil {
			return upstream(err.Error())
		}
		if role {
			return nil
		}
	case auth.Unauthenticated, auth.Service, auth.Child:
	}
	return denied
}

func getQuotaHistory(rt *Runtime, r *http.Request) (response, error) {
	q := plainQuery(r)
	identity := strings.TrimSpace(q["identity"])
	if identity == "" {
		return response{}, badValue(map[string]any{"error": "bad_request", "message": "identity is required"})
	}
	parse := func(name string, fallback time.Time) (time.Time, error) {
		raw := strings.TrimSpace(q[name])
		if raw == "" {
			return fallback, nil
		}
		return time.Parse(time.RFC3339, raw)
	}
	until, err := parse("until", rt.Now())
	if err != nil {
		return response{}, badValue(map[string]any{"error": "bad_request", "message": "until must be RFC3339"})
	}
	since, err := parse("since", until.Add(-24*time.Hour))
	if err != nil {
		return response{}, badValue(map[string]any{"error": "bad_request", "message": "since must be RFC3339"})
	}
	body, err := rt.History(r.Context(), identity, since, until)
	if err != nil {
		return response{}, err
	}
	return response{body: body}, nil
}

func getQuota(rt *Runtime, r *http.Request) (response, error) {
	q := plainQuery(r)
	ctx, pending := r.Context(), false
	if flag(q["refresh"]) {
		if err := rt.mayRefresh(ctx); err != nil {
			return response{}, err
		}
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
	if rt.Forecast != nil {
		rt.Forecast(ctx, snap)
	}
	return response{body: snap, pending: pending}, nil
}

func plainQuery(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, pair := range axumjson.ParsePairs(r.URL.RawQuery) {
		out[pair[0]] = pair[1]
	}
	return out
}

func flag(v string) bool {
	switch strings.TrimSpace(v) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func write(w http.ResponseWriter, status int, v any) {
	httpx.SortedJSON(w, status, v, "quota response was not serialized")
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
