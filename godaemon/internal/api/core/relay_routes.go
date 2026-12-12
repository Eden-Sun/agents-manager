package core

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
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
		if rt.Relay.RouteProblem() != "" || routeGap(r.URL.Path, rt.Relay.Hosts, rt.Relay.Support, rt.Relay.Watch, rt.Relay.Sessions) != "" {
			deps.Proxy(w, r)
			return
		}
		h(w, r, rt.Relay)
	})
}

type formField struct {
	name string
	req  *string
	opt  **string
}

func need(name string, dst *string) formField    { return formField{name: name, req: dst} }
func option(name string, dst **string) formField { return formField{name: name, opt: dst} }

func decodeForm(r *http.Request, fields ...formField) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
	if err != nil || len(raw) > maxBody {
		return false
	}
	if !axumFormContentType(r.Header) {
		return false
	}
	vals, err := url.ParseQuery(string(raw))
	if err != nil {
		return false
	}
	for k, vs := range vals {
		if !utf8.ValidString(k) || slices.ContainsFunc(vs, func(v string) bool { return !utf8.ValidString(v) }) {
			return false
		}
	}
	for _, f := range fields {
		vs := vals[f.name]
		if len(vs) > 1 || len(vs) == 0 && f.req != nil {
			return false
		}
		switch {
		case len(vs) == 0:
		case f.req != nil:
			*f.req = vs[0]
		default:
			v := vs[0]
			*f.opt = &v
		}
	}
	return true
}

func axumFormContentType(h http.Header) bool {
	vs := h.Values("Content-Type")
	if len(vs) == 0 {
		return false
	}
	for i := 0; i < len(vs[0]); i++ {
		if c := vs[0][i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return strings.HasPrefix(vs[0], "application/x-www-form-urlencoded")
}

func writeResult(w http.ResponseWriter, res relay.SpawnResult) {
	writeJSON(w, res.Status, res.Body)
}

func spawnBegin(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.SpawnBegin
	var timeout, purpose, pane, child, kind, identity, model *string
	if !decodeForm(r, need("bot_id", &b.BotID), option("timeout_ms", &timeout), option("purpose", &purpose), option("pane_id", &pane),
		option("child_name", &child), option("kind", &kind), option("identity", &identity), option("model", &model)) {
		deps.Proxy(w, r)
		return
	}
	b.TimeoutMs, b.Purpose, b.PaneID, b.ChildName, b.Kind, b.Identity, b.Model =
		orEmpty(timeout), orEmpty(purpose), orEmpty(pane), orEmpty(child), orEmpty(kind), orEmpty(identity), orEmpty(model)
	writeResult(w, d.SpawnBegin(r.Context(), r.Header, b))
}

func spawnFinish(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.SpawnFinish
	var purpose *string
	if !decodeForm(r, need("bot_id", &b.BotID), need("permit_id", &b.PermitID), need("pane_id", &b.PaneID), option("purpose", &purpose)) {
		deps.Proxy(w, r)
		return
	}
	b.Purpose = orEmpty(purpose)
	writeResult(w, d.SpawnFinish(r.Context(), r.Header, b))
}

func spawnAbort(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.SpawnAbort
	if !decodeForm(r, need("bot_id", &b.BotID), need("permit_id", &b.PermitID)) {
		deps.Proxy(w, r)
		return
	}
	writeResult(w, d.SpawnAbort(r.Context(), r.Header, b))
}

func spawnClaim(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.SpawnClaim
	var parent *string
	if !decodeForm(r, need("bot_id", &b.BotID), option("parent_run_id", &parent), need("pane_id", &b.PaneID)) {
		deps.Proxy(w, r)
		return
	}
	b.ParentRunID = orEmpty(parent)
	writeResult(w, d.SpawnClaim(r.Context(), r.Header, b))
}

func relayAnnounce(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.RelayAnnounce
	var to *string
	if !decodeForm(r, need("bot_id", &b.BotID), option("to_agent", &to), option("to_bot_id", &b.ToBotID), option("to_run_id", &b.ToRunID),
		option("delivery_id", &b.DeliveryID), need("text", &b.Text), option("ack", &b.Ack), option("reply_to", &b.ReplyTo)) {
		deps.Proxy(w, r)
		return
	}
	b.ToAgent = orEmpty(to)
	writeResult(w, d.RelayAnnounce(r.Context(), r.Header, b))
}

func relayPane(w http.ResponseWriter, r *http.Request, d *relay.Deps) {
	var b relay.RelayPane
	var purpose *string
	if !decodeForm(r, need("bot_id", &b.BotID), need("pane_id", &b.PaneID), option("purpose", &purpose)) {
		deps.Proxy(w, r)
		return
	}
	b.Purpose = orEmpty(purpose)
	writeResult(w, d.RelayPane(r.Context(), r.Header, b))
}

func orEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
