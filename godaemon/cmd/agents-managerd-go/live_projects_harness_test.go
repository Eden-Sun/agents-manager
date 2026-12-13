package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func liveProjectsCore(t *testing.T, seedConfig string) *core {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	opts.live = true
	opts.configDir = opts.dataDir
	root, err := filepath.EvalSymlinks(opts.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if seedConfig != "" {
		if err := os.WriteFile(filepath.Join(opts.dataDir, "config.toml"), []byte(seedConfig), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_DATA_DIR", root)
	t.Cleanup(func() {
		c.conn.Close()
		c.shadowDir.Close()
	})
	t.Cleanup(releaseRouteRuntimes)
	c.rt = newRuntimeSet(c)
	out := &modeTestSideEffects{}
	c.outbound.http = out
	c.outbound.ssh = out
	c.outbound.push = out
	c.outbound.stdio = out
	c.outbound.deployGit = out
	c.outbound.deployActions = out
	c.outbound.listen = func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
		return nil, errors.New("test listener")
	}
	c.outbound.interfaces = func() ([]netip.Addr, error) {
		return nil, nil
	}
	log := portstest.NewCallLog()
	c.rt.HostExec = modeTestHostExec{portstest.NewFakeHostExecPort(log)}
	c.rt.HerdrPort = modeTestHerdr{portstest.NewFakeHerdrPort(log)}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	return c
}
