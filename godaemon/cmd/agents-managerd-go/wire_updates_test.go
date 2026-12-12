package main

import (
	"context"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

type execStub struct {
	ports.HostExecPort
	mu      sync.Mutex
	scripts []string
	res     ports.ExecResult
}

func (e *execStub) Exec(_ context.Context, f ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.scripts = append(e.scripts, f.HostID+"|"+script)
	return e.res, nil
}

func farHost(t *testing.T, c *core, connected bool) (*execStub, ports.HostFence) {
	t.Helper()
	fillEventInputs(t, c)
	c.hosts.auth.Apply([]hosts.HostCfg{{Name: "far", SSH: "far-alias", RemotePath: "/opt/tools"}})
	exec := &execStub{}
	c.rt.HostExec = exec
	c.events.in.Hosts = func(context.Context) []events.TitleHost {
		return []events.TitleHost{{Name: "local", Local: true}, {Name: "far", Connected: connected}}
	}
	c.events.in.HostFence = func(ctx context.Context, host string) (ports.HostFence, bool) {
		f, err := c.hosts.auth.Fence(ctx, host)
		if err != nil || f == nil {
			return ports.HostFence{}, false
		}
		return *f, true
	}
	f, ok := c.events.in.HostFence(testCtx(t), "far")
	if !ok {
		t.Fatal("far must have a fence")
	}
	return exec, f
}

func TestARemoteCommandGetsTheHostPathAndItsExitCodeCounts(t *testing.T) {
	c := shadowCore(t, nil)
	exec, _ := farHost(t, c, true)
	ctx := testCtx(t)
	exec.res = ports.ExecResult{Stdout: "AM_VER=grok 1.0.46\n", Stderr: "banner"}
	if v, err := c.installedVersion(ctx, "far", "grok"); err != nil || v != "1.0.46" {
		t.Fatalf("%q, %v", v, err)
	}
	if !strings.HasPrefix(exec.scripts[0], "far|"+hosts.RemotePathPrefix("/opt/tools")) {
		t.Fatalf("a remote command needs the host's PATH: %q", exec.scripts[0])
	}
	if out, err := c.hostScript(ctx, "far", "true"); err != nil || strings.Contains(out, "banner") {
		t.Fatalf("a remote probe reads stdout only, as ssh_exec does: %q %v", out, err)
	}
	if out, err := c.hostScript(ctx, "local", "true"); err != nil || !strings.Contains(out, "banner") || exec.scripts[len(exec.scripts)-1] != "local|true" {
		t.Fatalf("a local probe reads both streams and no PATH prefix: %q %v", out, err)
	}
	exec.res = ports.ExecResult{Stdout: "AM_VER=grok 1.0.46\n", Stderr: "gone", ExitCode: 255}
	if _, err := c.hostScript(ctx, "far", "true"); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("a failed ssh is an error, not an empty answer: %v", err)
	}
	if _, err := c.installedVersion(ctx, "far", "grok"); err == nil {
		t.Fatal("a failed ssh has no version")
	}
}

func TestADisconnectedHostIsNotProbedForItsVersion(t *testing.T) {
	c := shadowCore(t, nil)
	exec, _ := farHost(t, c, false)
	if _, err := c.installedVersion(testCtx(t), "far", "grok"); err == nil || !strings.Contains(err.Error(), "未連線") {
		t.Fatalf("%v", err)
	}
	if len(exec.scripts) != 0 {
		t.Fatalf("%v", exec.scripts)
	}
}

func TestShadowNeverInstallsEvenWithEveryKindOnAutoUpdate(t *testing.T) {
	c := shadowCore(t, nil)
	c.events.runtime = nil
	c.loops = slices.DeleteFunc(c.loops, func(l loop) bool { return knownLoops[l.name] == "W8" })
	stub := wireEveryEventInput(t, c)
	ctx := testCtx(t)
	rt := c.events.runtime
	if !rt.upstream.Shadow {
		t.Fatal("a replay core must build the runner in shadow mode")
	}
	idle := false
	rt.upstream.AutoKinds = func(context.Context) []string { return upstreamupdate.Kinds[:] }
	latest, behind := "9.9.9", "1.0.0"
	for _, kind := range upstreamupdate.Kinds {
		rt.upstream.Watch.SetSnapshot(upstreamupdate.Status{
			Kind: kind, LatestVersion: &latest, TargetVersion: &latest, HasUpdate: true,
			Hosts: []upstreamupdate.HostDisk{{Host: "local", InstalledVersion: &behind, Behind: true, InUse: true}},
		})
	}
	c.events.in.HostTools = func(string) (tools.HostTools, bool) {
		out := map[string]tools.ToolInfo{}
		for _, kind := range upstreamupdate.Kinds {
			out[kind] = tools.ToolInfo{Installed: true, LoggedIn: &idle}
		}
		return tools.HostTools{Tools: out}, true
	}
	rt.upstream.Live.Tools = c.events.in.HostTools
	rt.upstream.TickAndAutoInstall(ctx)
	u := upstreamInstaller{c}
	if _, err := u.CLIUpdate(ctx, "local", "codex", latest); err == nil {
		t.Error("cli update must be refused")
	}
	if _, err := u.AgyInstall(ctx, "local"); err == nil {
		t.Error("agy install must be refused")
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.installs) != 0 {
		t.Fatalf("no installer may be reached in shadow mode: %v", stub.installs)
	}
}

type screenStub struct {
	ports.RunPaneReader
	text string
}

func (s screenStub) ReadRunPane(context.Context, ports.BotID, *ports.SessionID, string, ports.PaneReadSource, uint32) (*string, error) {
	return &s.text, nil
}

func sweepCore(t *testing.T, screen string) *core {
	t.Helper()
	c := shadowCore(t, nil)
	seedRunningBot(t, c)
	observe, retainRuns, retainBots := c.events.in.ObserveRunScreen, c.events.in.RetainRunState, c.events.in.RetainBotState
	wireStatusInputs(t, c)
	fillEventInputs(t, c)
	c.events.in.ObserveRunScreen, c.events.in.RetainRunState, c.events.in.RetainBotState = observe, retainRuns, retainBots
	c.events.runtime = nil
	c.loops = slices.DeleteFunc(c.loops, func(l loop) bool { return knownLoops[l.name] == "W8" })
	if err := wireEvents(c); err != nil {
		t.Fatal(err)
	}
	c.rt.RunPaneReader = screenStub{text: screen}
	return c
}

func TestTheUpdateWatcherFeedsTheLiveObserver(t *testing.T) {
	c := sweepCore(t, "❯ /model sonnet\n  ⎿  Set model to Sonnet 5.5 and saved as your default for new sessions\n")
	ctx := testCtx(t)
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE bots SET managed_by='child' WHERE id='b1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.events.runtime.updates.Round(ctx)
	if r := activeRun(t, c, "r1"); r.RuntimeModel == nil || *r.RuntimeModel != "claude-sonnet-5-5" {
		t.Fatalf("one round must hand the screen to livesweep: %+v", r.RuntimeModel)
	}
}

func TestARoundForgetsTheRunsThatEnded(t *testing.T) {
	c := sweepCore(t, "")
	ctx := testCtx(t)
	now := time.Now()
	for _, run := range []string{"r1", "gone"} {
		c.bgCounts.Record(run, 2)
		c.lcObs.compacting.Begin(run, now)
		c.lcTurn.ledger.OnStatuslineReceived(run, "2026-10-04T11:05:00.000Z")
	}
	c.events.runtime.updates.Round(ctx)
	if _, ok := c.bgCounts.Known("gone"); ok {
		t.Error("background counts of an ended run must go")
	}
	_, gone := c.lcObs.compacting.SinceAt("gone", now)
	_, kept := c.lcObs.compacting.SinceAt("r1", now)
	if gone || !kept {
		t.Error("only the ended run loses its compacting mark")
	}
	if c.lcTurn.ledger.StatuslineReceivedAt("gone") != nil || c.lcTurn.ledger.StatuslineReceivedAt("r1") == nil {
		t.Error("only the ended run loses its cache clock")
	}
}

func TestLivesweepSharesTheCompactionLedgerWithTheHooks(t *testing.T) {
	c := shadowCore(t, nil)
	if c.livesweep.observer.AgyLive.Compactions != c.lcObs.agyCompactions {
		t.Fatal("the PostCompact hook reads the token count the screen sweep recorded")
	}
}

func TestEveryRustSweepStepIsKnown(t *testing.T) {
	raw, err := os.ReadFile("../../../daemon/src/runners/update_watch.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	body := src[strings.Index(src, "async fn prune_process_state"):strings.Index(src, "let observation_fence;")]
	var steps []string
	for _, m := range regexp.MustCompile(`([a-z_0-9]+::(?:retain_[a-z_]+|observe[a-z_]*|sync_runtime|refresh_codex))\(`).FindAllStringSubmatch(body, -1) {
		if !slices.Contains(steps, m[1]) {
			steps = append(steps, m[1])
		}
	}
	slices.Sort(steps)
	wired := []string{
		"agy_live::retain_runs", "agy_live::sync_runtime", "background_jobs::observe", "background_jobs::retain_runs",
		"cache_clock::retain_runs", "claude_live::observe", "claude_live::retain_runs", "codex_update::retain_runs",
		"compacting::retain_runs", "grok_live::sync_runtime", "prompt_cache::retain_runs", "app_ports_p12::retain_pane_typed",
		"app_ports_p12::retain_bot_state", "child_alerts::retain_bots", "pane_identity::retain_bots",
		"prompt_suggestion::retain_runs", "prompt_suggestion::observe_sweep", "codex_live::sync_runtime", "prompt_cache::refresh_codex",
		"codex_model_migration::retain_runs", "blocked_reason::retain_runs", "tui_prompts::retain_survey_runs",
	}
	want := slices.Sorted(slices.Values(wired))
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("Rust sweep steps changed:\n got %v\nwant %v", steps, want)
	}
}

func TestTheFourUpdateLoopsAreKnownAndRestartable(t *testing.T) {
	c := shadowCore(t, nil)
	c.events.runtime = nil
	c.loops = slices.DeleteFunc(c.loops, func(l loop) bool { return knownLoops[l.name] == "W8" })
	wireEveryEventInput(t, c)
	for _, name := range []string{"title-poller", "claude-session-watch", "upstream-update", "update-watcher"} {
		i := slices.IndexFunc(c.loops, func(l loop) bool { return l.name == name })
		if i < 0 || !c.loops[i].restartable || knownLoops[name] == "" {
			t.Errorf("%s must be registered, known and restartable", name)
		}
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}
