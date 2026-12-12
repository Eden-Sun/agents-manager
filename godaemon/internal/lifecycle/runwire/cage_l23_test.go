package runwire

import (
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func l23KeepEnv() map[string]any {
	return map[string]any{
		"AM_BOT_ID": "keep-bot", "AM_HOOK_TOKEN": "keep-hook", "AM_RUN_ID": "keep-run",
		"AM_PORT": "keep-port", "AM_INSTANCE": "keep-inst", "AM_OUTBOX": "keep-outbox",
		"CLAUDE_CODE_CHILD_SESSION": "keep-child", "CLAUDECODE": "keep-code",
		"CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION": "keep-suggest",
	}
}

type l23FakeHosts struct {
	lookupOK bool
	home     string
	homeErr  error
}

func (f l23FakeHosts) Lookup(_ context.Context, name string) (setup.Host, bool) {
	if !f.lookupOK {
		return setup.Host{}, false
	}
	return setup.Host{Name: name, Fence: ports.HostFence{HostID: ports.HostID(name), Generation: 1}}, true
}
func (f l23FakeHosts) Home(context.Context, ports.HostFence) (string, error) {
	return f.home, f.homeErr
}
func (f l23FakeHosts) IsCurrent(context.Context, ports.HostFence) (bool, error) { return true, nil }
func (f l23FakeHosts) DaemonURL(context.Context, ports.HostFence, uint16) (string, bool) {
	return "", false
}

type l23Authority struct{ home string }

func (a l23Authority) RunIfCurrent(_ context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(context.Background())
}
func (a l23Authority) IsCurrent(context.Context, ports.HostFence) (bool, error) { return true, nil }
func (a l23Authority) Home(context.Context, ports.HostFence) (string, error)    { return a.home, nil }

type l23Info struct{ remotePath string }

func (i l23Info) Connected(string) bool          { return true }
func (i l23Info) RemotePath(string) string       { return i.remotePath }
func (i l23Info) Instance() (string, bool)       { return "inst", true }
func (i l23Info) Listen(string) (string, uint16) { return "", 0 }
func (i l23Info) HerdrSession(string) string     { return "s" }
func (i l23Info) HerdrSocket(string) string      { return "" }
func (i l23Info) DisplayName(string) string      { return "" }
func (i l23Info) HostLabel(string) string        { return "" }

type l23Transport struct{}

func (l23Transport) Exec(context.Context, ports.HostFence, string, []byte, time.Duration) ([]byte, error) {
	return nil, nil
}
func (l23Transport) Stream(context.Context, ports.HostFence, string, []byte) (io.ReadCloser, error) {
	return nil, nil
}

type l23Sites struct {
	row *admin.SiteRow
	err error
}

func (s l23Sites) ShareSiteRow(context.Context, string, bool) (*admin.SiteRow, error) {
	return s.row, s.err
}
func (s l23Sites) HostConn(context.Context, string) (*admin.FencedConn, bool) {
	if s.err != nil {
		return nil, false
	}
	return &admin.FencedConn{
		Fence: ports.HostFence{HostID: "rem-1", Generation: 1},
		Auth:  l23Authority{home: "/Users/mac"},
		IO:    l23Transport{},
		Info:  l23Info{remotePath: "$HOME/.local/bin"},
	}, true
}
func (s l23Sites) LocalOutbox(string) (string, bool) { return "", false }
func (s l23Sites) Instance() (string, bool)          { return "inst", true }
func (s l23Sites) RemoteWired() error                { return nil }

func l23Extras(t *testing.T, r *Run, sites admin.SiteEnv, identities []tools.Identity) launcherExtras {
	t.Helper()
	src := &LauncherSources{
		Identities: func(context.Context, string) ([]tools.Identity, error) {
			return identities, nil
		},
	}
	if sites != nil {
		src.Share = func() admin.PrepareDeps { return admin.PrepareDeps{Sites: sites} }
	}
	return launcherExtras{r: r, src: src}
}

func TestL23CageEnvironmentLocalRejectsWhenHomeUnreadable(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	r.Setup.Hosts = l23FakeHosts{lookupOK: true, homeErr: errors.New("home unreadable")}
	x := l23Extras(t, r, nil, nil)
	keep := l23KeepEnv()
	env := map[string]any{"SECRET": "x"}
	for k, v := range keep {
		env[k] = v
	}
	mirror := func(m map[string]any) map[string]any {
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	before := mirror(env)
	if err := x.CageEnvironment(e.ctx, env, db.Bot{ID: "b"}, LocalHost); err == nil {
		t.Fatal("an unreadable home must refuse to cage")
	}
	if !reflect.DeepEqual(env, before) {
		t.Fatalf("env must be untouched on refusal: %v", env)
	}
	r.Setup.Hosts = l23FakeHosts{lookupOK: false}
	if err := x.CageEnvironment(e.ctx, env, db.Bot{ID: "b"}, LocalHost); err == nil {
		t.Fatal("an unknown host must refuse to cage")
	}
}

func TestL23CageEnvironmentLocalAppliesIdentityHome(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	r.Setup.Hosts = l23FakeHosts{lookupOK: true, home: "/home/u"}
	cc1 := "cc1"
	ids := []tools.Identity{{Name: "cc1", Env: map[string]string{"HOME": "~/.claude-cc1", "CLAUDE_CONFIG_DIR": "~/.claude-cc1"}}}
	x := l23Extras(t, r, nil, ids)
	keep := l23KeepEnv()
	env := map[string]any{"SECRET": "x"}
	for k, v := range keep {
		env[k] = v
	}
	if err := x.CageEnvironment(e.ctx, env, db.Bot{ID: "b", Identity: &cc1}, LocalHost); err != nil {
		t.Fatal(err)
	}
	if env["HOME"] != "/home/u/.claude-cc1" || env["CLAUDE_CONFIG_DIR"] != "/home/u/.claude-cc1" {
		t.Fatalf("identity home must win: %v", env)
	}
	if _, leaked := env["SECRET"]; leaked {
		t.Fatalf("bot env must be pruned: %v", env)
	}
	if env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] != "1" {
		t.Fatalf("cage env incomplete: %v", env)
	}
	for k, v := range keep {
		if env[k] != v {
			t.Fatalf("keep var %s = %v, want original %v", k, env[k], v)
		}
	}
}

func TestL23CageEnvironmentRemoteOrderAndSiteFailure(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	cc1 := "cc1"
	ids := []tools.Identity{{Name: "cc1", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1", "PATH": "/evil"}}}
	sites := l23Sites{row: &admin.SiteRow{Workspace: "/w", Host: "rem-1"}}
	x := l23Extras(t, r, sites, ids)
	env := map[string]any{"AM_HOOK_TOKEN": "tok", "SECRET": "x", "PATH": "/evil"}
	if err := x.CageEnvironment(e.ctx, env, db.Bot{ID: "b", Identity: &cc1}, "rem-1"); err != nil {
		t.Fatal(err)
	}
	if env["PATH"] != "/Users/mac/.local/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Fatalf("remote PATH=%v", env["PATH"])
	}
	if env["CLAUDE_CONFIG_DIR"] != "/Users/mac/.claude-cc1" {
		t.Fatalf("remote identity env must expand with the site home: %v", env)
	}
	if _, leaked := env["SECRET"]; leaked {
		t.Fatalf("bot env must be pruned: %v", env)
	}

	down := l23Extras(t, r, l23Sites{err: errors.New("db down")}, nil)
	env2 := map[string]any{"AM_HOOK_TOKEN": "tok"}
	err := down.CageEnvironment(e.ctx, env2, db.Bot{ID: "b"}, "rem-1")
	if err == nil {
		t.Fatal("an unreachable remote site must refuse to cage")
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["reason"] != "share_host_unreachable" {
		t.Fatalf("err = %v, want reason share_host_unreachable", err)
	}
	if !reflect.DeepEqual(env2, map[string]any{"AM_HOOK_TOKEN": "tok"}) {
		t.Fatalf("env must be untouched on refusal: %v", env2)
	}
}
