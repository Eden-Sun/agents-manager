package main

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestMemstatLiveLocalWithoutHerdr(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	c.hosts.link.Local = func() bool { return false }
	exec := &execStub{res: ports.ExecResult{Stdout: "__AM_MACHINE__\nMemTotal: 512 kB\nMemAvailable: 256 kB\n__AM_PS__\n"}}
	svc := c.misc.mem
	svc.Exec = exec
	svc.Probe = &memproc.LivePaneProbe{Runtime: svc.Runtime, Exec: exec}
	got := svc.Sample(testCtx(t)).Hosts
	if len(got) != 1 || got[0].Host != "local" || got[0].Error != nil || got[0].Machine == nil || got[0].Machine.TotalBytes != 512*1024 {
		t.Fatalf("local sample: %+v, commands: %d", got, len(exec.scripts))
	}
}

func TestMemstatShadowLocalWithoutHerdr(t *testing.T) {
	c := shadowCore(t, nil)
	c.hosts.link.Local = func() bool { return false }
	c.misc.mem.Sample(testCtx(t))
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("shadow outbound calls: %d", n)
	}
}
