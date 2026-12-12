package runwire

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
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

type l23ExecPort struct{ *portstest.FakeHostExecPort }

func (p l23ExecPort) Exec(_ context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	out, err := (l23Transport{}).Exec(context.Background(), ports.HostFence{}, script, nil, 0)
	return ports.ExecResult{Stdout: string(out)}, err
}

type l23Transport struct{}

func (l23Transport) Exec(_ context.Context, _ ports.HostFence, script string, input []byte, _ time.Duration) ([]byte, error) {
	switch {
	case len(input) > 0:
		parts := bytes.SplitN(input, []byte("\n"), 3)
		fields := bytes.SplitN(parts[2], []byte("\t"), 2)
		data := bytes.TrimSuffix(fields[1], []byte("\nAM_RFS_DONE\n"))
		sum := sha256.Sum256(data)
		hash := fmt.Sprintf("%s\t%x", fields[0], sum)
		return []byte(fmt.Sprintf("AM_RFS1\nHASH %d\n%s\nAM_RFS_DONE\n", len(hash), hash)), nil
	case strings.Contains(script, "AM_INSTALLED"):
		return []byte("AM_INSTALLED\n"), nil
	case strings.Contains(script, "AM_RFS1"):
		return []byte("AM_RFS1\nOK 0\n\nAM_RFS_DONE\n"), nil
	case strings.Contains(script, "AM_MS="):
		return []byte("AM_MS=NONE\n"), nil
	case strings.Contains(script, "claude --version"):
		return []byte("2.1.400 (Claude Code)\n"), nil
	}
	return nil, nil
}
func (l23Transport) Stream(context.Context, ports.HostFence, string, []byte) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("AM_RFS1\nAM_RFS_DONE\n")), nil
}

type l23Sites struct {
	row      *admin.SiteRow
	err      error
	instance string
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
func (s l23Sites) Instance() (string, bool) {
	if s.instance != "" {
		return s.instance, true
	}
	return "inst", true
}
func (s l23Sites) RemoteWired() error { return nil }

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

type l23CageStore struct {
	caged  *string
	shared *string
}

func (s l23CageStore) CagedWorkspace(context.Context, string) (*string, error) { return s.caged, nil }
func (s l23CageStore) ShareWorkspace(context.Context, string) (*string, error) { return s.shared, nil }

func l23Exec(t *testing.T, e *env, q string, args ...any) {
	t.Helper()
	if _, err := e.raw.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func l23Build(t *testing.T, e *env) *Run {
	t.Helper()
	r, err := Build(e.b, Options{
		ReadDB:           e.raw,
		InstallLocalShim: func(context.Context, string, []string) (string, error) { return "", nil },
		RoleOverlayEnv:   func(context.Context, db.Bot) (map[string]string, error) { return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func l23LauncherArgs(t *testing.T, e *env, r *Run, bot db.Bot, project db.Project, host string, sites admin.SiteEnv, ws string) []string {
	t.Helper()
	r.Setup.Hosts = l23FakeHosts{lookupOK: true, home: "/Users/mac"}
	r.Setup.Exec = l23ExecPort{portstest.NewFakeHostExecPort(nil)}
	r.Base.Peers.WriteRemotePrivateFile = func(context.Context, ports.HostFence, string, string, []byte) error { return nil }
	src := &LauncherSources{
		Identities: func(context.Context, string) ([]tools.Identity, error) { return nil, nil },
		Models: func(context.Context, string, string, *string, bool) (map[string]any, error) {
			return map[string]any{}, nil
		},
		Share: func() admin.PrepareDeps {
			return admin.PrepareDeps{Store: l23CageStore{caged: &ws}, Sites: sites}
		},
	}
	plan, err := r.StartLauncher(src).Prepare(e.ctx, start.LaunchRequest{Bot: bot, Project: project, RunID: "run1", Host: host})
	if err != nil {
		t.Fatal(err)
	}
	return plan.Args
}

func TestL23RestrictedRemoteShortsFlagOrder(t *testing.T) {
	e := newEnv(t)
	r := l23Build(t, e)
	l23Exec(t, e, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('pr','/w','pr','rem-1','t')")
	l23Exec(t, e, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, model) VALUES ('br1','pr','rembot','claude','hk-rem','t','claude-sonnet-4-5')")
	l23Exec(t, e, "INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('br1','restricted','/w','t')")
	bot := db.Bot{ID: "br1", ProjectID: "pr", Name: "rembot", Kind: "claude", HookToken: "hk-rem"}
	model := "claude-sonnet-4-5"
	bot.Model = &model
	project := db.Project{ID: "pr", Path: "/w", Label: "pr", Host: "rem-1"}
	sites := l23Sites{row: &admin.SiteRow{Workspace: "/w", Host: "rem-1"}, instance: "shadow"}
	got := l23LauncherArgs(t, e, r, bot, project, "rem-1", sites, "/w")
	want := []string{
		"--settings", "/Users/mac/.config/agents-manager/instances/shadow/bots/br1/claude-settings.json", "--verbose",
		"--restricted", "--tools", "Read,Edit,Write,Glob,Grep,WebSearch", "--strict-mcp-config", "--permission-mode", "dontAsk",
		"--add-dir", "/Users/mac/.config/agents-manager/instances/shadow/outbox/br1",
		"--append-system-prompt-file", "/Users/mac/.config/agents-manager/instances/shadow/bots/br1/share-system-prompt.md",
		"--model", "claude-sonnet-4-5[1m]",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("args = %q, want %q", got, want)
	}
}

func TestL23RestrictedLocalShortsFlagOrder(t *testing.T) {
	e := newEnv(t)
	r := l23Build(t, e)
	ws := filepath.Join(e.b.DataDir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	l23Exec(t, e, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('pl','/w','pl','local','t')")
	l23Exec(t, e, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, model) VALUES ('bl1','pl','locbot','claude','hk-loc','t','claude-sonnet-4-5')")
	l23Exec(t, e, "INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bl1','restricted',?,'t')", ws)
	bot := db.Bot{ID: "bl1", ProjectID: "pl", Name: "locbot", Kind: "claude", HookToken: "hk-loc"}
	model := "claude-sonnet-4-5"
	bot.Model = &model
	project := db.Project{ID: "pl", Path: "/w", Label: "pl", Host: LocalHost}
	sites := l23Sites{row: &admin.SiteRow{Workspace: ws, Host: LocalHost}, instance: "shadow"}
	got := l23LauncherArgs(t, e, r, bot, project, LocalHost, sites, ws)
	want := []string{
		"--settings", filepath.Join(e.b.DataDir, "bots", "bl1", "claude-settings.json"), "--verbose",
		"--restricted", "--tools", "Read,Edit,Write,Glob,Grep,WebSearch", "--strict-mcp-config", "--permission-mode", "dontAsk",
		"--add-dir", filepath.Join(e.b.DataDir, "outbox", "bl1"),
		"--append-system-prompt-file", filepath.Join(e.b.DataDir, "bots", "bl1", "share-system-prompt.md"),
		"--model", "claude-sonnet-4-5[1m]",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("args = %q, want %q", got, want)
	}
}
