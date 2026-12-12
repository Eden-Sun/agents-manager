package start

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l25SupersededAtRun struct {
	Hosts
	e      *env
	botID  ports.BotID
	oldRun string
	order  []string
}

func (h *l25SupersededAtRun) IsCurrent(ctx context.Context, f ports.HostFence) (bool, error) {
	if len(h.order) > 0 {
		h.order = append(h.order, "IsCurrent")
	}
	return h.Hosts.IsCurrent(ctx, f)
}

func (h *l25SupersededAtRun) RunIfCurrent(ctx context.Context, f ports.HostFence, fn func(context.Context) error) (bool, error) {
	h.order = append(h.order, "RunIfCurrent")
	run := h.e.activeRun(h.botID)
	if run == nil || run.ID == h.oldRun || run.State != "starting" || str(run.PaneID) == "" {
		h.e.t.Fatal("expected a new starting run with a pane before the generation change")
	}
	h.e.rw.hostGen++
	if current, err := h.Hosts.IsCurrent(ctx, f); err != nil || !current {
		return false, err
	}
	return h.Hosts.RunIfCurrent(ctx, f, fn)
}

func TestL25SupersededBetweenCurrentCheckAndRun(t *testing.T) {
	e := newEnv(t, "")
	bot, oldRun := e.botWithRun("l25race", "claude", "idle")
	e.rw.hostGen = 1
	h := &l25SupersededAtRun{Hosts: e.svc.d.Hosts, e: e, botID: bot.ID, oldRun: oldRun}
	e.svc.d.Hosts = h
	e.sw.herdr.onCall = func(method string) {
		if method == "workspace.create" || method == "tab.create" {
			h.order = []string{method}
		}
	}
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, &ports.HostFence{HostID: "local", Generation: 1})
	if len(h.order) != 3 || !slices.Equal(h.order[1:], []string{"IsCurrent", "RunIfCurrent"}) || lcBody(err)["reason"] != "host_superseded" {
		t.Fatalf("order = %v, err = %v", h.order, err)
	}
	if slices.Contains(e.sw.herdr.methods(), "agent.start") || e.activeRun(bot.ID) != nil {
		t.Fatalf("agent started or run left active: %v", e.sw.herdr.methods())
	}
}
