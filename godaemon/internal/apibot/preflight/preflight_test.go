package preflight

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const testKey = redactguard.Sentinel + "-key"

type fakeHosts map[string]bool

func (h fakeHosts) Lookup(_ context.Context, host string) (bool, bool) {
	connected, known := h[host]
	return known, connected
}

type fakeSandbox struct {
	installed, userns bool
	probes            int
}

func (s *fakeSandbox) SandboxInstalled() bool { return s.installed }

func (s *fakeSandbox) SandboxUserNamespace(context.Context) bool {
	s.probes++
	return s.userns
}

type rig struct {
	cfg     config.Config
	cfgErr  error
	hosts   fakeHosts
	sandbox *fakeSandbox
	dir     string
	logs    *bytes.Buffer
	pre     *Preflight
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{cfg: config.DefaultConfig(), hosts: fakeHosts{}, sandbox: &fakeSandbox{installed: true, userns: true}, dir: t.TempDir(), logs: &bytes.Buffer{}}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	fs := localfs.New()
	pre, err := New(Deps{
		Config:  func(context.Context) (config.Config, error) { return r.cfg, r.cfgErr },
		ReadKey: keyfile.Store{Files: fs}.ReadKey,
		Files:   fs,
		Hosts:   r.hosts,
		Sandbox: r.sandbox,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.pre = pre
	return r
}

func (r *rig) writeKey(t *testing.T, name, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func (r *rig) start(bot db.Bot, project db.Project) string {
	ctx := context.Background()
	remote := project.Host != "local"
	if remote && !r.pre.HostConnected(ctx, project.Host) {
		return "api_bot_host_offline"
	}
	limits, reason := r.pre.Limits(ctx, bot)
	if reason != "" {
		return reason
	}
	factor := int64(1)
	if bot.Fast != 0 {
		factor = 2
	}
	if bot.Kind != kinds.OpenAIAPI && limits.MaxTurnCostMicrousd < (32_768*5+limits.MaxOutputTokens*20)*factor {
		return "api_bot_turn_cost_cap_too_low"
	}
	if !remote && !r.pre.SandboxAvailable(ctx) {
		return "api_bot_sandbox_unavailable"
	}
	if reason := r.pre.KeyReady(ctx, bot, project, limits); reason != "" {
		return reason
	}
	return "OK"
}

func u64(v uint64) *uint64 { return &v }

func TestNewRefusesAMissingDependency(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, ErrNotReady) {
		t.Fatalf("err = %v", err)
	}
}

func TestNativeStartRefusesWithASpecificReasonBeforeAnySideEffect(t *testing.T) {
	r := newRig(t)
	bot := db.Bot{ID: "refuse-api", Kind: kinds.ClaudeAPI}
	project := db.Project{ID: "p", Path: r.dir, Host: "local"}
	want := func(reason, why string) {
		t.Helper()
		if got := r.start(bot, project); got != reason {
			t.Fatalf("%s: reason = %q, want %q", why, got, reason)
		}
	}
	want("api_bot_disabled", "nothing enabled")
	r.cfg.ClaudeAPI.Enabled = true
	want("api_bot_disabled", "both switches are required")
	r.cfg.ClaudeAPI.Enabled, r.cfg.ClaudeAPI.APIBot.Enabled = false, true
	want("api_bot_disabled", "global switch off")
	r.cfg.ClaudeAPI.Enabled = true
	want("api_bot_turn_cost_cap_missing", "no cap")
	r.cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = u64(0)
	want("api_bot_turn_cost_cap_missing", "zero cap")
	r.cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = u64(1000)
	want("api_bot_turn_cost_cap_too_low", "cap under reserve")
	r.cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = u64(5_000_000)
	r.cfg.ClaudeAPI.KeyFile = filepath.Join(r.dir, "no-such-key")
	want("api_bot_key_unavailable", "missing key file")
	r.sandbox.userns = false
	want("api_bot_sandbox_unavailable", "user namespace blocked")
	r.sandbox.userns = true
	project.Host = "remote-x"
	want("api_bot_host_offline", "unknown host")
	r.hosts["remote-x"] = false
	want("api_bot_host_offline", "registered but not connected")
	r.hosts["remote-x"] = true
	want("api_bot_key_unavailable", "remote, key still missing")
	r.cfg.ClaudeAPI.KeyFile = r.writeKey(t, "claude-key", testKey+"\n", 0o600)
	want("OK", "remote with key")
	project.Host = "local"
	want("OK", "local with key")
	r.cfg.ClaudeAPI.APIBot.MaxOutputTokens = 64001
	want("api_bot_config_invalid", "limit out of bounds")
	if strings.Contains(r.logs.String(), redactguard.Sentinel) {
		t.Fatalf("key reached the log: %s", r.logs.String())
	}
}

func TestOpenAIAPINativeStartReadsOnlyOpenAISettingsAndNamesItsRefusals(t *testing.T) {
	r := newRig(t)
	bot := db.Bot{ID: "openai-refuse", Kind: kinds.OpenAIAPI}
	project := db.Project{ID: "p", Path: r.dir, Host: "local"}
	want := func(reason, why string) {
		t.Helper()
		if got := r.start(bot, project); got != reason {
			t.Fatalf("%s: reason = %q, want %q", why, got, reason)
		}
	}
	want("openai_not_configured", "nothing enabled")
	r.cfg.ClaudeAPI.Enabled, r.cfg.ClaudeAPI.APIBot.Enabled = true, true
	r.cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = u64(5_000_000)
	r.cfg.ClaudeAPI.KeyFile = r.writeKey(t, "claude-key", "claude-only\n", 0o600)
	want("openai_not_configured", "claude settings do not count")
	r.cfg.OpenAIAPI.Enabled = true
	r.cfg.OpenAIAPI.KeyFile = filepath.Join(r.dir, "no-such-openai-key")
	want("openai_not_configured", "enabled but key unreadable")
	r.cfg.OpenAIAPI.KeyFile = r.writeKey(t, "openai-key", testKey+"\n", 0o600)
	want("OK", "no per-turn cap is allowed")
	r.cfg.OpenAIAPI.APIBot.MaxTurnCostMicrousd = u64(0)
	want("api_bot_config_invalid", "0 is invalid, not unlimited")
	r.cfg.OpenAIAPI.APIBot.MaxTurnCostMicrousd = u64(1000)
	want("OK", "the claude reserve floor does not apply")
	limits, reason := r.pre.Limits(context.Background(), bot)
	if reason != "" || limits.MaxTurnCostMicrousd != 1000 || limits.MaxOutputTokens != 8192 {
		t.Fatalf("limits = %+v %q", limits, reason)
	}
	r.cfg.OpenAIAPI.APIBot.MaxTurnCostMicrousd = nil
	if limits, _ := r.pre.Limits(context.Background(), bot); limits.MaxTurnCostMicrousd != math.MaxInt64 {
		t.Fatalf("uncapped limit = %d", limits.MaxTurnCostMicrousd)
	}
	r.cfg.OpenAIAPI.KeyFile = r.cfg.ClaudeAPI.KeyFile
	r.cfg.ClaudeAPI.KeyFile = filepath.Join(r.dir, "gone")
	want("OK", "only the openai key file is read")
	if strings.Contains(r.logs.String(), redactguard.Sentinel) {
		t.Fatalf("key reached the log: %s", r.logs.String())
	}
}

func enabledClaude(r *rig, t *testing.T) (db.Bot, db.Project) {
	t.Helper()
	r.cfg.ClaudeAPI.Enabled, r.cfg.ClaudeAPI.APIBot.Enabled = true, true
	r.cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = u64(5_000_000)
	r.cfg.ClaudeAPI.KeyFile = r.writeKey(t, "key", testKey+"\n", 0o600)
	return db.Bot{ID: "b", Kind: kinds.ClaudeAPI}, db.Project{ID: "p", Path: r.dir, Host: "local"}
}

func TestKeySnapshotRefusesUnusableKeyFilesWithoutLeakingThem(t *testing.T) {
	r := newRig(t)
	bot, project := enabledClaude(r, t)
	ctx := context.Background()
	if got := r.pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != "" {
		t.Fatalf("usable key refused: %q", got)
	}
	for name, path := range map[string]string{
		"group readable": r.writeKey(t, "shared", testKey+"\n", 0o640),
		"world readable": r.writeKey(t, "public", testKey+"\n", 0o604),
		"empty":          r.writeKey(t, "empty", "", 0o600),
		"blank":          r.writeKey(t, "blank", " \n\t\n", 0o600),
		"directory":      r.dir,
		"missing":        filepath.Join(r.dir, "absent"),
		"unset":          "",
	} {
		r.cfg.ClaudeAPI.KeyFile = path
		if got := r.pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != "api_bot_key_unavailable" {
			t.Errorf("%s: reason = %q", name, got)
		}
	}
	r.cfg.ClaudeAPI.KeyFile = r.writeKey(t, "valid-again", testKey+"\n", 0o600)
	r.cfg.ClaudeAPI.APIBot.Enabled = false
	if got := r.pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != "api_bot_key_unavailable" {
		t.Fatalf("disabled between checks: %q", got)
	}
	r.cfg.ClaudeAPI.APIBot.Enabled = true
	r.cfgErr = errors.New("config gone " + redactguard.Sentinel)
	if got := r.pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != "api_bot_key_unavailable" {
		t.Fatalf("config unreadable: %q", got)
	}
	if _, reason := r.pre.Limits(ctx, bot); reason != "api_bot_config_invalid" {
		t.Fatalf("config unreadable limits: %q", reason)
	}
	surfaces := r.logs.String() + fmt.Sprintf("%v %+v %#v %s", r.pre, r.pre, r.pre, r.pre.d)
	if strings.Contains(surfaces, redactguard.Sentinel) || strings.Contains(surfaces, r.dir) {
		t.Fatalf("key, error text or key path leaked: %s", surfaces)
	}
}

func TestWorkspaceMustBeAUsableDirectoryBeforeTheKeyIsRead(t *testing.T) {
	r := newRig(t)
	bot, project := enabledClaude(r, t)
	ctx := context.Background()
	reads := 0
	inner := r.pre.d.ReadKey
	r.pre.d.ReadKey = func(ctx context.Context, path string) (string, error) {
		reads++
		return inner(ctx, path)
	}
	file := r.writeKey(t, "plain-file", "x", 0o600)
	link := filepath.Join(r.dir, "link")
	if err := os.Symlink(r.dir, link); err != nil {
		t.Fatal(err)
	}
	blank := "  "
	cwd := func(v string) *string { return &v }
	cases := []struct {
		name   string
		cwd    *string
		path   string
		host   string
		reason string
	}{
		{"project path", nil, r.dir, "local", ""},
		{"blank cwd falls back to the project path", &blank, r.dir, "local", ""},
		{"cwd wins over the project path", cwd(" " + r.dir + " "), filepath.Join(r.dir, "absent"), "local", ""},
		{"symlink to a directory", nil, link, "local", ""},
		{"missing directory", nil, filepath.Join(r.dir, "absent"), "local", "api_bot_workspace_unavailable"},
		{"regular file", nil, file, "local", "api_bot_workspace_unavailable"},
		{"relative path", nil, "relative/dir", "local", "api_bot_workspace_unavailable"},
		{"empty path", nil, "", "local", "api_bot_workspace_unavailable"},
		{"remote absolute root", nil, "/srv/project", "remote-x", ""},
		{"remote home root", nil, "~/project", "remote-x", ""},
		{"remote relative root", nil, "project", "remote-x", "api_bot_workspace_unavailable"},
		{"remote empty root", nil, " ", "remote-x", "api_bot_workspace_unavailable"},
		{"remote root with NUL", nil, "/srv/\x00x", "remote-x", "api_bot_workspace_unavailable"},
		{"unknown remote host", nil, "/srv/project", "remote-y", "api_bot_workspace_unavailable"},
	}
	r.hosts["remote-x"] = false
	for _, tc := range cases {
		reads = 0
		b, p := bot, project
		b.Cwd, p.Path, p.Host = tc.cwd, tc.path, tc.host
		if got := r.pre.KeyReady(ctx, b, p, runtime.StartLimits{}); got != tc.reason {
			t.Errorf("%s: reason = %q, want %q", tc.name, got, tc.reason)
		}
		if wantReads := 1; tc.reason != "" {
			if reads != 0 {
				t.Errorf("%s: key read %d times before the workspace was accepted", tc.name, reads)
			}
		} else if reads != wantReads {
			t.Errorf("%s: key reads = %d", tc.name, reads)
		}
	}
	r.sandbox.installed = false
	if got := r.pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != "api_bot_workspace_unavailable" {
		t.Fatalf("local tools without bwrap: %q", got)
	}
	project.Host, project.Path = "remote-x", "/srv/project"
	if got := r.pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != "" {
		t.Fatalf("remote tools do not need bwrap: %q", got)
	}
}

func TestSandboxNeedsTheBinaryAndAWorkingUserNamespace(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if !r.pre.SandboxAvailable(ctx) || r.sandbox.probes != 1 {
		t.Fatalf("available sandbox refused, probes=%d", r.sandbox.probes)
	}
	r.sandbox.userns = false
	if r.pre.SandboxAvailable(ctx) {
		t.Fatal("blocked user namespace accepted")
	}
	r.sandbox.installed, r.sandbox.userns, r.sandbox.probes = false, true, 0
	if r.pre.SandboxAvailable(ctx) || r.sandbox.probes != 0 {
		t.Fatalf("missing bwrap accepted or probed, probes=%d", r.sandbox.probes)
	}
}

func TestHostConnectedNeedsAKnownAndConnectedHost(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.hosts["up"], r.hosts["down"] = true, false
	if !r.pre.HostConnected(ctx, "up") || r.pre.HostConnected(ctx, "down") || r.pre.HostConnected(ctx, "unknown") {
		t.Fatal("host connectivity mismatch")
	}
}

func TestValidatedLimitsAlwaysSatisfyTheToolLimits(t *testing.T) {
	for _, tc := range []struct{ turn, command, output uint64 }{{1, 1, 1}, {3600, 300, 1_048_576}, {1800, 60, 65536}} {
		c := config.DefaultAPIBotCfg()
		c.Enabled, c.MaxTurnCostMicrousd = true, u64(1)
		c.TurnTimeoutSecs, c.CommandTimeoutSecs, c.MaxToolOutputBytes = tc.turn, tc.command, tc.output
		l, err := c.Validated(true)
		if err != nil {
			t.Fatal(err)
		}
		tl := tools.Limits{Timeout: time.Duration(l.CommandTimeoutSecs) * time.Second, OutputBytes: int(l.MaxToolOutputBytes)}
		if err := tl.Validate(); err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}

func TestBotCwd(t *testing.T) {
	project := db.Project{Path: "/project"}
	for _, tc := range []struct {
		cwd  *string
		want string
	}{{nil, "/project"}, {ptr(""), "/project"}, {ptr(" \t"), "/project"}, {ptr(" /bot "), "/bot"}} {
		if got := BotCwd(db.Bot{Cwd: tc.cwd}, project); got != tc.want {
			t.Errorf("BotCwd(%v) = %q, want %q", tc.cwd, got, tc.want)
		}
	}
}

func ptr(v string) *string { return &v }

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[Deps]("Deps"),
		redactguard.Of[Preflight]("Preflight"),
		redactguard.Exempt[Hosts]("Hosts", "interface, no data"),
		redactguard.Exempt[Sandbox]("Sandbox", "interface, no data"),
	})
}
