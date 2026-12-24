package main

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func (e *w72Env) w73Absent(dep string) (restore func(), what string) {
	e.t.Helper()
	switch dep {
	case "sup.w":
		old := e.c.sup.w
		e.c.sup.w = nil
		return func() { e.c.sup.w = old }, "bot_lifecycle"
	case "apibot.native":
		old := e.c.apibot.native
		e.c.apibot.native = nil
		return func() { e.c.apibot.native = old }, "bot_lifecycle"
	case "hosts.cclass":
		old := e.c.hosts.cclass
		e.c.hosts.cclass = nil
		return func() { e.c.hosts.cclass = old }, "bot_lifecycle"
	}
	name, empty := strings.CutSuffix(dep, "()")
	if !empty {
		return e.absent(dep), dep
	}
	f := reflect.ValueOf(e.c.lcRun.peers).Elem().FieldByName(strings.TrimPrefix(name, "lcRun.peers."))
	old := reflect.New(f.Type()).Elem()
	old.Set(f)
	f.Set(reflect.MakeFunc(f.Type(), func([]reflect.Value) []reflect.Value { return []reflect.Value{reflect.Zero(f.Type().Out(0))} }))
	return func() { f.Set(old) }, name
}

func (e *w72Env) w73HostUp() {
	e.t.Helper()
	fence, err := e.c.hosts.auth.CurrentFence(context.Background(), "local")
	if err != nil || fence == nil {
		e.t.Fatalf("the local host has no fence: %v", err)
	}
	host := e.c.rt.HostRuntime.(*portstest.FakeHostRuntime)
	host.SetFence("local", *fence)
	host.SetBotSession("local", "w72-b", e.c.hosts.sessions.LocalSession)
	host.SetConnected(*fence, e.c.hosts.sessions.LocalSession, true)
}

func TestStartAndRestartStayOffWhileAnyPartOfTheLifecycleIsMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("kind preflight on Windows uses winenv.Find; the fake login-shell probe path does not apply")
	}
	e := w72Core(t, "claude")
	e.w73HostUp()
	needs := []string{"lcSend", "sup.w", "apibot.native", "hosts.cclass", "lcRun", "lcRun.auth", "lcRun.launcher", "events.project"}
	needs = append(needs, w72Needs("lcRun.launcher.", "Share", "Identities", "Models", "StartupDigest")...)
	for _, name := range sendwire.FieldNames() {
		if name != "Quota" {
			needs = append(needs, "lcSend.peers."+name)
		}
	}
	for _, name := range []string{
		"Messages", "Queue", "Prompt", "Prompts", "Nudger", "WatchPane", "StartHerdr", "StartForkSources", "StartNamingPolicy", "StartIdentities", "StartLauncher",
		"StartFlags", "StartTranscripts", "StartEffects", "StartAPIBots", "StartChildOps", "StartChildSafety", "StartSends", "StartPreflight",
		"AgyBusy", "Idle", "RecordDelivery", "CancelAPIErrorNudge", "StopPreview", "Reconcile", "MarkRunExited", "TranscriptRoots", "RestoreAgyEcho", "CodexHistory", "StopAPIBots",
	} {
		needs = append(needs, "lcRun.peers."+name)
		f := reflect.ValueOf(e.c.lcRun.peers).Elem().FieldByName(name).Type()
		if f.NumIn() == 0 && f.NumOut() == 1 {
			needs = append(needs, "lcRun.peers."+name+"()")
		}
	}
	if err := e.c.apiBotStartGate(); err != nil {
		t.Fatalf("with everything wired the gate is open, got %v", err)
	}
	for _, state := range []string{"running", "exited"} {
		apibotExec(t, e.c, "UPDATE runs SET state='"+state+"'")
		before := e.rows()
		for _, dep := range needs {
			restore, what := e.w73Absent(dep)
			err := e.c.apiBotStartGate()
			var lc *ports.LcError
			if !errors.As(err, &lc) || lc.Kind != ports.LcUnavailable || lc.Body["reason"] != "not_wired" || lc.Body["what"] != what {
				t.Errorf("the gate without %s must name %s, got %v", dep, what, err)
			}
			for _, route := range []string{"start", "restart"} {
				forwarded := len(e.upstream())
				w := e.send(http.MethodPost, "/api/bots/w72-b/"+route+"?resume=fresh", "")
				if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "not_handled_in_go") || !slices.Equal(e.upstream()[forwarded:], []string{"POST /api/bots/w72-b/" + route}) {
					t.Errorf("%s of a bot whose run is %s without %s must reach no Go handler, got %d %s", route, state, dep, w.Code, w.Body)
				}
			}
			restore()
			if after := e.rows(); after != before {
				t.Fatalf("without %s the rows changed:\n%s\nwas\n%s", dep, after, before)
			}
			if calls := e.herdr.CallsSnapshot(); len(calls) != 0 {
				t.Fatalf("without %s herdr was called: %+v", dep, calls)
			}
		}
	}
	if err := e.c.apiBotStartGate(); err != nil || len(slices.Compact(slices.Sorted(slices.Values(needs)))) != len(needs) {
		t.Fatalf("every dependency is put back and dropped once: %v", err)
	}
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane-ws-1", PaneID: "pane-ws-1", Status: "idle"})
	forwarded, runs := len(e.upstream()), e.count("SELECT COUNT(*) FROM runs WHERE bot_id='w72-b'")
	w := e.send(http.MethodPost, "/api/bots/w72-b/start?resume=fresh", "")
	opened := slices.ContainsFunc(e.herdr.CallsSnapshot(), func(c portstest.RecordedHerdrCall) bool { return c.Method == "agent.start" })
	if w.Code != http.StatusOK || len(e.upstream()) != forwarded || !opened {
		t.Fatalf("with everything wired Go starts the agent itself: %d %s, herdr %+v", w.Code, w.Body, e.herdr.CallsSnapshot())
	}
	if e.count("SELECT COUNT(*) FROM runs WHERE bot_id='w72-b'") != runs+1 || e.count("SELECT COUNT(*) FROM runs WHERE id=? AND state='running'", e.json(w)["run_id"]) != 1 {
		t.Fatalf("the started run is stored once:\n%s", e.rows())
	}
}
