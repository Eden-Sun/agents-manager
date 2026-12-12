package main

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func l9Str(s string) *string { return &s }

func l9World(t *testing.T) *l12World {
	t.Helper()
	w := l12Core(t, `
INSERT INTO bots (id, project_id, name, kind, inject_hooks, hook_token, created_at) VALUES ('b2','p','other','claude',1,'h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c2','b2','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, started_at) VALUES ('r2','b2','running','idle','%2','other','default','2026-12-12T00:00:00.000Z');`)
	w.pane.SetPane(ports.HerdrPaneInfo{ID: "%2"})
	return w
}

func l9Runs(t *testing.T, w *l12World) []string {
	t.Helper()
	return l12Rows(t, w.core, "SELECT id||' '||state||CASE WHEN ended_at IS NULL THEN '' ELSE ' ended' END FROM runs ORDER BY id")
}

func l9Sweep(w *l12World) { w.lcRun.peers.SweepDeadPanes(context.Background()) }

func TestTheSweepEndsOnlyTheRunWhosePaneHerdrSaysIsGone(t *testing.T) {
	w := l9World(t)
	l12Exec(t, w.core, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','c','r','web','in_flight','ok','2026-12-12T00:00:01.000Z')")
	l9Sweep(w)
	l12Want(t, "runs", l9Runs(t, w), "r exited ended", "r2 running")
	l12Want(t, "turn", l12Rows(t, w.core, "SELECT status FROM turns WHERE id='t'"), "failed")
}

func TestTheSweepEndsARunWhosePaneNumberNowBelongsToAnotherSession(t *testing.T) {
	ours, theirs := &ports.HerdrAgentSession{Value: "ours"}, &ports.HerdrAgentSession{Value: "theirs"}
	for name, tc := range map[string]struct {
		agents []ports.HerdrAgentInfo
		want   string
	}{
		"another named agent":            {[]ports.HerdrAgentInfo{{Name: "%1", PaneID: "%1", AgentSession: theirs}}, "r exited ended"},
		"the same session":               {[]ports.HerdrAgentInfo{{Name: "%1", PaneID: "%1", AgentSession: ours}}, "r running"},
		"an agent without a session":     {[]ports.HerdrAgentInfo{{Name: "%1", PaneID: "%1"}}, "r running"},
		"our session moved to elsewhere": {[]ports.HerdrAgentInfo{{Name: "%1", PaneID: "%1", AgentSession: theirs}, {Name: "moved", PaneID: "%9", AgentSession: ours}}, "r running"},
	} {
		t.Run(name, func(t *testing.T) {
			w := l9World(t)
			l12Exec(t, w.core, "UPDATE runs SET native_session_id='ours' WHERE id='r'")
			w.pane.SetPane(ports.HerdrPaneInfo{ID: "%1"})
			for _, a := range tc.agents {
				w.pane.SetAgent(a)
			}
			l9Sweep(w)
			l12Want(t, "runs", l9Runs(t, w), tc.want, "r2 running")
		})
	}
}

func TestASubAgentSessionOnTheRunsOwnTerminalIsNotAnotherAgent(t *testing.T) {
	w := l9World(t)
	l12Exec(t, w.core, "UPDATE runs SET native_session_id='ours', terminal_id='term', agent_name='%1' WHERE id='r'")
	w.pane.SetPane(ports.HerdrPaneInfo{ID: "%1"})
	w.pane.SetAgent(ports.HerdrAgentInfo{Name: "%1", PaneID: "%1", TerminalID: l9Str("term"), AgentSession: &ports.HerdrAgentSession{Value: "child"}})
	l9Sweep(w)
	l12Want(t, "runs", l9Runs(t, w), "r running", "r2 running")
}

func TestTheSweepTouchesNothingItCannotBeSureOf(t *testing.T) {
	for name, doubt := range map[string]func(t *testing.T, w *l12World){
		"the pane query fails": func(_ *testing.T, w *l12World) {
			w.pane.EnqueueErr("pane.get", errors.New("herdr timed out"), errors.New("herdr timed out"))
		},
		"the host is not connected": func(_ *testing.T, w *l12World) {
			w.hosts.SetConnected(w.fence, hostwire.DefaultSession, false)
		},
		"a maintenance window is open": func(t *testing.T, w *l12World) {
			if _, err := w.maint.svc.OpenAs(context.Background(), 10, "tester", "upgrade"); err != nil {
				t.Fatal(err)
			}
		},
		"the maintenance window cannot be read": func(t *testing.T, w *l12World) {
			l12DDL(t, w.core, "ALTER TABLE herdr_maintenance RENAME TO l9_hidden")
		},
		"the maintenance service is missing": func(_ *testing.T, w *l12World) { w.maint.svc = nil },
		"the project was handed off": func(t *testing.T, w *l12World) {
			l12Exec(t, w.core, "UPDATE projects SET handed_off_to='elsewhere' WHERE id='p'")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := l9World(t)
			doubt(t, w)
			l9Sweep(w)
			l12Want(t, "runs", l9Runs(t, w), "r running", "r2 running")
		})
	}
}

func TestX2DeadPaneSweepDoesNotActOnUndecodableRunList(t *testing.T) {
	w := l9World(t)
	l12Exec(t, w.core, "UPDATE runs SET pane_id=CAST(X'FF' AS TEXT) WHERE id='r2'")
	l9Sweep(w)
	l12Want(t, "runs", l9Runs(t, w), "r running", "r2 running")

	l12Exec(t, w.core, "UPDATE runs SET pane_id='%2' WHERE id='r2'")
	l9Sweep(w)
	l12Want(t, "runs", l9Runs(t, w), "r exited ended", "r2 running")
}
