package updatesread

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	group       = "updates-read"
	defaultKind = "claude"
	localHost   = "local"
)

type Runtime struct {
	Changelog func() (lookup func(ctx context.Context, host, kind, from, to string) changelog.Reply, ready bool)
	Upstream  func() (items map[string]any, ready bool)
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

func init() {
	deps.RouteGroup("/api/changelog", group, deps.UserOnly, http.HandlerFunc(getChangelog))
	deps.RouteGroup("/api/upstream-updates", group, deps.UserAndBot, http.HandlerFunc(getUpstreamUpdates))
}

func getChangelog(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if rt == nil || rt.Changelog == nil {
		deps.NotReady(w, r)
		return
	}
	lookup, ready := rt.Changelog()
	if !ready {
		deps.NotReady(w, r)
		return
	}
	var kind, host, from, to *string
	if axumjson.WriteRefused(w, axumjson.Query(r, axumjson.Option("kind", &kind), axumjson.Option("host", &host), axumjson.Option("from", &from), axumjson.Option("to", &to))) {
		return
	}
	reply(w, r, lookup(r.Context(), orElse(host, localHost), orElse(kind, defaultKind), orElse(from, ""), orElse(to, "")))
}

func orElse(v *string, fallback string) string {
	if v == nil || strings.TrimSpace(*v) == "" {
		return fallback
	}
	return *v
}

func getUpstreamUpdates(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if rt == nil || rt.Upstream == nil {
		deps.NotReady(w, r)
		return
	}
	items, ready := rt.Upstream()
	if !ready {
		deps.NotReady(w, r)
		return
	}
	reply(w, r, items)
}

func reply(w http.ResponseWriter, r *http.Request, v any) {
	body, err := serdejson.MarshalSorted(v)
	if err != nil {
		deps.Fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
