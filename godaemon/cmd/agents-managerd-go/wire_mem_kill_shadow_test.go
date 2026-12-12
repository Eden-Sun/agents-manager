package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestShadowModeMemKillSendsNoSignal(t *testing.T) {
	c := shadowCore(t, nil)
	if c.rt.Mode != ports.ModeReplay {
		t.Fatalf("shadow core must run in replay mode, got %s", c.rt.Mode)
	}
	if c.misc.mem.Exec.PortMode() != ports.ModeReplay {
		t.Fatalf("the shadow kill's host exec port must be replay, got %s", c.misc.mem.Exec.PortMode())
	}
	before := c.deny.CallsFor("host exec")
	res, denied, err := c.misc.mem.Kill(context.Background(), hosts.LocalHost, 4242, "TERM")
	if err == nil || res != nil || denied != nil {
		t.Fatalf("a shadow kill must be refused: res=%+v denied=%+v err=%v", res, denied, err)
	}
	if got := c.deny.CallsFor("host exec") - before; got != 0 {
		t.Fatalf("a shadow kill must not reach host exec, reached it %d times", got)
	}
}
