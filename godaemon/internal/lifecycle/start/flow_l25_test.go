package start

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l25SupersededAtRun struct {
	Hosts
	called bool
}

func (h *l25SupersededAtRun) RunIfCurrent(context.Context, ports.HostFence, func(context.Context) error) (bool, error) {
	h.called = true
	return false, nil
}

func TestL25SupersededBetweenCurrentCheckAndRun(t *testing.T) {
	e := newEnv(t, "")
	bot, _ := e.botWithRun("l25race", "claude", "idle")
	h := &l25SupersededAtRun{Hosts: e.svc.d.Hosts}
	e.svc.d.Hosts = h
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, &ports.HostFence{HostID: "local", Generation: 1})
	if !h.called || lcBody(err)["reason"] != "host_superseded" {
		t.Fatalf("called = %v, err = %v", h.called, err)
	}
	if slices.Contains(e.sw.herdr.methods(), "agent.start") || e.activeRun(bot.ID) != nil {
		t.Fatalf("agent started or run left active: %v", e.sw.herdr.methods())
	}
}
