//go:build linux

package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
)

func TestABotOnAMacCanBeCalledWithoutAnyLaunchChange(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	h := e.c.callHost
	h.macs.kernels = map[string]macKernel{"m4p": {mac: true}, "gpu": {}}
	bot := db.Bot{ID: "b", Kind: "claude", ManagedBy: "user", EnvJSON: `{"ALSA_CONFIG_PATH":"/x"}`}
	state := func(b db.Bot, host string, shared bool) map[string]any {
		return apiStateSources{e.c}.VoiceCall(context.Background(), b, host, shared)
	}
	if got := state(bot, "m4p", false); got["ready"] != true || got["reason"] != nil {
		t.Errorf("a bot on a Mac: %v", got)
	}
	if env := h.launchEnv(bot, "m4p"); env != nil {
		t.Errorf("a bot on a Mac is started with %v", env)
	}
	other, child, api := bot, bot, bot
	parent := "p"
	other.Kind, child.ParentBotID, api.EnvJSON = "codex", &parent, `{"ANTHROPIC_BASE_URL":"http://x"}`
	for name, got := range map[string]map[string]any{
		"another Linux host": state(bot, "gpu", false), "an unknown host": state(bot, "new", false), "a shared bot": state(bot, "m4p", true),
		"another kind": state(other, "m4p", false), "a child": state(child, "m4p", false), "an API bot": state(api, "m4p", false),
	} {
		if got != nil {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestTheCallTunnelIsItsOwnPrivateConnection(t *testing.T) {
	args := callTunnelArgs(hosts.HostCfg{SSH: "u@h", SSHPort: 2222, SSHOpts: []string{"-o", "ControlMaster=auto", "-o", "ControlPath=/x"}}, "/l.sock", "/r.sock")
	line := strings.Join(args, " ")
	for _, first := range [][2]string{{"ControlMaster=no", "ControlMaster=auto"}, {"ControlPath=none", "ControlPath=/x"}} {
		if a, b := slices.Index(args, first[0]), slices.Index(args, first[1]); a < 0 || b < a {
			t.Errorf("%s must come before %s: %s", first[0], first[1], line)
		}
	}
	if !strings.HasSuffix(line, "-L /l.sock:/r.sock u@h") || !strings.Contains(line, "StreamLocalBindMask=0177") || !strings.Contains(line, "ExitOnForwardFailure=yes") {
		t.Error(line)
	}
}

func TestTheMacSideOfACallOverRealSSH(t *testing.T) {
	lab := remotelab.Start(t)
	host := lab.HostCfg()
	opts := shadowOptions(t)
	opts.mode, opts.shadowRun = ports.ModeLive, true
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(hosts.ShortDir(c.instance, true)) })
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(func() { c.state.Stop(); c.state.Wait() })
	t.Cleanup(releaseRouteRuntimes)
	t.Setenv("HOME", t.TempDir())
	c.rt = newRuntimeSet(c)
	closeMaintenanceOnCleanup(t, c)
	keepLiveHTTPOffline(c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.dataRoot(), UIToken: auth.Fixed("t"), Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	herdr := newFakeRemoteHerdrState(lab, nil)
	ctx := context.Background()
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Hosts = append(cfg.Hosts, config.HostCfg{Name: host.Name, SSH: host.SSH, SSHPort: host.SSHPort, SSHOpts: host.SSHOpts, HerdrSession: host.HerdrSession, RemotePath: host.RemotePath})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m := c.callHost.macs
	if up, known := m.Known(host.Name); up || known {
		t.Error("known before it was applied")
	}
	if err := c.start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })
	waitCond(t, 20*time.Second, "the lab host is connected", func() bool { up, known := m.Known(host.Name); return up && known })

	m.learn(ctx)
	if m.isMac(host.Name) {
		t.Error("this machine is taken for a Mac")
	}
	if code, out, err := m.Exec(ctx, host.Name, "cat; exit 7", []byte("secret")); code != 7 || out != "secret" || err != nil {
		t.Errorf("%d %q %v", code, out, err)
	}
	if socket, ok := c.hosts.conns.mgr.RemoteSocket(host.Name); !ok || !filepath.IsAbs(socket) {
		t.Errorf("remote Herdr socket %q %v", socket, ok)
	}

	dir, err := os.MkdirTemp("", "call")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "a.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	accepted := make(chan int, 8)
	go func() {
		for n := 1; ; n++ {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- n
			go func() { _, _ = io.Copy(conn, conn); _ = conn.Close() }()
		}
	}()
	tunnel, err := m.Tunnel(ctx, host.Name, filepath.Join(dir, "a.sock"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tunnel.Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	local := tunnel.(*macTunnel).path
	if fi, err := os.Stat(local); err != nil || fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the local end is not private: %v %v", fi, err)
	}
	sent, got := bytes.Repeat([]byte("x"), 968), make([]byte, 968)
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(sent); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(sent, got) {
		t.Fatalf("not carried: %v", err)
	}
	tunnel.Close()
	tunnel.Close()
	if n := len(accepted); n != 1 {
		t.Errorf("the helper's one connection was used %d times", n)
	}
	if _, err := io.ReadFull(conn, got); err == nil {
		t.Error("the connection outlived its tunnel")
	}
	if _, err := os.Lstat(local); !os.IsNotExist(err) {
		t.Error("the local socket is still there")
	}
	if up, _ := m.Known(host.Name); !up {
		t.Error("the host's own connection was closed too")
	}

	ws, pane, err := m.OpenPane(ctx, host.Name)
	if err != nil {
		t.Fatal(err)
	}
	fence, session, err := m.session(ctx, host.Name)
	if err != nil {
		t.Fatal(err)
	}
	if !c.probeSessions().IsProbeWorkspace(ctx, fence.HostID, string(session), ws) {
		t.Error("the helper's workspace is shown to the user")
	}
	if err := m.Type(ctx, host.Name, pane, "exec helper"); err != nil {
		t.Error(err)
	}
	for range 2 {
		if err := m.ClosePane(ctx, host.Name, ws); err != nil {
			t.Error(err)
		}
	}
	herdr.mu.Lock()
	defer herdr.mu.Unlock()
	if _, open := herdr.workspaces[ws]; open {
		t.Error("the helper's workspace is still open")
	}
}

func TestOnlyALeftoverCallTunnelIsSwept(t *testing.T) {
	left := []string{"/run/x/call-aa.sock"}
	tunnel := callTunnelArgs(hosts.HostCfg{SSH: "u@h"}, "/run/x/call-aa.sock", "/r/a.sock")
	for name, c := range map[string]struct {
		args []string
		want bool
	}{
		"the leftover tunnel":       {append([]string{"/usr/bin/ssh"}, tunnel...), true},
		"another call's tunnel":     {append([]string{"ssh"}, callTunnelArgs(hosts.HostCfg{SSH: "u@h"}, "/run/x/call-bb.sock", "/r/a.sock")...), false},
		"the host's own connection": {[]string{"ssh", "-N", "-M", "-S", "/run/x/h.ctl", "-L", "/run/x/h.sock:/r/herdr.sock", "u@h"}, false},
		"a longer socket name":      {[]string{"ssh", "-L", "/run/x/call-aa.sock2:/r", "u@h"}, false},
		"not ssh":                   {append([]string{"cat"}, tunnel...), false},
		"the path as plain text":    {[]string{"ssh", "u@h", "/run/x/call-aa.sock:/r/a.sock"}, false},
		"nothing":                   {nil, false},
	} {
		if got := isCallTunnel(c.args, left); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "call-cc.sock")
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sweepCallTunnels(dir)
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Error("the leftover socket is still there")
	}
}
