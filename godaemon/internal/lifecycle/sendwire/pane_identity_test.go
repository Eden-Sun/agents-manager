package sendwire

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) setRunIdentity(t *testing.T, nativeSession, agentName *string) {
	t.Helper()
	if err := e.store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, "UPDATE runs SET native_session_id=?, agent_name=? WHERE id='r'", nativeSession, agentName)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func strPtr(v string) *string { return &v }

func (e *env) setRunTerminal(t *testing.T, terminal *string) {
	t.Helper()
	if err := e.store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, "UPDATE runs SET terminal_id=? WHERE id='r'", terminal)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionTargetRefusesPaneWhoseAgentCannotBeProvenOurs(t *testing.T) {
	t.Parallel()
	idKind := "id"

	t.Run("agent with a session in a pane whose run recorded none", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "")
		e.setRunIdentity(t, nil, nil)
		e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", AgentSession: &ports.HerdrAgentSession{Kind: &idKind, Value: "someone-else"}})
		client, err := e.w.clientForRun(testCtx, e.run(t))
		if err != nil {
			t.Fatal(err)
		}
		if !client.targetStale(testCtx, e.run(t)) {
			t.Fatal("an agent that cannot be proven ours must read as a stale target")
		}
		if _, err := client.executionTarget(testCtx, e.run(t)); err == nil || !strings.Contains(err.Error(), "pane_reused") {
			t.Fatalf("executionTarget must refuse with pane_reused, got %v", err)
		}
	})

	t.Run("agent whose name differs from the recorded name", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "")
		e.setRunIdentity(t, nil, strPtr("mine"))
		e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", AgentSession: &ports.HerdrAgentSession{Kind: &idKind, Value: "someone-else"}})
		client, err := e.w.clientForRun(testCtx, e.run(t))
		if err != nil {
			t.Fatal(err)
		}
		if !client.targetStale(testCtx, e.run(t)) {
			t.Fatal("an agent with a different recorded name must read as a stale target")
		}
	})

	t.Run("agent proven ours by recorded name without a session", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "")
		e.setRunIdentity(t, nil, strPtr("pane"))
		e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane"})
		client, err := e.w.clientForRun(testCtx, e.run(t))
		if err != nil {
			t.Fatal(err)
		}
		if client.targetStale(testCtx, e.run(t)) {
			t.Fatal("an agent matching the recorded name must not read as stale")
		}
		if got, err := client.executionTarget(testCtx, e.run(t)); err != nil || got != "pane" {
			t.Fatalf("executionTarget = %q, %v; want pane, nil", got, err)
		}
	})

	t.Run("agent still ours after a herdr restart changed the terminal id", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "")
		e.setRunIdentity(t, nil, strPtr("pane"))
		e.setRunTerminal(t, strPtr("term-old"))
		e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", TerminalID: strPtr("term-new")})
		client, err := e.w.clientForRun(testCtx, e.run(t))
		if err != nil {
			t.Fatal(err)
		}
		if client.targetStale(testCtx, e.run(t)) {
			t.Fatal("our named agent in our pane must not read as stale after a herdr restart")
		}
	})

	t.Run("rotated session with matching terminal but no matching name stays refused", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "")
		e.setRunIdentity(t, strPtr("sess-old"), strPtr("mine"))
		e.setRunTerminal(t, strPtr("term-1"))
		e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", TerminalID: strPtr("term-1"), AgentSession: &ports.HerdrAgentSession{Kind: &idKind, Value: "sess-new"}})
		client, err := e.w.clientForRun(testCtx, e.run(t))
		if err != nil {
			t.Fatal(err)
		}
		if !client.targetStale(testCtx, e.run(t)) {
			t.Fatal("a changed session without a matching name must read as a stale target, as before")
		}
	})

	t.Run("agent proven ours by recorded session", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "")
		e.setRunIdentity(t, strPtr("sess"), nil)
		e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", AgentSession: &ports.HerdrAgentSession{Kind: &idKind, Value: "sess"}})
		client, err := e.w.clientForRun(testCtx, e.run(t))
		if err != nil {
			t.Fatal(err)
		}
		if client.targetStale(testCtx, e.run(t)) {
			t.Fatal("an agent with the recorded session must not read as stale")
		}
	})
}
