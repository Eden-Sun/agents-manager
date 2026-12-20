package tools

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type scriptedExec struct {
	*portstest.FakeHostExecPort
	mu    sync.Mutex
	cmds  []string
	reply func(cmd string) string
}

func newScriptedExec(reply func(cmd string) string) *scriptedExec {
	return &scriptedExec{FakeHostExecPort: portstest.NewFakeHostExecPort(portstest.NewCallLog()), reply: reply}
}

func (e *scriptedExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	e.mu.Lock()
	e.cmds = append(e.cmds, cmd)
	e.mu.Unlock()
	return ports.ExecResult{Stdout: e.reply(cmd)}, nil
}

func (e *scriptedExec) ran(sub string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, c := range e.cmds {
		if strings.Contains(c, sub) {
			n++
		}
	}
	return n
}

const probeOut = "AM_PATH claude /opt/bin/claude\nAM_VER claude 2.1.0\nAM_LOGIN claude 1\nAM_LOGIN codex 0\nAM_TZ +0800\nAM_HERDR herdr 0.9.1\n"

func identOutBlock(name, body string) string {
	return "AM_IDENT_BEGIN " + name + "\nAM_IDENT_OUT " + strings.ReplaceAll(body, "\n", "\nAM_IDENT_OUT ") + "\nAM_IDENT_RC " + name + " 0\nAM_IDENT_END " + name + "\n"
}

func localDeps(exec ports.HostExecPort, auth ports.HostAuthority, cfg []Identity) Deps {
	return Deps{
		Exec:   exec,
		Auth:   auth,
		Config: func(context.Context) []Identity { return cfg },
		Cache:  NewCache(),
		Now:    func() string { return "NOW" },
	}
}

func TestDetectPublishesToolsAndIdentities(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX login-shell probe (/bin/sh) has no Windows equivalent; the local probe uses winenv")
	}
	cfg := []Identity{{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc1"}}}
	exec := newScriptedExec(func(cmd string) string {
		if strings.Contains(cmd, "AM_IDENT_BEGIN") {
			return identOutBlock("cc1", `{"loggedIn": true, "email": "a@b.c", "subscriptionType": "max"}`)
		}
		return probeOut
	})
	auth := &fakeAuth{current: true, claimable: true, home: "/home/me"}
	d := localDeps(exec, auth, cfg)
	det, err := Detect(context.Background(), d, LocalHost, fence(LocalHost))
	if err != nil {
		t.Fatal(err)
	}
	if !eqStr(det.Tools.Tools["claude"].Path, strp("/opt/bin/claude")) || det.Tools.Tools["codex"].LoggedIn != nil {
		t.Fatalf("tools: %+v", det.Tools.Tools)
	}
	if det.Tools.UTCOffsetSecs == nil || *det.Tools.UTCOffsetSecs != 8*3600 || !eqStr(det.Tools.HerdrCLI, strp("herdr 0.9.1")) {
		t.Fatalf("offset/herdr: %+v", det.Tools)
	}
	cc1 := det.Tools.Identities["cc1"]
	if !eqBool(cc1.LoggedIn, boolp(true)) || !eqStr(cc1.Account, strp("a@b.c")) || !eqStr(cc1.ConfigDir, strp("/home/me/.claude-cc1")) {
		t.Fatalf("cc1: %+v", cc1)
	}
	if cc1.Source != SourceConfig || !eqStr(cc1.CheckedAt, strp("NOW")) {
		t.Fatalf("cc1 source/time: %+v", cc1)
	}
	if det.ProbeOut != probeOut {
		t.Fatal("raw probe output must be returned for the baseline step")
	}
	snap, ok := d.Cache.snapshot(LocalHost)
	if !ok || !eqBool(snap.Identities["cc1"].LoggedIn, boolp(true)) {
		t.Fatal("detection must be published to the cache")
	}
	if exec.ran(ProbeSh) != 1 {
		t.Fatalf("probe runs once, got %d", exec.ran(ProbeSh))
	}
}

func TestDetectRejectsFenceForAnotherHost(t *testing.T) {
	exec := newScriptedExec(func(string) string { return probeOut })
	d := localDeps(exec, &fakeAuth{current: true, claimable: true}, nil)
	if _, err := Detect(context.Background(), d, "mac_builder", fence(LocalHost)); err == nil {
		t.Fatal("fence of another host must be rejected")
	}
	if exec.ran(ProbeSh) != 0 {
		t.Fatal("no probe for a mismatched fence")
	}
}

func TestSupersededDetectionIsDiscarded(t *testing.T) {
	exec := newScriptedExec(func(string) string { return probeOut })
	auth := &fakeAuth{current: false, claimable: true, home: "/h"}
	d := localDeps(exec, auth, nil)
	_, err := Detect(context.Background(), d, LocalHost, fence(LocalHost))
	if !errors.Is(err, ErrSuperseded) {
		t.Fatalf("expected superseded, got %v", err)
	}
	if _, ok := d.Cache.snapshot(LocalHost); ok {
		t.Fatal("superseded detection must not write the cache")
	}
}

func TestPublishRequiresClaimAndCurrentFence(t *testing.T) {
	c := NewCache()
	ht := HostTools{Tools: map[string]ToolInfo{}, Identities: map[string]IdentityInfo{}}
	if c.Publish(context.Background(), &fakeAuth{current: true, claimable: false}, LocalHost, ht, fence(LocalHost)) {
		t.Fatal("a claimed-out fence must not publish")
	}
	if !c.Publish(context.Background(), &fakeAuth{current: true, claimable: true}, LocalHost, ht, fence(LocalHost)) {
		t.Fatal("current fence publishes")
	}
}

func TestDetectSkipsIdentityProbeWhenHomeUnreadable(t *testing.T) {
	cfg := []Identity{{Name: "cc1", Kind: "claude"}}
	exec := newScriptedExec(func(string) string { return probeOut })
	auth := &fakeAuth{current: true, claimable: true, homeErr: errors.New("no home")}
	d := localDeps(exec, auth, cfg)
	d.Cache.hosts[LocalHost] = &HostTools{Identities: map[string]IdentityInfo{"cc1": {Name: "cc1", Kind: "claude", LoggedIn: boolp(true), Source: SourceConfig, CheckedAt: strp("OLD")}}}
	det, err := Detect(context.Background(), d, LocalHost, fence(LocalHost))
	if err != nil {
		t.Fatal(err)
	}
	if exec.ran(AgyShadowHomeSh("", "")) != 0 || exec.ran("AM_IDENT_BEGIN") != 0 {
		t.Fatal("identity login probe must not run without a readable HOME")
	}
	cc1 := det.Tools.Identities["cc1"]
	if !eqStr(cc1.Reason, strp("host HOME 讀取失敗：no home")) {
		t.Fatalf("reason: %+v", cc1)
	}
	if !eqBool(cc1.LoggedIn, boolp(true)) || !strings.Contains(*cc1.Basis, "沿用 OLD") {
		t.Fatalf("previous answer must carry over: %+v", cc1)
	}
}

func TestRecheckSkipsRemoteProbeWhenHomeUnreadable(t *testing.T) {
	exec := newScriptedExec(func(string) string { return "" })
	auth := &fakeAuth{current: true, claimable: true, homeErr: errors.New("unreadable")}
	d := localDeps(exec, auth, []Identity{{Name: "cx1", Kind: "codex", Host: "mac_builder"}})
	_ = d.Cache.Publish(context.Background(), auth, "mac_builder", HostTools{
		Tools:      map[string]ToolInfo{"codex": {Installed: true, Path: strp("/usr/bin/codex")}},
		Identities: map[string]IdentityInfo{"cx1": UnknownIdentity("cx1", "codex", SourceConfig, nil)},
	}, fence("mac_builder"))
	out := RecheckIdentityLogin(context.Background(), d, "mac_builder", "cx1", fence("mac_builder"))
	if out.LoggedIn != nil || exec.ran("login' 'status") != 0 {
		t.Fatalf("recheck must not probe without HOME: %+v", out)
	}
}

func TestRecheckWritesCacheAndSignalsSideEffects(t *testing.T) {
	exec := newScriptedExec(func(cmd string) string {
		if strings.Contains(cmd, "'auth' 'status'") {
			return `{"loggedIn": true, "email": "x@y.z", "loginExpiresAt": "2026-12-21T04:59:00.454Z"}`
		}
		return ""
	})
	auth := &fakeAuth{current: true, claimable: true, home: "/h"}
	d := localDeps(exec, auth, []Identity{{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.c1"}}})
	d.Cache.hosts[LocalHost] = &HostTools{
		Tools:      map[string]ToolInfo{"claude": {Installed: true, Path: strp("/opt/bin/claude")}},
		Identities: map[string]IdentityInfo{"cc1": UnknownIdentity("cc1", "claude", SourceConfig, strp("/h/.c1"))},
	}
	out := RecheckIdentityLogin(context.Background(), d, LocalHost, "cc1", fence(LocalHost))
	if !eqBool(out.LoggedIn, boolp(true)) || !out.Changed || !out.ClearPrompt || !out.NotifyLoggedIn || !out.Unpark {
		t.Fatalf("outcome: %+v", out)
	}
	snap, _ := d.Cache.snapshot(LocalHost)
	cc1 := snap.Identities["cc1"]
	if !eqBool(cc1.LoggedIn, boolp(true)) || !eqStr(cc1.Account, strp("x@y.z")) || cc1.LoginExpiresAt == nil {
		t.Fatalf("cache not written: %+v", cc1)
	}
}

func TestEnsureAgyShadowHomeSkipsRealHome(t *testing.T) {
	exec := newScriptedExec(func(string) string { return "" })
	if err := EnsureAgyShadowHome(context.Background(), exec, fence(LocalHost), map[string]string{"HOME": "/h"}, "/h"); err != nil {
		t.Fatal(err)
	}
	if len(exec.cmds) != 0 {
		t.Fatal("a HOME equal to the real home runs nothing")
	}
	if err := EnsureAgyShadowHome(context.Background(), exec, fence(LocalHost), map[string]string{"HOME": "$HOME/.agy-ag1"}, "/h"); err != nil {
		t.Fatal(err)
	}
	if exec.ran("dir='/h/.agy-ag1'") != 1 {
		t.Fatalf("shadow home script: %v", exec.cmds)
	}
}

func TestPollAliasesReadsCurrentShellIdentities(t *testing.T) {
	exec := newScriptedExec(func(cmd string) string {
		return "AM_ALIAS cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-cc1 claude'\n"
	})
	ids, ok := PollAliases(context.Background(), exec, fence(LocalHost))
	if !ok || len(ids) != 1 || ids[0].Name != "cc1" {
		t.Fatalf("aliases: %v %v", ids, ok)
	}
}

func TestProbeHerdrCLIReadsVersionOrNil(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX login-shell probe (/bin/sh) has no Windows equivalent; the local probe uses winenv")
	}
	exec := newScriptedExec(func(string) string { return "AM_HERDR herdr 0.9.1\n" })
	if got := ProbeHerdrCLI(context.Background(), exec, fence(LocalHost)); !eqStr(got, strp("herdr 0.9.1")) {
		t.Fatalf("herdr: %v", got)
	}
}
