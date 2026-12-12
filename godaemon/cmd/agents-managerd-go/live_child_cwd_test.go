//go:build unix

package main

import (
	"context"
	"database/sql"
	"net/url"
	"testing"
)

func TestLiveAdoptedChildKeepsItsWorkingDirectory(t *testing.T) {
	agent := func(name, pane, tab, cwd, session string) map[string]any {
		return map[string]any{"name": name, "agent": "claude", "agent_status": "idle", "workspace_id": "w1", "tab_id": tab, "pane_id": pane, "terminal_id": "term-" + pane, "cwd": cwd,
			"agent_session": map[string]any{"agent": "claude", "kind": "id", "value": session}}
	}
	fake := &liveL2Herdr{agents: []map[string]any{
		agent("alpha-lead", "w1:p1", "w1:t1", "/fake/project", "s1"),
		agent("alpha-lead-kid", "w1:p2", "w1:t2", "/fake/project/worktree", "s2"),
	}}
	c, h := liveL2Core(t, fake)
	if code, body := liveL2Form(t, h, "/relay/spawn/claim", url.Values{"pane_id": {"w1:p2"}, "parent_run_id": {"r1"}}); code != 200 {
		t.Fatalf("claim: %d %s", code, body)
	}
	if err := liveL2Step(t, c, "reconcile local host").run(context.Background()); err != nil {
		t.Fatal(err)
	}
	var cwd sql.NullString
	if err := c.conn.QueryRow("SELECT cwd FROM bots WHERE parent_bot_id='b1' AND managed_by='child'").Scan(&cwd); err != nil {
		t.Fatalf("child was not adopted after %d herdr calls: %v", fake.count(), err)
	}
	if cwd.String != "/fake/project/worktree" {
		t.Errorf("adopted child cwd = %q", cwd.String)
	}
}
