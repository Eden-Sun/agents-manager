package config_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func openTestReader(t *testing.T, body string) (*config.Reader, string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := config.OpenReader(context.Background(), p, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	return r, p
}

func TestCodexInstantInterruptIsOffUnlessConfigTurnsItOn(t *testing.T) {
	none, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if none.Codex.InstantInterrupt {
		t.Fatal("expected instant_interrupt=false by default")
	}
	on, err := config.Parse([]byte("[codex]\ninstant_interrupt = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !on.Codex.InstantInterrupt {
		t.Fatal("expected instant_interrupt=true")
	}
}

func TestDefaultHerdrSessionMatchesRust(t *testing.T) {
	def, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if def.Server.HerdrSession != "agents-manager" {
		t.Fatalf("server.herdr_session=%q, want agents-manager", def.Server.HerdrSession)
	}
	withHost, err := config.Parse([]byte("[[hosts]]\nname = \"box\"\nssh = \"box.internal\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(withHost.Hosts) != 1 || withHost.Hosts[0].HerdrSession != "agents-manager" || withHost.Hosts[0].SSHPort != 22 {
		t.Fatalf("host defaults=%+v", withHost.Hosts)
	}
}

func TestCodexStopHookIsOffUnlessExplicitlyEnabled(t *testing.T) {
	def, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if def.Codex.StopHook {
		t.Fatal("expected stop_hook=false by default")
	}
	enabled, err := config.Parse([]byte("[codex]\nstop_hook = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !enabled.Codex.StopHook || enabled.Codex.InstantInterrupt {
		t.Fatalf("unexpected codex=%+v", enabled.Codex)
	}
	disabled, err := config.Parse([]byte("[codex]\nstop_hook = false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Codex != def.Codex {
		t.Fatalf("disabled=%+v, want %+v", disabled.Codex, def.Codex)
	}
}

func TestClaudeExcludeDynamicPromptDefaultsTrue(t *testing.T) {
	empty, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !empty.Claude.ExcludeDynamicSystemPrompt {
		t.Fatal("expected exclude_dynamic_system_prompt=true by default")
	}
	off, err := config.Parse([]byte("[claude]\nexclude_dynamic_system_prompt = false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if off.Claude.ExcludeDynamicSystemPrompt {
		t.Fatal("expected exclude_dynamic_system_prompt=false")
	}
	on, err := config.Parse([]byte("[claude]\nexclude_dynamic_system_prompt = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !on.Claude.ExcludeDynamicSystemPrompt {
		t.Fatal("expected exclude_dynamic_system_prompt=true")
	}
}

func TestAgentsModelModeDefaultsAndValidation(t *testing.T) {
	def, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if def.Agents.ModelMode != "claude" {
		t.Fatalf("model_mode=%q, want claude", def.Agents.ModelMode)
	}
	cc, err := config.Parse([]byte("[agents]\nmodel_mode = \"claude_codex\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cc.Agents.ModelMode != "claude_codex" {
		t.Fatalf("model_mode=%q, want claude_codex", cc.Agents.ModelMode)
	}
	if _, err := config.Parse([]byte("[agents]\nmodel_mode = \"unknown\"\n")); err == nil {
		t.Fatal("expected error for invalid agents.model_mode")
	}
}

func TestAgentsProjectsSingleStringAndArrayAndTimeZoneDefaults(t *testing.T) {
	raw := `
[agents]
instructions_file = "~/global.md"
user_time_zone = "  "
fleet_operators = ["bot-op-1"]

[agents.projects]
"01PROJ" = ["/a.md", "  ", "/b.md"]
"my-label" = "/by-label.md"
`
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Agents.ToPort()
	if got := a.TimeZone(); got != ports.DefaultUserTimeZone {
		t.Fatalf("TimeZone=%q, want %q", got, ports.DefaultUserTimeZone)
	}
	if f, ok := a.GlobalFile(); !ok || f != "~/global.md" {
		t.Fatalf("GlobalFile=(%q,%v)", f, ok)
	}
	if got := a.ProjectFiles("01PROJ", "my-label"); !slices.Equal(got, []string{"/a.md", "/b.md"}) {
		t.Fatalf("ProjectFiles by id=%v", got)
	}
	if got := a.ProjectFiles("other-id", "my-label"); !slices.Equal(got, []string{"/by-label.md"}) {
		t.Fatalf("ProjectFiles by label=%v", got)
	}
	if !slices.Equal(a.FleetOperators, []string{"bot-op-1"}) {
		t.Fatalf("FleetOperators=%v", a.FleetOperators)
	}

	tzCfg, err := config.Parse([]byte("[agents]\nuser_time_zone = \" America/Los_Angeles \"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := tzCfg.Agents.ToPort().TimeZone(); got != "America/Los_Angeles" {
		t.Fatalf("TimeZone=%q", got)
	}

	if _, err := config.Parse([]byte("[agents.projects]\np = 123\n")); err == nil {
		t.Fatal("expected error for non-string agents.projects value")
	}
}

func TestJudgeDefaultsAndOverrides(t *testing.T) {
	def, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := ports.DefaultJudgeConfig()
	got := def.Judge.ToPort()
	if got.Enabled != false || len(got.Projects) != 0 ||
		got.KeyFile != want.KeyFile ||
		got.Endpoint != want.Endpoint ||
		got.Model != want.Model ||
		got.TimeoutMS != want.TimeoutMS ||
		got.MaxPerHour != want.MaxPerHour ||
		got.TranslateMinProbability != want.TranslateMinProbability {
		t.Fatalf("default judge=%+v, want %+v", got, want)
	}

	partial, err := config.Parse([]byte("[judge]\nenabled = true\nprojects = [\"*\", \"p1\"]\ntimeout_ms = 5000\n"))
	if err != nil {
		t.Fatal(err)
	}
	pj := partial.Judge.ToPort()
	if !pj.Enabled || !slices.Equal(pj.Projects, []string{"*", "p1"}) || pj.TimeoutMS != 5000 {
		t.Fatalf("partial judge overrides=%+v", pj)
	}
	if pj.KeyFile != want.KeyFile || pj.Endpoint != want.Endpoint || pj.Model != want.Model || pj.MaxPerHour != want.MaxPerHour || pj.TranslateMinProbability != want.TranslateMinProbability {
		t.Fatalf("partial judge lost defaults: %+v", pj)
	}
}

func TestAgentsSectionEditedOnDiskIsPickedUpWithoutRestart(t *testing.T) {
	ctx := context.Background()
	r, p := openTestReader(t, "[agents]\ninstructions_file = \"~/old.md\"\n")
	if r.Path() != p {
		t.Fatalf("Path=%q, want %q", r.Path(), p)
	}
	a, err := r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/old.md" {
		t.Fatalf("initial=%+v err=%v", a, err)
	}

	if err := os.WriteFile(p, []byte("[agents]\ninstructions_file = \"~/new.md\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t1 := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(p, t1, t1); err != nil {
		t.Fatal(err)
	}
	a, err = r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/new.md" {
		t.Fatalf("after edit=%+v err=%v", a, err)
	}

	if err := os.WriteFile(p, []byte("[agents\ninstructions_file = "), 0o600); err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(5 * time.Second)
	if err := os.Chtimes(p, t2, t2); err != nil {
		t.Fatal(err)
	}
	a, err = r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/new.md" {
		t.Fatalf("bad file must keep old value, got=%+v err=%v", a, err)
	}
}

func TestSameMtimeAgentsEditIsPickedUpFromContent(t *testing.T) {
	ctx := context.Background()
	r, p := openTestReader(t, "[agents]\ninstructions_file = \"~/old.md\"\n")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	orig := st.ModTime()
	if err := os.WriteFile(p, []byte("[agents]\ninstructions_file = \"~/new.md\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, orig, orig); err != nil {
		t.Fatal(err)
	}
	a, err := r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/new.md" {
		t.Fatalf("same-mtime edit=%+v err=%v", a, err)
	}
}

func TestFixedAgentsFileIsReloadedAfterBadSameMtimeSave(t *testing.T) {
	ctx := context.Background()
	r, p := openTestReader(t, "[agents]\ninstructions_file = \"~/old.md\"\n")
	sameMtime := time.Now().Add(120 * time.Second)

	if err := os.WriteFile(p, []byte("[agents\ninstructions_file = \"~/bad.md\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, sameMtime, sameMtime); err != nil {
		t.Fatal(err)
	}
	a, err := r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/old.md" {
		t.Fatalf("bad file=%+v err=%v", a, err)
	}

	if err := os.WriteFile(p, []byte("[agents]\ninstructions_file = \"~/new.md\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, sameMtime, sameMtime); err != nil {
		t.Fatal(err)
	}
	a, err = r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/new.md" {
		t.Fatalf("fixed file=%+v err=%v", a, err)
	}
}

func TestBlankConfigReadMidWriteKeepsPreviousHotSections(t *testing.T) {
	ctx := context.Background()
	r, p := openTestReader(t, "[agents]\ninstructions_file = \"~/old.md\"\n")
	if err := os.WriteFile(p, []byte(" \n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bumped := time.Now().Add(30 * time.Second)
	if err := os.Chtimes(p, bumped, bumped); err != nil {
		t.Fatal(err)
	}
	a, err := r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/old.md" {
		t.Fatalf("blank file must keep old agents, got=%+v err=%v", a, err)
	}
}

func TestDanglingSymlinkedConfigIsRefused(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "config.toml")
	missingTarget := filepath.Join(dir, "missing-target.toml")
	if err := os.Symlink(missingTarget, link); err != nil {
		t.Fatal(err)
	}
	if _, err := config.OpenReader(context.Background(), link, localfs.New()); err == nil {
		t.Fatal("dangling symlink must be refused")
	}
	if _, err := os.Stat(missingTarget); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing target must not be created, err=%v", err)
	}
}

func TestReaderMissingFileReturnsDefaultsWithoutCreatingFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	r, err := config.OpenReaderFromDataDir(ctx, dir, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read-only reader must not create config.toml, err=%v", err)
	}
	snap, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.TimeZone != ports.DefaultUserTimeZone || !snap.ExcludeDynamicPrompt || snap.Codex.StopHook || !reflect.DeepEqual(snap.Judge, ports.DefaultJudgeConfig()) {
		t.Fatalf("unexpected default snapshot: %+v", snap)
	}
	if err := os.WriteFile(p, []byte("[agents]\ninstructions_file = \"~/later.md\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/later.md" {
		t.Fatalf("file created later should hot-reload, got=%+v err=%v", a, err)
	}
}

func TestReaderAgentsFreshOnlyHotReloadsAgentsSection(t *testing.T) {
	ctx := context.Background()
	r, p := openTestReader(t, "[agents]\ninstructions_file = \"~/a.md\"\n[codex]\nstop_hook = false\n[judge]\nenabled = false\n")
	if err := os.WriteFile(p, []byte("[agents]\ninstructions_file = \"~/b.md\"\n[updates]\nauto = [\"codex\"]\n[codex]\nstop_hook = true\n[judge]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := r.AgentsFresh(ctx)
	if err != nil || a.InstructionsFile != "~/b.md" {
		t.Fatalf("agents_fresh=%+v err=%v", a, err)
	}
	snap, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Agents.InstructionsFile != "~/b.md" || !snap.AutoUpdate {
		t.Fatalf("snapshot hot sections not updated: agents=%+v auto_update=%v", snap.Agents, snap.AutoUpdate)
	}
	if snap.Codex.StopHook || snap.Judge.Enabled {
		t.Fatalf("non-hot sections must stay at boot values: codex=%+v judge=%+v", snap.Codex, snap.Judge)
	}
}

func TestReaderIdentityHostlessFallbackAndHostLookup(t *testing.T) {
	ctx := context.Background()
	raw := `
[[identities]]
name = "shared"
kind = "claude"
[identities.env]
CLAUDE_CONFIG_DIR = "~/.claude-shared"

[[identities]]
name = "shared"
kind = "claude"
host = "local"
[identities.env]
CLAUDE_CONFIG_DIR = "~/.claude-local"

[[identities]]
name = "shared"
kind = "claude"
host = "box"
[identities.env]
CLAUDE_CONFIG_DIR = "~/.claude-box"

[[hosts]]
name = "box"
ssh = "box.internal"
shared_session = true
`
	r, _ := openTestReader(t, raw)
	if r.PortMode() != ports.ModeLive {
		t.Fatalf("PortMode=%q, want live", r.PortMode())
	}
	localID, err := r.Identity(ctx, "local", "shared")
	if err != nil || localID == nil || localID.Env["CLAUDE_CONFIG_DIR"] != "~/.claude-local" {
		t.Fatalf("explicit local must win over hostless: local identity=%+v err=%v", localID, err)
	}
	localID.Env["CLAUDE_CONFIG_DIR"] = "mutated"
	localID2, _ := r.Identity(ctx, "local", "shared")
	if localID2.Env["CLAUDE_CONFIG_DIR"] != "~/.claude-local" {
		t.Fatal("identity env must be deep-copied")
	}

	boxID, err := r.Identity(ctx, "box", "shared")
	if err != nil || boxID == nil || boxID.Env["CLAUDE_CONFIG_DIR"] != "~/.claude-box" {
		t.Fatalf("box identity=%+v err=%v", boxID, err)
	}
	otherRemoteID, err := r.Identity(ctx, "other", "shared")
	if err != nil || otherRemoteID == nil || otherRemoteID.Env["CLAUDE_CONFIG_DIR"] != "~/.claude-shared" {
		t.Fatalf("hostless fallback identity=%+v err=%v", otherRemoteID, err)
	}
	h, err := r.Host(ctx, "box")
	if err != nil || h == nil || h.SSH != "box.internal" || !h.SharedSession {
		t.Fatalf("host=%+v err=%v", h, err)
	}
}

func TestReaderContextCanceledAndConcurrentReads(t *testing.T) {
	r, p := openTestReader(t, "[agents]\ninstructions_file = \"~/init.md\"\n[judge]\nprojects = [\"p1\"]\n")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Snapshot(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot canceled err=%v", err)
	}
	if _, err := r.AgentsFresh(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("AgentsFresh canceled err=%v", err)
	}
	if _, err := r.Identity(canceled, "local", "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Identity canceled err=%v", err)
	}
	if _, err := r.Host(canceled, "box"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Host canceled err=%v", err)
	}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := context.Background()
			for j := range 25 {
				if idx == 0 && j%5 == 0 {
					_ = os.WriteFile(p, []byte("[agents]\ninstructions_file = \"~/concurrent.md\"\n"), 0o600)
				}
				if _, err := r.AgentsFresh(ctx); err != nil {
					t.Errorf("AgentsFresh: %v", err)
				}
				if _, err := r.Snapshot(ctx); err != nil {
					t.Errorf("Snapshot: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
}
