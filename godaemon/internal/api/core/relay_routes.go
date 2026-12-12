package core

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

func init() {
	for path, h := range map[string]func(http.ResponseWriter, *http.Request, *relay.Deps){
		"/relay/spawn/begin":  spawnBegin,
		"/relay/spawn/finish": spawnFinish,
		"/relay/spawn/abort":  spawnAbort,
		"/relay/spawn/claim":  spawnClaim,
		"/relay/announce":     relayAnnounce,
		"/relay/pane":         relayPane,
	} {
		deps.RouteWrite(http.MethodPost, path, Group, deps.SelfAuthenticated, relayRoute(h))
	}
}

func relayRoute(h func(http.ResponseWriter, *http.Request, *relay.Deps)) http.Handler {
	return ready(func(w http.ResponseWriter, r *http.Request, rt *Runtime) {
		problem := rt.Relay.RouteProblem
		if d := deps.Current(); d != nil && d.Live {
			if rt.Mode != ports.ModeLive || rt.Relay == nil || d.LiveStore == nil || d.LiveStore != rt.Relay.Store {
				deps.Proxy(w, r)
				return
			}
			problem = rt.Relay.LiveRouteProblem
		}
		if problem() != "" || routeGap(r.URL.Path, rt.Relay.Hosts, rt.Relay.Support, rt.Relay.Watch, rt.Relay.Sessions) != "" {
			deps.Proxy(w, r)
			return
		}
		h(w, r, rt.Relay)
	})
}

func writeResult(w http.ResponseWriter, res relay.SpawnResult) {
	writeJSON(w, res.Status, res.Body)
}

func spawnBegin(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.SpawnBegin
	if !decodeForm(w, r, axumjson.Need("bot_id", &b.BotID), axumjson.Default("timeout_ms", &b.TimeoutMs), axumjson.Default("purpose", &b.Purpose), axumjson.Default("pane_id", &b.PaneID),
		axumjson.Default("child_name", &b.ChildName), axumjson.Default("kind", &b.Kind), axumjson.Default("identity", &b.Identity), axumjson.Default("model", &b.Model)) {
		return
	}
	writeResult(w, d.SpawnBegin(r.Context(), r.Header, b))
}

func spawnFinish(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.SpawnFinish
	if !decodeForm(w, r, axumjson.Need("bot_id", &b.BotID), axumjson.Need("permit_id", &b.PermitID), axumjson.Need("pane_id", &b.PaneID), axumjson.Default("purpose", &b.Purpose)) {
		return
	}
	writeResult(w, d.SpawnFinish(r.Context(), r.Header, b))
}

func spawnAbort(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.SpawnAbort
	if !decodeForm(w, r, axumjson.Need("bot_id", &b.BotID), axumjson.Need("permit_id", &b.PermitID)) {
		return
	}
	writeResult(w, d.SpawnAbort(r.Context(), r.Header, b))
}

func spawnClaim(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.SpawnClaim
	if !decodeForm(w, r, axumjson.Need("bot_id", &b.BotID), axumjson.Default("parent_run_id", &b.ParentRunID), axumjson.Need("pane_id", &b.PaneID)) {
		return
	}
	writeResult(w, d.SpawnClaim(r.Context(), r.Header, b))
}

func relayAnnounce(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.RelayAnnounce
	if !decodeForm(w, r, axumjson.Need("bot_id", &b.BotID), axumjson.Default("to_agent", &b.ToAgent), axumjson.Option("to_bot_id", &b.ToBotID), axumjson.Option("to_run_id", &b.ToRunID),
		axumjson.Option("delivery_id", &b.DeliveryID), axumjson.Need("text", &b.Text), axumjson.Option("ack", &b.Ack), axumjson.Option("reply_to", &b.ReplyTo)) {
		return
	}
	writeResult(w, d.RelayAnnounce(r.Context(), r.Header, b))
}

func relayPane(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.RelayPane
	if !decodeForm(w, r, axumjson.Need("bot_id", &b.BotID), axumjson.Need("pane_id", &b.PaneID), axumjson.Default("purpose", &b.Purpose)) {
		return
	}
	writeResult(w, d.RelayPane(r.Context(), r.Header, b))
}
