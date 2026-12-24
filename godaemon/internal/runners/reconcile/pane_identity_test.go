package reconcile

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func identityRun(pane string) db.Run {
	return db.Run{ID: "run-1", State: "running", PaneID: &pane}
}

func identityAgent(pane string) ports.HerdrAgentInfo {
	term := "term-theirs"
	kind := "id"
	return ports.HerdrAgentInfo{Name: "someone-else", Kind: "claude", PaneID: pane, TerminalID: &term,
		AgentSession: &ports.HerdrAgentSession{Kind: &kind, Value: "sess-theirs"}}
}

func TestMatchesRunRequiresPositiveOwnership(t *testing.T) {
	t.Parallel()
	pane := "pane-1"

	t.Run("pane only proof is not ownership", func(t *testing.T) {
		t.Parallel()
		if matchesRun(identityRun(pane), identityAgent(pane), false) {
			t.Fatal("an agent in the recorded pane alone must not match a run with no session, terminal or name")
		}
	})

	t.Run("recorded name proves ownership without a session", func(t *testing.T) {
		t.Parallel()
		run := identityRun(pane)
		name := "someone-else"
		run.AgentName = &name
		agent := identityAgent(pane)
		agent.AgentSession = nil
		agent.TerminalID = nil
		if !matchesRun(run, agent, false) {
			t.Fatal("an agent with the recorded name must match")
		}
	})

	t.Run("different recorded name is foreign even with a session", func(t *testing.T) {
		t.Parallel()
		run := identityRun(pane)
		name := "mine"
		run.AgentName = &name
		if matchesRun(run, identityAgent(pane), false) {
			t.Fatal("an agent with a different name must not match")
		}
	})

	t.Run("herdr restart changed the terminal id but the name stayed", func(t *testing.T) {
		t.Parallel()
		run := identityRun(pane)
		name, termOld := "someone-else", "term-old"
		run.AgentName, run.TerminalID = &name, &termOld
		agent := identityAgent(pane)
		agent.AgentSession = nil
		if !matchesRun(run, agent, false) {
			t.Fatal("a top-level run must still match its named agent after a herdr restart")
		}
		if matchesRun(run, agent, true) {
			t.Fatal("a child run must defer on name alone after a herdr restart")
		}
	})

	t.Run("recorded session proves ownership in another pane", func(t *testing.T) {
		t.Parallel()
		run := identityRun(pane)
		sess := "sess-theirs"
		run.NativeSessionID = &sess
		if !matchesRun(run, identityAgent("pane-2"), false) {
			t.Fatal("an agent with the recorded session must match whereever its pane moved")
		}
	})
}

func TestHerdrRestartRebindsTopLevelRunAndStoresTheNewTerminalID(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	run := pe.insertRun(bot, "running", &root, name)
	pe.exec("UPDATE runs SET terminal_id='term-old' WHERE id=?", run)
	a := agent(name, root, "idle")
	a.TerminalID = strPtrFixture("term-new")
	pe.herdr.setAgents(a)
	pe.mustReconcile()
	got := pe.runOf(bot)
	if got.ID != run || got.State != "running" || opt(got.TerminalID) != "term-new" || opt(got.PaneID) != root.id {
		t.Fatalf("the run must rebind to its named agent and store the new terminal id: %+v", got)
	}
}

func strPtrFixture(v string) *string { return &v }

func TestAdoptionStoresTerminalIDAndRelaunchedCLIInSamePaneStaysKept(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	old := pe.insertRun(bot, "exited", &root, name)
	pe.exec("UPDATE runs SET native_session_id='sess-old' WHERE id=?", old)
	term := "term-1"
	a := withSession(withTerminal(agent(name, root, "idle"), term), "sess-old")
	pe.herdr.setAgents(a)
	pe.mustReconcile()
	adopted := pe.runOf(bot)
	if adopted.ID == old || opt(adopted.TerminalID) != term || opt(adopted.NativeSessionID) != "sess-old" || opt(adopted.AgentName) != name {
		t.Fatalf("adoption must store terminal, session and name: %+v", adopted)
	}
	relaunched := withSession(withTerminal(agent(name, root, "idle"), term), "sess-new")
	pe.herdr.setAgents(relaunched)
	pe.mustReconcile()
	kept := pe.runOf(bot)
	if kept.ID != adopted.ID || kept.State != "running" {
		t.Fatalf("the relaunched CLI in the same pane must stay kept: %+v", kept)
	}
}

func TestOldAdoptedRowBootstrapsTerminalFromNewestTerminalRun(t *testing.T) {
	for _, c := range []struct {
		name      string
		agentTerm string
		ours      string
		theirs    string
		wantTerm  string
	}{
		{"matching earlier terminal", "term-1", "", "", "term-1"},
		{"no matching earlier terminal", "term-other", "", "", "<nil>"},
		{"matching earlier terminal but another session", "term-1", "s-ours", "s-theirs", "<nil>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pe := newPassEnv(t)
			_, root := pe.herdr.workspace()
			bot := pe.bot("alfa", "claude", "p-local")
			earlier := pe.insertRun(bot, "exited", &root, "old-name")
			pe.exec("UPDATE runs SET terminal_id='term-1' WHERE id=?", earlier)
			active := pe.insertRun(bot, "running", &root, "stale-name")
			pe.exec("UPDATE runs SET adopted=1 WHERE id=?", active)
			info := withTerminal(agent("other-name", root, "idle"), c.agentTerm)
			if c.ours != "" {
				pe.exec("UPDATE runs SET native_session_id=? WHERE id=?", c.ours, active)
				info = withSession(info, c.theirs)
			}
			pe.herdr.setAgents(info)
			pe.mustReconcile()
			got := pe.runOf(bot)
			if got.ID != active || got.State != "running" || opt(got.TerminalID) != c.wantTerm {
				t.Fatalf("terminal=%q want %q run=%+v", opt(got.TerminalID), c.wantTerm, got)
			}
			if kept := opt(got.AgentName) != "stale-name"; kept != (c.wantTerm == "term-1") {
				t.Fatalf("reconnected=%v name=%q", kept, opt(got.AgentName))
			}
		})
	}
}

func TestNameOnlyMatchDoesNotOverwriteTerminalWhenOurSessionExists(t *testing.T) {
	pe := newPassEnv(t)
	_, root := pe.herdr.workspace()
	bot := pe.bot("alfa", "claude", "p-local")
	name := agentName("local", bot)
	run := pe.insertRun(bot, "running", &root, name)
	pe.exec("UPDATE runs SET terminal_id='term-old', native_session_id='sess-ours' WHERE id=?", run)
	a := withTerminal(agent(name, root, "idle"), "term-new")
	pe.herdr.setAgents(a)
	pe.mustReconcile()
	got := pe.runOf(bot)
	if got.ID != run || got.State != "running" || opt(got.TerminalID) != "term-old" {
		t.Fatalf("a name-only match must not turn the new terminal into strong evidence: %+v", got)
	}
	later := withSession(withTerminal(agent(name, root, "idle"), "term-new"), "sess-other")
	if matchesRun(*got, later, false) {
		t.Fatal("a later different session must read as foreign, not as the same agent")
	}
}
