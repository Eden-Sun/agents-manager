package stop

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAStopWhoseKeysCouldNotBeSentIsUnconfirmedAndStampsTheFailedTurn(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	e.exec("UPDATE runs SET herdr_session='default' WHERE id='r'")
	e.hosts.SetConnected(ports.HostFence{HostID: "local", Generation: 1}, "default", true)
	e.h.mu.Lock()
	e.h.keysErr = errors.New("rpc down")
	e.h.mu.Unlock()
	done, err := e.s.StopBot(bg, "b")
	if err == nil || done || e.state() == "stopped" {
		t.Fatalf("done=%v err=%v state=%s", done, err, e.state())
	}
	if e.status(turn) != "failed" {
		t.Fatalf("the interrupted turn stays failed, got %s", e.status(turn))
	}
	if got := e.str("SELECT COALESCE(stop_reason,'') FROM turns WHERE id=?", turn); got != "run stopped by user" {
		t.Fatalf("the failed turn must carry the stop marker, got %q", got)
	}
	e.w.mu.Lock()
	defer e.w.mu.Unlock()
	if len(e.w.previews) != 1 {
		t.Fatalf("the preview is cleaned up although the keys were lost, got %v", e.w.previews)
	}
}

func TestStopProceedsAfterHerdrRestartChangedTheTerminalID(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec("UPDATE runs SET terminal_id='term-old' WHERE id='r'")
	term := "term-new"
	e.h.mu.Lock()
	e.h.agents["p1"] = ports.HerdrAgentInfo{Name: "proj-alfa", PaneID: "p1", TerminalID: &term}
	e.h.mu.Unlock()
	done, err := e.s.StopBot(bg, "b")
	if err != nil || !done {
		t.Fatal(done, err)
	}
	if e.state() != "stopped" || e.h.count("pane.close") != 1 {
		t.Fatalf("state=%s calls=%v", e.state(), e.h.calls)
	}
}

func TestStopStillClosesThePaneWhenTheAgentHasAlreadyExited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.h.mu.Lock()
	delete(e.h.agents, "p1")
	if p := e.h.panes["p1"]; p != nil {
		p.Agent = nil
	}
	e.h.mu.Unlock()
	if a, err := e.h.AgentGet(bg, ports.HostFence{}, ports.SessionID(""), "p1"); err != nil || a != nil {
		t.Fatalf("an exited agent reads back as nil without an error, got %v %v", a, err)
	}
	done, err := e.s.StopBot(bg, "b")
	if err != nil || !done {
		t.Fatal(done, err)
	}
	if e.state() != "stopped" || e.h.count("pane.close") != 1 {
		t.Fatalf("state=%s calls=%v", e.state(), e.h.calls)
	}
}

func TestStopClosesThePaneWhenAgentGetFailsAfterTheExitWasConfirmed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.h.mu.Lock()
	e.h.agentGetErr = errors.New("rpc down")
	e.h.agentGetErrAt = 2
	e.h.mu.Unlock()
	done, err := e.s.StopBot(bg, "b")
	if err != nil || !done {
		t.Fatal(done, err)
	}
	if e.state() != "stopped" || e.h.count("pane.close") != 1 {
		t.Fatalf("state=%s calls=%v", e.state(), e.h.calls)
	}
}

func TestPaneGoneKeepsRunAfterHerdrRestartButRetiresOnSessionChange(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec("UPDATE runs SET terminal_id='term-old', native_session_id='sess-ours' WHERE id='r'")
	run := func() db.Run {
		var out *db.Run
		if err := e.store.Read(func(q db.CoreConn) (err error) {
			out, err = db.Fetch[db.Run](bg, q, "r")
			return err
		}); err != nil || out == nil {
			t.Fatal(err)
		}
		return *out
	}
	term := "term-new"
	e.h.mu.Lock()
	e.h.agents["p1"] = ports.HerdrAgentInfo{Name: "proj-alfa", PaneID: "p1", TerminalID: &term}
	e.h.mu.Unlock()
	if e.s.PaneGone(bg, run()) {
		t.Fatal("a changed terminal id with our name and session unreported must not retire the run")
	}
	sessKind := "id"
	e.h.mu.Lock()
	e.h.agents["p1"] = ports.HerdrAgentInfo{Name: "proj-alfa", PaneID: "p1", TerminalID: &term, AgentSession: &ports.HerdrAgentSession{Kind: &sessKind, Value: "sess-theirs"}}
	e.h.mu.Unlock()
	if !e.s.PaneGone(bg, run()) {
		t.Fatal("a different native session in the pane retires the run when ours is nowhere else")
	}
}
