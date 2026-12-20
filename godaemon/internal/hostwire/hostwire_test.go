package hostwire

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('pl','/l','l','local','t'), ('pg','/g','g','gpu','t');
INSERT INTO projects (id, path, label, host, handed_off_to, created_at) VALUES ('ph','/h','h','local','m4p','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, herdr_session, created_at) VALUES
 ('local-plain','pl','a','claude','h1',NULL,'t'),
 ('local-adopted','pl','b','claude','h2','default','t'),
 ('remote','pg','c','claude','h3','ignored','t'),
 ('handed','ph','d','claude','h4',NULL,'t');
INSERT INTO runs (id, bot_id, state, herdr_session, started_at) VALUES
 ('r-pinned','local-plain','running','pinned','t'),
 ('r-empty','local-adopted','running','','t'),
 ('r-remote','remote','running',NULL,'t');
`

type conns map[string]mgr.Status

func (c conns) StatusOf(name string) (mgr.Status, bool) {
	st, ok := c[name]
	return st, ok
}

func fixture(t *testing.T) (*Sessions, conns) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	auth := hostauth.New("/home/me", hostauth.Hooks{})
	auth.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu", SSHPort: 22, HerdrSession: "am-remote"}})
	c := conns{hosts.LocalHost: {Connected: true}, "gpu": {Connected: true}}
	return &Sessions{Store: store, Auth: auth, Conns: c, LocalSession: "agents-manager", DefaultConnected: new(atomic.Bool)}, c
}

func strp(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestSessionForBotMirrorsRustSessionForBot(t *testing.T) {
	s, _ := fixture(t)
	rt := Runtime{Mode: ports.ModeReplay, Sessions: s}
	ctx := context.Background()
	for _, c := range []struct{ bot, host, want string }{
		{"local-plain", hosts.LocalHost, "agents-manager"},
		{"local-adopted", hosts.LocalHost, "default"},
		{"remote", "gpu", "am-remote"},
		{"remote", "nope", "<nil>"},
		{"missing", hosts.LocalHost, "<nil>"},
	} {
		got, err := rt.SessionForBot(ctx, c.bot, c.host)
		if err != nil || strp(got) != c.want {
			t.Errorf("%s@%s = %s %v, want %s", c.bot, c.host, strp(got), err, c.want)
		}
	}
}

func TestSessionForRunPrefersTheStoredSessionThenTheHostLikeTheRustPort(t *testing.T) {
	s, _ := fixture(t)
	rt := Runtime{Mode: ports.ModeReplay, Sessions: s}
	ctx := context.Background()
	for run, want := range map[string]string{
		"r-pinned": "pinned",
		"r-empty":  "agents-manager",
		"r-remote": "am-remote",
		"missing":  "<nil>",
	} {
		got, err := rt.SessionForRun(ctx, run)
		if err != nil || strp(got) != want {
			t.Errorf("%s = %s %v, want %s", run, strp(got), err, want)
		}
	}
}

func TestIsConnectedChecksTheFenceThenTheSession(t *testing.T) {
	s, c := fixture(t)
	rt := Runtime{Mode: ports.ModeReplay, Sessions: s}
	ctx := context.Background()
	f, err := rt.CurrentFence(ctx, "gpu")
	if err != nil || f == nil {
		t.Fatalf("fence: %v %v", f, err)
	}
	if ok, err := rt.IsConnected(ctx, *f, "am-remote"); err != nil || !ok {
		t.Fatalf("connected: %v %v", ok, err)
	}
	if ok, err := rt.IsConnected(ctx, *f, "other"); err != nil || ok {
		t.Fatalf("wrong session: %v %v", ok, err)
	}
	c["gpu"] = mgr.Status{}
	if ok, err := rt.IsConnected(ctx, *f, "am-remote"); err != nil || ok {
		t.Fatalf("disconnected: %v %v", ok, err)
	}
	s.Auth.Reconnect("gpu")
	_, err = rt.IsConnected(ctx, *f, "am-remote")
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortConflict || pe.Message != "host `gpu` was reconnected or reconfigured; the fence is stale" {
		t.Fatalf("stale: %v", err)
	}
	s.Auth.Remove("gpu")
	_, err = rt.IsConnected(ctx, *f, "am-remote")
	if !errors.As(err, &pe) || pe.Kind != ports.PortNotFound || pe.Message != "host `gpu`" {
		t.Fatalf("removed: %v", err)
	}
	local, _ := rt.CurrentFence(ctx, hosts.LocalHost)
	if ok, _ := rt.IsConnected(ctx, *local, "default"); ok {
		t.Fatal("default session follows its own flag")
	}
	s.DefaultConnected.Store(true)
	if ok, _ := rt.IsConnected(ctx, *local, "default"); !ok {
		t.Fatal("default session connected")
	}
	if ok, _ := rt.IsConnected(ctx, *local, "agents-manager"); !ok {
		t.Fatal("named local session follows the local herdr")
	}
	c[hosts.LocalHost] = mgr.Status{}
	if ok, _ := rt.IsConnected(ctx, *local, "agents-manager"); ok {
		t.Fatal("local herdr down")
	}
}

func TestBotConnectedAndDaemonConnected(t *testing.T) {
	s, c := fixture(t)
	ctx := context.Background()
	conn := Connection{Mode: ports.ModeReplay, Sessions: s}
	if !s.BotConnected(ctx, "local-plain") || !s.BotConnected(ctx, "remote") || !conn.DaemonConnected() {
		t.Fatal("all up")
	}
	if s.BotConnected(ctx, "local-adopted") {
		t.Fatal("default session is down")
	}
	if s.BotConnected(ctx, "missing") {
		t.Fatal("missing bot")
	}
	c[hosts.LocalHost] = mgr.Status{}
	if conn.DaemonConnected() || s.BotConnected(ctx, "local-plain") {
		t.Fatal("local down")
	}
	if (Connection{}).DaemonConnected() || (&Sessions{}).BotConnected(ctx, "remote") {
		t.Fatal("unwired is disconnected")
	}
}

func TestUnwiredRuntimeFailsInsteadOfPanicking(t *testing.T) {
	rt := Runtime{Mode: ports.ModeReplay}
	ctx := context.Background()
	if _, err := rt.CurrentFence(ctx, "gpu"); !errors.Is(err, ErrNotWired) {
		t.Fatal(err)
	}
	if _, err := rt.SessionForRun(ctx, "r"); !errors.Is(err, ErrNotWired) {
		t.Fatal(err)
	}
	if _, err := (KindProbe{}).ProbeKind(ctx, "local", "claude"); !errors.Is(err, ErrNotWired) {
		t.Fatal(err)
	}
}

func TestAdaptersCarryTheirMode(t *testing.T) {
	for _, m := range []ports.ModeMarker{Runtime{Mode: ports.ModeReplay}, Connection{Mode: ports.ModeReplay}, KindProbe{Mode: ports.ModeReplay}} {
		if m.PortMode() != ports.ModeReplay {
			t.Fatalf("%T", m)
		}
	}
}

func TestKindProbeRunsTheLoginShellProbeWithTheRemotePathPrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("kind preflight on Windows uses winenv.Find, not the login-shell probe")
	}
	ctx := context.Background()
	auth := hostauth.New("/home/me", hostauth.Hooks{})
	auth.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu", SSHPort: 22, HerdrSession: "am", RemotePath: "/opt/bin"}})
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	k := KindProbe{Mode: ports.ModeReplay, Auth: auth, Exec: exec}
	remoteCmd := hosts.RemotePathPrefix("/opt/bin") + ProbeCommand("codex")
	exec.SetExecResult(ProbeCommand("claude"), ports.ExecResult{Stdout: " /usr/bin/claude\n"})
	exec.SetExecResult(remoteCmd, ports.ExecResult{Stdout: "/opt/bin/codex\n"})
	if got, err := k.ProbeKind(ctx, hosts.LocalHost, "claude"); err != nil || strp(got) != "/usr/bin/claude" {
		t.Fatalf("local: %s %v", strp(got), err)
	}
	if got, err := k.ProbeKind(ctx, "gpu", "codex"); err != nil || strp(got) != "/opt/bin/codex" {
		t.Fatalf("remote: %s %v", strp(got), err)
	}
	if got, err := k.ProbeKind(ctx, "gpu", "grok"); err != nil || strp(got) != "" {
		t.Fatalf("absent on the remote = empty: %s %v", strp(got), err)
	}
	exec.SetExecResult(hosts.RemotePathPrefix("/opt/bin")+ProbeCommand("agy"), ports.ExecResult{ExitCode: 255})
	if got, err := k.ProbeKind(ctx, "gpu", "agy"); err != nil || got != nil {
		t.Fatalf("ssh failure = could not probe: %s %v", strp(got), err)
	}
	if got, err := k.ProbeKind(ctx, "nope", "claude"); err != nil || got != nil {
		t.Fatalf("unknown host: %s %v", strp(got), err)
	}
	if ProbeCommand("claude") != `p=$( "${SHELL:-/bin/sh}" -lic "command -v claude" 2>/dev/null | tail -1 ); case "$p" in /*) ;; *) p="" ;; esac; [ -n "$p" ] || p=$(command -v "claude" 2>/dev/null); case "$p" in /*) ;; *) p="" ;; esac; printf '%s\n' "$p"` {
		t.Fatalf("probe command drifted from kind_probe::probe_command: %s", ProbeCommand("claude"))
	}
}

func TestFenceOfExposesGenerationAndTheConfiguredTargetEpoch(t *testing.T) {
	auth := hostauth.New("/home/me", hostauth.Hooks{})
	cfg := hosts.HostCfg{Name: "gpu", SSH: "u@gpu", SSHPort: 22, HerdrSession: "am"}
	auth.Apply([]hosts.HostCfg{cfg})
	f, _ := auth.Fence(context.Background(), "gpu")
	got := FenceOf(auth, *f)
	if epoch, ok := got.TargetEpoch(); !ok || epoch != hosts.TargetEpoch(cfg) || got.Generation() != f.Generation || got.Port() != *f {
		t.Fatalf("%+v", got)
	}
	auth.Reconnect("gpu")
	if _, ok := FenceOf(auth, *f).TargetEpoch(); ok {
		t.Fatal("a stale generation has no target epoch")
	}
	local, _ := auth.Fence(context.Background(), hosts.LocalHost)
	if _, ok := FenceOf(auth, *local).TargetEpoch(); ok {
		t.Fatal("local has no target epoch")
	}
}

func TestRunPaneReaderResolvesTheSessionLikeRunPaneClientAndFallsBackToAPlainRead(t *testing.T) {
	s, _ := fixture(t)
	h := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	h.SetScreen("p1", "plain")
	r := PaneReader{Mode: ports.ModeReplay, Sessions: s, Herdr: h}
	ctx := context.Background()
	pinned := "pinned"
	empty := ""
	for _, c := range []struct {
		bot     string
		session *string
		want    string
		route   string
	}{
		{"local-plain", nil, "plain", "agents-manager"},
		{"local-plain", &empty, "plain", "agents-manager"},
		{"local-adopted", nil, "plain", "default"},
		{"remote", nil, "plain", "am-remote"},
		{"local-plain", &pinned, "<nil>", ""},
		{"missing", nil, "<nil>", ""},
		{"handed", nil, "<nil>", ""},
	} {
		before := len(h.CallsSnapshot())
		got, err := r.ReadRunPane(ctx, c.bot, c.session, "p1", ports.PaneReadVisible, 40)
		if err != nil || strp(got) != c.want {
			t.Fatalf("%s/%s = %s %v", c.bot, strp(c.session), strp(got), err)
		}
		calls := h.CallsSnapshot()[before:]
		if c.route == "" {
			if len(calls) != 0 {
				t.Fatalf("%s: unroutable session must not reach herdr: %+v", c.bot, calls)
			}
			continue
		}
		if len(calls) != 1 || calls[0].Session != c.route || calls[0].Lines != 40 {
			t.Fatalf("%s: calls %+v", c.bot, calls)
		}
	}
	h.EnqueueErr("pane.read_ansi", &herdr.HerdrError{Message: "unknown param: format"})
	if got, err := r.ReadStyledRunPane(ctx, "local-plain", nil, "p1", ports.PaneReadVisible, 40); err != nil || strp(got) != "plain" {
		t.Fatalf("styled fallback = %s %v", strp(got), err)
	}
	h.EnqueueErr("pane.read_ansi", errors.New("boom"))
	if _, err := r.ReadStyledRunPane(ctx, "local-plain", nil, "p1", ports.PaneReadVisible, 40); err == nil {
		t.Fatal("other styled errors surface")
	}
}
func TestPreflightProbeKeepsRemotePathExactlyOnce(t *testing.T) {
	ctx := context.Background()
	raw := ProbeCommand("codex")
	for _, path := range []string{"", "/opt/fake tools/bin"} {
		a := hostauth.New("/fake/home", hostauth.Hooks{})
		a.Apply([]hosts.HostCfg{{Name: "box", SSH: "fake-target", HerdrSession: "fake", RemotePath: path}})
		log := portstest.NewCallLog()
		exec := portstest.NewFakeHostExecPort(log)
		k := KindProbe{Mode: ports.ModeReplay, Auth: a, Exec: exec}
		if _, err := k.ProbeKind(ctx, "box", "codex"); err != nil {
			t.Fatal(err)
		}
		calls := log.Snapshot()
		if len(calls) != 1 {
			t.Fatalf("calls=%v", calls)
		}
		got := calls[0].Detail["cmd"].(string)
		want := hosts.RemotePathPrefix(path) + raw
		if got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}
