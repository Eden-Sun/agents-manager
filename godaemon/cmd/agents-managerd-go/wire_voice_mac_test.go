//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	if got := state(bot, "m4p", false); got["ready"] != false || got["reason"] != voicecall.RefuseMacOffline {
		t.Errorf("a bot on a Mac that is not connected: %v", got)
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

func leftTunnel(t *testing.T, sock string) *exec.Cmd {
	t.Helper()
	cmd := &exec.Cmd{Path: "/bin/sh", Args: []string{"ssh", "-c", "read x", "x", "-N", "-L", sock + ":/r/a.sock", "u@h"}}
	hold, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = hold.Close(); _ = cmd.Process.Kill(); <-exited })
	waitCond(t, 5*time.Second, "the stand-in tunnel shows its arguments", func() bool {
		raw, _ := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cmdline")
		return isCallTunnel(strings.Split(string(raw), "\x00"), []string{sock})
	})
	return cmd
}

func TestOnlyTheRecordedTunnelOfACallIsEnded(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "call-aa.sock")
	cmd := leftTunnel(t, sock)
	pid := cmd.Process.Pid
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mark := (&macTunnel{path: sock, master: fakeMaster(pid)}).Mark()
	if part := strings.SplitN(mark, ":", 3); len(part) != 3 || part[0] != strconv.Itoa(pid) || part[1] == "" || part[2] != sock {
		t.Fatalf("mark %q", mark)
	}
	running := func() bool { return procStart(pid) != "" && isCallTunnelPid(pid, sock) }
	for name, wrong := range map[string]string{
		"another start time": strconv.Itoa(pid) + ":1:" + sock,
		"no start time":      strconv.Itoa(pid) + "::" + sock,
		"another socket":     strconv.Itoa(pid) + ":" + procStart(pid) + ":" + filepath.Join(dir, "call-bb.sock"),
		"this process":       strconv.Itoa(os.Getpid()) + ":" + procStart(os.Getpid()) + ":" + sock,
		"not a mark":         "x",
	} {
		endCallTunnel(wrong)
		time.Sleep(50 * time.Millisecond)
		if !running() {
			t.Fatalf("%s ended the process", name)
		}
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Error("the socket was removed for a mark that did not match")
	}
	endCallTunnel(mark)
	waitCond(t, 5*time.Second, "the recorded tunnel is gone", func() bool { return !running() })
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Error("the socket of the ended tunnel is still there")
	}
}

func isCallTunnelPid(pid int, sock string) bool {
	raw, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return isCallTunnel(strings.Split(string(raw), "\x00"), []string{sock})
}

type fakeMaster int

func (m fakeMaster) Pid() int              { return int(m) }
func (m fakeMaster) Done() <-chan struct{} { return nil }
func (m fakeMaster) Kill()                 {}

func TestAWorkspaceIsOnlyTheHelpersWhenItCarriesItsLabel(t *testing.T) {
	list := []ports.HerdrWorkspaceInfo{{ID: "w1", Label: callMacLabel}, {ID: "w2", Label: "someone's work"}, {ID: "w3"}}
	for id, want := range map[string][2]bool{"w1": {true, true}, "w2": {false, true}, "w3": {false, true}, "w9": {false, false}} {
		if ours, open := callWorkspace(list, id); ours != want[0] || open != want[1] {
			t.Errorf("%s: ours %v open %v", id, ours, open)
		}
	}
}

func TestACallIsRefusedWhenTheBotsHostCannotBeRead(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	audio := callAudioByHost{host: e.c.callHost}
	if host, err := e.c.callHost.hostOf(context.Background(), "nobody"); err == nil {
		t.Fatalf("a missing bot is taken to be on %q", host)
	}
	dev, err := audio.Open(context.Background(), voicecall.Owner{BotID: "nobody", RunID: "r"}, 1)
	var no *voicecall.Refusal
	if dev != nil || !errors.As(err, &no) || no.Reason != voicecall.EndRefused {
		t.Errorf("the call was not refused: %v %v", dev, err)
	}
	if !audio.Ready("nobody") {
		t.Error("the call is turned away as missing audio instead of being refused with its reason")
	}
}

type fakeTunnelSSH struct {
	ports.SSHPort
	t    *testing.T
	cmds []*exec.Cmd
}

func (f *fakeTunnelSSH) StartMaster(_ context.Context, _ string, args []string) (ports.SSHMaster, error) {
	var sock string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-L" {
			sock, _, _ = strings.Cut(args[i+1], ":")
			break
		}
	}
	if sock == "" {
		return nil, errors.New("missing -L")
	}
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		return nil, err
	}
	cmd := leftTunnel(f.t, sock)
	f.cmds = append(f.cmds, cmd)
	return fakeMaster(cmd.Process.Pid), nil
}

func TestOpenCallTunnelSweepsOnceAndKeepsLiveTunnels(t *testing.T) {
	dir, err := os.MkdirTemp("", "ct-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleSock := filepath.Join(dir, "call-stale.sock")
	if err := os.WriteFile(staleSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	staleProc := leftTunnel(t, staleSock)

	ssh := &fakeTunnelSSH{t: t}
	var once sync.Once
	cfg := hosts.HostCfg{SSH: "u@h"}

	t1, err := openCallTunnel(context.Background(), ssh, cfg, dir, "mac-a", "/r/a.sock", &once)
	if err != nil {
		t.Fatalf("first tunnel failed: %v", err)
	}
	sock1 := t1.(*macTunnel).path
	if _, err := os.Lstat(staleSock); !os.IsNotExist(err) {
		t.Fatalf("stale socket was not swept on first open: %v", err)
	}
	waitCond(t, 5*time.Second, "stale tunnel exited", func() bool {
		_, err := os.Stat("/proc/" + strconv.Itoa(staleProc.Process.Pid))
		return err != nil
	})
	if _, err := os.Lstat(sock1); err != nil {
		t.Fatalf("first tunnel socket missing: %v", err)
	}

	t2, err := openCallTunnel(context.Background(), ssh, cfg, dir, "mac-b", "/r/b.sock", &once)
	if err != nil {
		t.Fatalf("second tunnel failed: %v", err)
	}
	sock2 := t2.(*macTunnel).path
	if _, err := os.Lstat(sock1); err != nil {
		t.Fatalf("second open removed first tunnel socket: %v", err)
	}
	if _, err := os.Lstat(sock2); err != nil {
		t.Fatalf("second tunnel socket missing: %v", err)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(ssh.cmds[0].Process.Pid)); err != nil {
		t.Fatalf("second open killed first live tunnel: %v", err)
	}

	once.Do(func() { sweepCallTunnels(dir) })
	if _, err := os.Lstat(sock1); err != nil {
		t.Fatalf("late startup sweep removed first socket: %v", err)
	}
	if _, err := os.Lstat(sock2); err != nil {
		t.Fatalf("late startup sweep removed second socket: %v", err)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(ssh.cmds[0].Process.Pid)); err != nil {
		t.Fatalf("late startup sweep killed first tunnel: %v", err)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(ssh.cmds[1].Process.Pid)); err != nil {
		t.Fatalf("late startup sweep killed second tunnel: %v", err)
	}
}
