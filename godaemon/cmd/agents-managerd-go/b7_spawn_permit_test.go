package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
)

const b7Seed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('b7-p','/tmp/b7','b7','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('b7-b','b7-p','b7-b','claude','b7-token','t','user');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,started_at) VALUES('b7-run','b7-b','running','idle','b7-pane','b7-agent','b7','t');
`

type b7Herdr struct {
	*portstest.FakeHerdrPort
	probe func()
}

func (h *b7Herdr) PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string) (*ports.HerdrPaneInfo, error) {
	if h.probe != nil {
		h.probe()
	}
	return h.FakeHerdrPort.PaneGet(ctx, fence, session, pane)
}

type b7Env struct {
	*w72Env
	pane *b7Herdr
}

func b7Core(t *testing.T) *b7Env {
	t.Helper()
	e := &b7Env{w72Env: &w72Env{bp1Env: bp1Core(t)}, pane: &b7Herdr{FakeHerdrPort: portstest.NewFakeHerdrPort(portstest.NewCallLog())}}
	apibotExec(t, e.c, b7Seed)
	hosts := runwire.SpawnHosts{Auth: e.c.hosts.authority, Sessions: e.c.rt.HostRuntime, Herdr: e.pane}
	d := e.c.api.relay.deps
	d.Hosts, d.Herdr = apiRelayHosts{hosts, e.c.rt.Mode}, apiRelayHosts{hosts, e.c.rt.Mode}
	e.pane.SetPane(ports.HerdrPaneInfo{ID: "b7-new", Cwd: t.TempDir()})
	t.Setenv(deps.P2GroupsEnv, "core,bot-ops")
	e.runtime(nil)
	return e
}

func (e *b7Env) spawn(ctx context.Context, step, permit string) *httptest.ResponseRecorder {
	e.t.Helper()
	form := url.Values{"bot_id": {"b7-b"}, "pane_id": {"b7-new"}, "purpose": {"agent"}, "child_name": {"b7-kid"}, "kind": {"claude"}}
	if permit != "" {
		form.Set("permit_id", permit)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/relay/spawn/"+step, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-AM-Bot-Token", "b7-token")
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w
}

func (e *b7Env) permit() string {
	e.t.Helper()
	w := e.spawn(e.t.Context(), "begin", "")
	permit, _ := e.json(w)["permit_id"].(string)
	if w.Code != http.StatusOK || permit == "" {
		e.t.Fatalf("begin: %d %s", w.Code, w.Body)
	}
	return permit
}

func (e *b7Env) rotate() *httptest.ResponseRecorder {
	return e.send(http.MethodPost, "/api/bots/b7-b/credential/rotate", "")
}

func (e *b7Env) wantRotate(when string, reason string) {
	e.t.Helper()
	w := e.rotate()
	if v := e.json(w); w.Code != http.StatusConflict || v["reason"] != reason {
		e.t.Errorf("rotating %s: %d %s, want 409 %s", when, w.Code, w.Body, reason)
	}
}

func TestTheSpawnStepsAndTheRotationAreServedTogetherOrNotAtAll(t *testing.T) {
	e := b7Core(t)
	c := e.c
	served := func(what string, want bool) {
		t.Helper()
		for _, step := range []string{"begin", "finish", "abort"} {
			before := len(e.upstream)
			w := e.spawn(t.Context(), step, "none")
			if got := len(e.upstream) == before; got != want {
				t.Errorf("%s: spawn/%s served here %v, want %v (%d %s)", what, step, got, want, w.Code, w.Body)
			}
		}
	}
	rotateRefused := func(what string) {
		t.Helper()
		before := len(e.upstream)
		if w := e.rotate(); len(e.upstream) != before+1 || e.count("SELECT COUNT(*) FROM bots WHERE id='b7-b' AND hook_token='b7-token'") != 1 {
			t.Errorf("%s: the rotation was served here: %d %s", what, w.Code, w.Body)
		}
	}
	served("fully wired", true)
	for what, drop := range map[string]func() func(){
		"no pane scan": func() func() {
			old := c.run.reconcile.scan
			c.run.reconcile.scan = nil
			return func() { c.run.reconcile.scan = old }
		},
		"no models refresh": func() func() {
			old := c.run.modelsRefresh
			c.run.modelsRefresh = nil
			return func() { c.run.modelsRefresh = old }
		},
		"no restart recovery": func() func() {
			old := c.run.reconcile.restart
			c.run.reconcile.restart = nil
			return func() { c.run.reconcile.restart = old }
		},
		"no start preflight": func() func() { return e.absent("lcRun.peers.StartPreflight") },
		"no pane hosts": func() func() {
			d := c.api.relay.deps
			old := d.Hosts
			d.Hosts = nil
			return func() { d.Hosts = old }
		},
	} {
		restore := drop()
		served(what, false)
		rotateRefused(what)
		restore()
	}
	served("wired again", true)
	deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed(bp1UIToken), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			return
		}
		e.upstream = append(e.upstream, bp1Forward{method: r.Method})
		w.WriteHeader(http.StatusTeapot)
	})})
	for groups, together := range map[string]bool{"core": false, "bot-ops": false, "core,bot-ops": true} {
		t.Setenv(deps.P2GroupsEnv, groups)
		served("groups "+groups, together)
		if !together {
			rotateRefused("groups " + groups)
		}
	}
}

func TestAnOpenSpawnPermitHoldsOffTheRotationUntilItIsSettled(t *testing.T) {
	e := b7Core(t)
	permit := e.permit()
	e.wantRotate("between begin and finish", "child_spawn_in_progress")
	if w := e.spawn(t.Context(), "abort", permit); w.Code != http.StatusOK || e.json(w)["released"] != true {
		t.Fatalf("abort: %d %s", w.Code, w.Body)
	}
	if w := e.spawn(t.Context(), "finish", permit); w.Code != http.StatusConflict || e.json(w)["reason"] != "spawn_permit_missing" {
		t.Fatalf("an aborted permit cannot be finished: %d %s", w.Code, w.Body)
	}
	permit = e.permit()
	if w := e.spawn(t.Context(), "finish", permit); w.Code != http.StatusOK || e.json(w)["registered"] != true {
		t.Fatalf("finish: %d %s", w.Code, w.Body)
	}
	if w := e.spawn(t.Context(), "abort", permit); w.Code != http.StatusOK || e.json(w)["released"] != false {
		t.Fatalf("a finished permit has nothing left to abort: %d %s", w.Code, w.Body)
	}
	if n := e.count("SELECT COUNT(*) FROM panes WHERE pane_id='b7-new' AND owner_bot_id='b7-b'"); n != 1 {
		t.Fatalf("%d registered panes", n)
	}
	e.wantRotate("with the new pane alive", "live_children_use_credential")
}

func TestABeginInterruptedWhileThePaneIsCheckedLeavesNoPermit(t *testing.T) {
	e := b7Core(t)
	ctx, drop := context.WithCancel(t.Context())
	defer drop()
	e.pane.probe = drop
	if w := e.spawn(ctx, "begin", ""); w.Code == http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.pane.probe = nil
	if ctx.Err() == nil {
		t.Fatal("the pane was never checked")
	}
	if n := e.count("SELECT COUNT(*) FROM child_credentials"); n != 0 {
		t.Fatalf("%d child credentials were issued", n)
	}
	if err := e.c.run.spawnGate.BeginRotation("b7-b"); err != nil {
		t.Fatalf("the abandoned permit still holds off the rotation: %v", err)
	}
	e.c.run.spawnGate.EndRotation("b7-b")
}
