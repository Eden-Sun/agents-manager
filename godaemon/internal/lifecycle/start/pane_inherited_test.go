package start

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func TestOnlyChildrenOlderThanTheShellAreInherited(t *testing.T) {
	for _, c := range []struct {
		name  string
		shell int64
		born  []int64
		want  bool
	}{
		{"older orphans", 100, []int64{10, 20}, true},
		{"a real child", 100, []int64{10, 101}, false},
		{"no children", 100, nil, false},
		{"unreadable child", 100, []int64{0}, false},
		{"unreadable shell", 0, []int64{10}, false},
	} {
		if got := onlyOlderChildren(c.shell, c.born); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestAPaneThatInheritedOlderProcessesIsReplacedBeforeTheCLIStarts(t *testing.T) {
	was := paneShellInherited
	paneShellInherited = func(context.Context, HerdrClient, string) bool { return true }
	t.Cleanup(func() { paneShellInherited = was })
	e := newEnv(t, "")
	bot := e.bot("alfa", "claude")
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "agent_pane_busy", Message: "busy"}
	e.sw.herdr.onCall = func(method string) {
		if method == "pane.close" {
			closed := e.sw.herdr.calls[len(e.sw.herdr.calls)-1].params["pane_id"]
			e.exec("UPDATE runs SET state='exited', ended_at=? WHERE pane_id=? AND state IN ('starting','running')", db.Now(), closed)
		}
	}
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err != nil {
		t.Fatal(err)
	}
	starts := e.sw.herdr.callsTo("agent.start")
	if len(starts) != 2 || starts[0]["pane_id"] == starts[1]["pane_id"] {
		t.Fatal(starts)
	}
	closed := false
	for _, c := range e.sw.herdr.callsTo("pane.close") {
		if c["pane_id"] == starts[1]["pane_id"] {
			t.Fatal("the new pane was closed", c)
		}
		closed = closed || c["pane_id"] == starts[0]["pane_id"]
	}
	if !closed {
		t.Fatal("the inherited pane stayed open", e.sw.herdr.methods())
	}
}
