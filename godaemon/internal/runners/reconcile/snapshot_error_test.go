package reconcile

import (
	"errors"
	"slices"
	"testing"
)

func TestHostReconcileClearsNothingWhenTheSessionSnapshotFails(t *testing.T) {
	pe := newPassEnv(t)
	bot := pe.bot("snapfail", "claude", "p-local")
	_, pane := pe.herdr.workspace()
	pe.insertRun(bot, "running", &pane, "claude")
	pe.exec("UPDATE projects SET workspace_id='w-gone' WHERE id='p-local'")

	pe.herdr.fail("session.snapshot", errors.New("herdr unreachable"))
	err := pe.reconcile()
	if err == nil {
		t.Fatal("a failed session snapshot must fail the reconcile pass")
	}
	if got := pe.strings("SELECT COALESCE(workspace_id,'<null>') FROM projects WHERE id='p-local'"); len(got) != 1 || got[0] != "w-gone" {
		t.Fatalf("the project workspace mapping was touched despite the failed snapshot: %v", got)
	}
	if run := pe.runOf(bot); run == nil || run.State != "running" || run.PaneID == nil || *run.PaneID != pane.id {
		t.Fatalf("the run was touched despite the failed snapshot: %+v", run)
	}
	if slices.Contains(pe.herdr.calls, "agent.list") {
		t.Fatalf("the pass continued past the failed snapshot: calls=%v", pe.herdr.calls)
	}

	if err := pe.reconcile(); err != nil {
		t.Fatalf("the next pass with a working snapshot must succeed: %v", err)
	}
}
