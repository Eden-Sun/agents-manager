package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrport"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type h23Routes struct {
	shadowHerdrRoutes
	client  *herdr.Client
	lookups int
}

func (r *h23Routes) SessionClient(host ports.HostID, session ports.SessionID) (*herdr.Client, bool) {
	if host != "gpu" || session != "am-gpu" {
		return nil, false
	}
	r.lookups++
	if r.lookups == 2 {
		r.c.hosts.auth.Reconnect(host)
	}
	return r.client, true
}

func TestH23ShellOpenRefusesAReplacedHostBeforeCreatingTheWorkspace(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	c.hosts.link.Remote = fixedConns{"gpu": {Connected: true}}
	dir := t.TempDir()
	routes := &h23Routes{shadowHerdrRoutes: shadowHerdrRoutes{c}, client: herdr.NewClient(filepath.Join(dir, "unused"))}
	c.outbound.herdrRoutes = routes
	c.rt.HerdrPort = &herdrport.Port{Authority: c.hosts.auth, Routes: routes}
	if err := wireHostShells(c); err != nil {
		t.Fatal(err)
	}
	old := gpuFence(t, c)
	_, err := c.hostSvc.shells.Open(context.Background(), "gpu", &dir)
	var pe *ports.PortError
	if routes.lookups != 2 || gpuFence(t, c).SameAuthority(old) || !errors.As(err, &pe) || pe.Kind != ports.PortConflict || len(c.hostSvc.shells.OwnPanes("gpu")) != 0 {
		t.Fatalf("lookups=%d err=%v", routes.lookups, err)
	}
}

func TestH23RepointingAHostForgetsItsShellAndLoginEvenWhenThePaneIDReturns(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	ctx := context.Background()
	w := &c.hostSvc
	sh := hostshell.Shell{Host: "gpu", PaneID: "shell-1", HerdrSession: "am-gpu", CreatedAt: "first"}
	w.shells.Register(sh)
	r, err := w.assist.Reserve("gpu", "sample")
	if err != nil {
		t.Fatal(err)
	}
	r.Register(sh.PaneID, sh.CreatedAt, "claude")
	if !w.assist.IsRegistered("gpu", sh.PaneID) || !w.shells.IsLive("gpu", sh.PaneID, sh.CreatedAt) {
		t.Fatal("missing initial registration")
	}
	c.hosts.conns.mgr.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "replacement", HerdrSession: "am-gpu"}})
	if len(w.shells.OwnPanes("gpu")) != 0 || w.assist.IsRegistered("gpu", sh.PaneID) {
		t.Fatal("old shell or login retained")
	}
	sh.CreatedAt = "second"
	w.shells.Register(sh)
	var lc *ports.LcError
	if _, err = w.assist.Status(ctx, "gpu", sh.PaneID); !errors.As(err, &lc) || lc.Kind != ports.LcNotFound || lc.Message != "login pane" {
		t.Fatal("unregistered shell read")
	}
	r, err = w.assist.Reserve("gpu", "sample")
	if err != nil {
		t.Fatal(err)
	}
	r.Register(sh.PaneID, "first", "claude")
	_, err = w.assist.Status(ctx, "gpu", sh.PaneID)
	lc = nil
	if !errors.As(err, &lc) || lc.Kind != ports.LcNotFound || lc.Message != "login pane" || w.assist.IsRegistered("gpu", sh.PaneID) {
		t.Fatalf("stale login reached shell read: %v", err)
	}
}

type h23Worker struct {
	*portstest.FakeHostExecPort
	home    string
	fence   ports.HostFence
	actions []string
}

const h23Alias = "alias cc7='CLAUDE_CONFIG_DIR=$HOME/.claude-cc7 claude'\n"

func (w *h23Worker) Exec(ctx context.Context, f ports.HostFence, command string, input []byte) (ports.ExecResult, error) {
	if !f.SameAuthority(w.fence) {
		return ports.ExecResult{}, errors.New("wrong host generation")
	}
	if input == nil && strings.Contains(command, "alias cc7;") {
		return ports.ExecResult{Stdout: h23Alias + "__AGM_CC_ALIAS_PROBE_OK__\n"}, nil
	}
	var req struct {
		Action string
		Home   string `json:"expected_home"`
	}
	if json.Unmarshal(input, &req) != nil || req.Home != w.home || !strings.HasPrefix(command, "python3 -c ") {
		return ports.ExecResult{}, errors.New("unexpected worker call")
	}
	w.actions = append(w.actions, req.Action)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = w.home
	cmd.Env = []string{"HOME=" + w.home, "SHELL=/bin/bash", "PATH=/usr/bin:/bin"}
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if req.Action == "commit" && err == nil {
		b, e := os.ReadFile(filepath.Join(w.home, ".bashrc"))
		if e != nil || string(b) != "export LANG=C\n" {
			return ports.ExecResult{Stdout: `{"ok":false}`}, nil
		}
		return ports.ExecResult{}, errors.New("worker reply lost")
	}
	return ports.ExecResult{Stdout: string(out)}, err
}

func TestH23AWorkerInterruptionRestoresTheShellProfileAndKeepsTheIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell profile restore is POSIX (/bin/sh rc files); no Windows equivalent")
	}
	c := hostsCore(t)
	runRecovery(t, c)
	ctx := context.Background()
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(". \"$HOME/.bashrc\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	original := "export LANG=C\n" + h23Alias
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	f := gpuFence(t, c)
	if ok, err := c.hosts.auth.RecordSession(ctx, f, home, netip.Addr{}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	ticket, err := c.hosts.auth.Fence(ctx, "gpu")
	if err != nil || ticket == nil {
		t.Fatal(err)
	}
	ht := tools.HostTools{ShellIdentities: []tools.Identity{{Name: "cc7", Kind: "claude"}}}
	if !c.hosts.tools.Publish(ctx, c.hosts.auth, "gpu", ht, *ticket) {
		t.Fatal("publish")
	}
	w := &h23Worker{FakeHostExecPort: portstest.NewFakeHostExecPort(portstest.NewCallLog()), home: home, fence: f}
	c.rt.HostExec = w
	if err := wireHostShells(c); err != nil {
		t.Fatal(err)
	}
	_, err = c.hostSvc.shellIDs.Delete(ctx, "gpu", "cc7")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["reason"] != "alias_commit_outcome_unknown" || lc.Body["restored"] != true || !slices.Equal(w.actions, []string{"snapshot", "prepare", "commit", "restore"}) {
		t.Fatalf("actions=%v err=%+v", w.actions, err)
	}
	backup, _ := lc.Body["backup_path"].(string)
	if !strings.HasPrefix(backup, home+"/.config/agents-manager/shell-alias-backups/") {
		t.Fatal("missing retained backup")
	}
	for _, p := range []string{path, backup} {
		if b, e := os.ReadFile(p); e != nil || string(b) != original {
			t.Fatal("profile or backup changed", e)
		}
	}
	if id, e := c.hosts.identities.IdentityForHost(ctx, "gpu", "cc7"); e != nil || id == nil {
		t.Fatal("lost identity", e)
	}
}
