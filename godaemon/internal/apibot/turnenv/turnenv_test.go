package turnenv

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"runtime/debug"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeSandbox struct{ commands []string }

func (*fakeSandbox) PortMode() ports.Mode { return ports.ModeReplay }

func (f *fakeSandbox) ExecSandboxed(_ context.Context, spec ports.SandboxSpec) (ports.ExecResult, error) {
	f.commands = append(f.commands, spec.Command)
	return ports.ExecResult{Stdout: "ran"}, nil
}

type fakeExec struct{ ports.HostExecPort }

type rig struct {
	cfg     config.Config
	cfgErr  error
	keyRead []string
	sandbox *fakeSandbox
	ready   bool
	env     *Env
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{cfg: config.DefaultConfig(), sandbox: &fakeSandbox{}, ready: true}
	cost := uint64(5_000_000)
	r.cfg.ClaudeAPI.Enabled = true
	r.cfg.ClaudeAPI.APIBot.Enabled = true
	r.cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = &cost
	r.cfg.ClaudeAPI.KeyFile = "/keys/claude"
	env, err := New(Deps{
		Config: func(context.Context) (config.Config, error) { return r.cfg, r.cfgErr },
		ReadKey: func(_ context.Context, path string) (string, error) {
			r.keyRead = append(r.keyRead, path)
			return "fixture-not-a-real-key", nil
		},
		AgentMD:      func(_ context.Context, p db.Project) (string, error) { return "md:" + p.ID, nil },
		Attachment:   func(_ context.Context, id string) (string, []byte, error) { return "image/png", []byte(id), nil },
		SandboxReady: func() bool { return r.ready },
		Sandbox:      r.sandbox,
		Exec:         fakeExec{},
		Remote: func(_ context.Context, host string) (RemoteHost, bool) {
			return RemoteHost{Connected: func() bool { return true }}, host == "known"
		},
		BotWebDefault: func(config.Config, db.Bot) (bool, bool) { return true, false },
	})
	if err != nil {
		t.Fatal(err)
	}
	r.env = env
	return r
}

func TestNewRefusesAMissingDependency(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
}

func TestLimitsFollowTheValidatedConfigAndCarryTheTotalCap(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	capUSD, since := 12.5, "2026-12-01"
	r.cfg.ClaudeAPI.APIBot.TotalCapUSD, r.cfg.ClaudeAPI.APIBot.TotalCapSince = &capUSD, &since
	got, reason := r.env.Limits(ctx, false)
	if reason != "" || got == nil {
		t.Fatalf("%v %q", got, reason)
	}
	want := runtime.TurnLimits{
		MaxAPICallsPerTurn: 20, TurnTimeoutSecs: 1800, MaxOutputTokens: 8192, MaxCheckpointBytes: 8_388_608,
		CommandTimeoutSecs: 60, MaxToolOutputBytes: 65536, MaxTurnCostMicrousd: 5_000_000,
		CompactAtInputTokens: 150_000, ClearToolUsesAtInputTokens: 100_000, ClearToolUsesKeep: 3, ClearToolUsesClearAtLeast: 5000,
		TotalCapUSD: &capUSD, TotalCapSince: &since,
	}
	if got.MaxAPICallsPerTurn != want.MaxAPICallsPerTurn || got.TurnTimeoutSecs != want.TurnTimeoutSecs || got.MaxOutputTokens != want.MaxOutputTokens ||
		got.MaxCheckpointBytes != want.MaxCheckpointBytes || got.CommandTimeoutSecs != want.CommandTimeoutSecs || got.MaxToolOutputBytes != want.MaxToolOutputBytes ||
		got.MaxTurnCostMicrousd != want.MaxTurnCostMicrousd || got.CompactAtInputTokens != want.CompactAtInputTokens ||
		got.ClearToolUsesAtInputTokens != want.ClearToolUsesAtInputTokens || got.ClearToolUsesKeep != want.ClearToolUsesKeep ||
		got.ClearToolUsesClearAtLeast != want.ClearToolUsesClearAtLeast || got.TotalCapUSD != want.TotalCapUSD || got.TotalCapSince != want.TotalCapSince {
		t.Fatalf("limits = %+v", *got)
	}
	if _, reason := r.env.Limits(ctx, true); reason != "openai_not_configured" {
		t.Fatal(reason)
	}
	r.cfg.ClaudeAPI.APIBot.MaxAPICallsPerTurn = 0
	if l, reason := r.env.Limits(ctx, false); l != nil || reason != "api_bot_config_invalid" {
		t.Fatal(reason)
	}
	r.cfg.ClaudeAPI.Enabled = false
	if l, reason := r.env.Limits(ctx, false); l != nil || reason != "api_bot_disabled" {
		t.Fatal(reason)
	}
	r.cfgErr = errors.New("unreadable")
	if l, reason := r.env.Limits(ctx, false); l != nil || reason != "api_bot_config_invalid" {
		t.Fatal(reason)
	}
}

func TestKeySourceReadsTheProviderKeyOnlyWhileTheConfigIsValid(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	secret, err := r.env.KeySource(false).Snapshot(ctx)
	if err != nil || secret.IsEmpty() || len(r.keyRead) != 1 || r.keyRead[0] != "/keys/claude" {
		t.Fatalf("%v %v", err, r.keyRead)
	}
	secret.Zero()
	if _, err := r.env.KeySource(true).Snapshot(ctx); err == nil || len(r.keyRead) != 1 {
		t.Fatal("an unconfigured openai provider must never read a key file")
	}
	r.cfg.ClaudeAPI.APIBot.Enabled = false
	if _, err := r.env.KeySource(false).Snapshot(ctx); err == nil || len(r.keyRead) != 1 {
		t.Fatal("a disabled api_bot must never read a key file")
	}
}

func TestLocalToolsNeedTheSandboxAndRunInsideTheBotDirectory(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	dir := t.TempDir()
	limits, _ := r.env.Limits(ctx, false)
	project := db.Project{ID: "p", Host: "local", Path: dir}
	r.ready = false
	if _, err := r.env.Tools(ctx, db.Bot{}, project, *limits); err == nil {
		t.Fatal("local tools must be refused without the sandbox binary")
	}
	r.ready = true
	if _, err := r.env.Tools(ctx, db.Bot{}, db.Project{Host: "local", Path: filepath.Join(dir, "missing")}, *limits); err == nil {
		t.Fatal("a missing worktree must be refused")
	}
	set, err := r.env.Tools(ctx, db.Bot{}, project, *limits)
	if err != nil {
		t.Fatal(err)
	}
	out, ok := set.Execute(ctx, core.ToolCall{Name: "str_replace_based_edit_tool", Input: map[string]any{"command": "create", "path": "note", "file_text": "hello"}})
	if !ok || out != "created" {
		t.Fatalf("%q %v", out, ok)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "note")); err != nil || string(raw) != "hello" {
		t.Fatalf("%q %v", raw, err)
	}
	out, ok = set.Execute(ctx, core.ToolCall{Name: "bash", Input: map[string]any{"command": "echo hi"}})
	if !ok || out != "ran" || len(r.sandbox.commands) != 1 || r.sandbox.commands[0] != "echo hi" {
		t.Fatalf("%q %v %v", out, ok, r.sandbox.commands)
	}
	out, ok = set.Execute(ctx, core.ToolCall{Name: "bash", Input: "not an object"})
	if ok || out != "missing command" {
		t.Fatalf("%q %v", out, ok)
	}
}

func TestRemoteToolsNeedARegisteredHost(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	limits, _ := r.env.Limits(ctx, false)
	if _, err := r.env.Tools(ctx, db.Bot{}, db.Project{Host: "ghost", Path: "/srv/p"}, *limits); err == nil {
		t.Fatal("an unregistered host must be refused")
	}
	if _, err := r.env.Tools(ctx, db.Bot{}, db.Project{Host: "known", Path: "relative"}, *limits); err == nil {
		t.Fatal("a relative remote root must be refused")
	}
	if set, err := r.env.Tools(ctx, db.Bot{}, db.Project{Host: "known", Path: "/srv/p"}, *limits); err != nil || set == nil {
		t.Fatal(err)
	}
}

func TestPassThroughDependencies(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if md, err := r.env.AgentMD(ctx, db.Project{ID: "p1"}); err != nil || md != "md:p1" {
		t.Fatal(md, err)
	}
	if mime, data, err := r.env.ReadAttachment(ctx, "a1"); err != nil || mime != "image/png" || string(data) != "a1" {
		t.Fatal(mime, err)
	}
	if search, fetch := r.env.ConfigWebTools(ctx, db.Bot{}); !search || fetch {
		t.Fatal(search, fetch)
	}
	r.cfgErr = errors.New("unreadable")
	if search, fetch := r.env.ConfigWebTools(ctx, db.Bot{}); search || fetch {
		t.Fatal("an unreadable config must not enable web tools")
	}
}

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[Deps]("Deps"),
		redactguard.Of[Env]("Env"),
		redactguard.Of[RemoteHost]("RemoteHost"),
	})
}

func TestLocalToolsReleaseTheirWorkspaceDescriptorOnClose(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("counts descriptors through /proc/self/fd")
	}
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	r := newRig(t)
	ctx := context.Background()
	limits, _ := r.env.Limits(ctx, false)
	project := db.Project{ID: "p", Host: "local", Path: t.TempDir()}
	count := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	before := count()
	for range 128 {
		set, err := r.env.Tools(ctx, db.Bot{}, project, *limits)
		if err != nil {
			t.Fatal(err)
		}
		closer, ok := set.(io.Closer)
		if !ok {
			t.Fatal("local tools must expose Close")
		}
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := closer.Close(); err != nil {
			t.Fatalf("a second Close must be a no-op: %v", err)
		}
	}
	if after := count(); after > before {
		t.Fatalf("descriptors grew from %d to %d over 128 closed tool sets", before, after)
	}
}
