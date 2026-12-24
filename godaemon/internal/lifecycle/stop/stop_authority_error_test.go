package stop

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type unreadableAuthority struct{ fakeHosts }

func (unreadableAuthority) RunIfCurrent(context.Context, ports.HostFence, func(context.Context) error) (bool, error) {
	return false, errors.New("authority unreadable")
}

func TestAStopWhoseAuthorityCheckFailsPutsTheRunBackToRunning(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	fence := ports.HostFence{HostID: "local", Generation: 1}
	e.s.d.Hosts = unreadableAuthority{fakeHosts{e.hosts}}
	e.locked(func(g ports.BotLockGuard) {
		if _, err := e.s.StopForRestartLocked(bg, g, &fence); err == nil {
			t.Fatal("the stop went through without an authority answer")
		}
	})
	if e.h.count("agent.send_keys:ctrl+c") != 0 || e.state() != "running" || e.status(turn) != "in_flight" {
		t.Fatal(e.h.calls, e.state(), e.status(turn))
	}
}
