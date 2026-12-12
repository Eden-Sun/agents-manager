package start

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestL25SupersededAfterPaneOpenedClosesItAndDoesNotStartTheAgent(t *testing.T) {
	e := newEnv(t, "")
	bot, _ := e.botWithRun("l25", "claude", "idle")
	e.rw.hostGen = 1
	e.sw.beforeInsert = func() { e.rw.hostGen = 2 }
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, &ports.HostFence{HostID: "local", Generation: 1})
	if lcBody(err)["reason"] != "host_superseded" {
		t.Fatal(err)
	}
	methods := e.sw.herdr.methods()
	if !slices.Contains(methods, "workspace.create") && !slices.Contains(methods, "tab.create") {
		t.Fatalf("a pane must have been opened before the supersede: %v", methods)
	}
	if !slices.Contains(methods, "pane.close") {
		t.Fatalf("the just-opened pane must be closed on supersede: %v", methods)
	}
	if slices.Contains(methods, "agent.start") {
		t.Fatalf("the agent must not start under a superseded fence: %v", methods)
	}
	if e.activeRun(bot.ID) != nil {
		t.Fatal("no run may be left active after a superseded start")
	}
}
