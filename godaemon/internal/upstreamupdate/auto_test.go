package upstreamupdate

import (
	"context"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type fakeInstaller struct {
	mu       sync.Mutex
	calls    []string
	cliErr   error
	agyErr   error
	grokErr  error
	detected string
	during   func()
}

func (f *fakeInstaller) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeInstaller) CLIUpdate(_ context.Context, host, kind, target string) (string, error) {
	f.note("cli:" + host + ":" + kind + ":" + target)
	return "u1", f.cliErr
}

func (f *fakeInstaller) AgyInstall(_ context.Context, host string) (string, error) {
	f.note("agy:" + host)
	return "1.4.5", f.agyErr
}

func (f *fakeInstaller) GrokUpdate(_ context.Context, fence ports.HostFence) error {
	f.note("grok:" + fence.HostID)
	if f.during != nil {
		f.during()
	}
	return f.grokErr
}

func (f *fakeInstaller) DetectVersion(_ context.Context, fence ports.HostFence, kind string) (string, bool) {
	f.note("detect:" + fence.HostID + ":" + kind)
	return f.detected, f.detected != ""
}

type runnerEnv struct {
	*liveEnv
	t       *testing.T
	mu      sync.Mutex
	events  []map[string]any
	kicked  []string
	auto    []string
	install *fakeInstaller
	gen     map[string]uint64
	r       *Runner
}

func (e *runnerEnv) fence(_ context.Context, host string) (ports.HostFence, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return ports.HostFence{HostID: host, Generation: e.gen[host]}, true
}

func (e *runnerEnv) reconnect(host string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gen[host]++
}

func (e *runnerEnv) installs() {
	ctx := context.Background()
	e.r.runAutoInstalls(ctx, e.auto, e.r.fences(ctx))
}

func (e *runnerEnv) emit(_ context.Context, kind string, payload map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if kind != EventKind {
		e.t.Errorf("event kind = %s", kind)
	}
	e.events = append(e.events, payload)
}

func (e *runnerEnv) failures() []map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []map[string]any
	for _, ev := range e.events {
		if ev["error_kind"] == "auto_update" {
			out = append(out, ev)
		}
	}
	return out
}

func newRunnerEnv(t *testing.T) *runnerEnv {
	e := &runnerEnv{liveEnv: newLiveEnv(t, ""), t: t, install: &fakeInstaller{}, gen: map[string]uint64{}}
	dir := t.TempDir()
	e.live.HostNames = func(context.Context) []string { return []string{"local"} }
	e.live.AgyLatest = func(context.Context) (string, error) { return "1.4.5", nil }
	e.live.InstalledVersion = func(_ context.Context, _, kind string) (string, error) {
		e.liveEnv.mu.Lock()
		defer e.liveEnv.mu.Unlock()
		v, ok := e.bodies["disk:"+kind]
		if !ok {
			return "", errors.New("讀不到版本")
		}
		return v, nil
	}
	installed := tools.ToolInfo{Installed: true, LoggedIn: bp(true)}
	e.tools["local"] = tools.HostTools{
		Tools:    map[string]tools.ToolInfo{"claude": installed, "codex": installed, "grok": installed, "agy": installed, "muse": installed},
		HerdrCLI: sp("herdr 0.9.2"),
	}
	e.bodies[NpmClaudeLatest] = `{"version":"2.1.283"}`
	e.bodies[GrokStableURL] = "1.0.47\n"
	e.bodies[HerdrReleasesAPI] = `[{"tag_name":"v0.9.3","prerelease":false,"draft":false,"body":"x"}]`
	e.bodies[muse.ChannelURL] = `{"version":"1.4.28-R1"}`
	e.bodies["disk:claude"] = "2.1.281 (Claude Code)"
	e.bodies["disk:codex"] = "codex-cli 0.156.1"
	e.bodies["disk:grok"] = "grok 1.0.46 (abc)"
	e.bodies["disk:agy"] = "1.4.2"
	e.bodies["disk:muse"] = "1.4.27"
	r, err := NewRunner(&Runner{
		Watch:        &Watch{},
		Emit:         e.emit,
		Live:         e.live,
		Last:         FileLast{FS: localfs.New(), Path: LastPath(dir)},
		Attempts:     Attempts{FS: localfs.New(), Path: AttemptsPath(dir)},
		Installer:    e.install,
		AutoKinds:    func(context.Context) []string { return e.auto },
		KindDisabled: e.live.KindDisabled,
		KickDetected: func(_ context.Context, ev map[string]any) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.kicked = append(e.kicked, fmt.Sprint(ev["kind"]))
		},
		Fence: e.fence,
		IsCurrent: func(ctx context.Context, f ports.HostFence) bool {
			cur, _ := e.fence(ctx, f.HostID)
			return cur.SameAuthority(f)
		},
		Lifetime: context.Background(),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.r = r
	return e
}

func TestNothingIsInstalledUnlessTheKindIsSetToAutoUpdate(t *testing.T) {
	t.Parallel()
	e := newRunnerEnv(t)
	evs := e.r.TickAndAutoInstall(context.Background())
	if len(evs) != len(Kinds) {
		t.Fatalf("every kind publishes its first snapshot: %d", len(evs))
	}
	if len(e.install.calls) != 0 {
		t.Fatalf("no kind is on auto update: %v", e.install.calls)
	}
	if !reflect.DeepEqual(e.kicked, []string{"claude", "codex", "herdr", "grok", "agy", "muse"}) {
		t.Fatalf("every emitted event is handed to the changelog translation: %v", e.kicked)
	}
	for _, ev := range evs {
		if ev["notify"] != "update" {
			t.Errorf("%v must notify", ev["kind"])
		}
	}
}

func TestAutoUpdateInstallsEachBehindHostOncePerTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.auto = []string{"claude", "codex", "agy", "grok", "herdr", "muse"}
	e.install.detected = "1.0.47"
	e.r.TickAndAutoInstall(ctx)
	want := []string{"cli:local:claude:2.1.283", "cli:local:codex:0.157.0", "grok:local", "detect:local:grok", "agy:local", "cli:local:muse:1.4.28"}
	if !reflect.DeepEqual(e.install.calls, want) {
		t.Fatalf("installs = %v\nwant %v", e.install.calls, want)
	}
	for kind, v := range map[string]string{"grok": "1.0.47", "agy": "1.4.5"} {
		s, _ := e.r.Watch.status(kind)
		if s.HasUpdate || val(s.Hosts[0].InstalledVersion) != v {
			t.Errorf("%s must be corrected in the snapshot right after its install: %+v", kind, s)
		}
	}
	if len(e.failures()) != 0 {
		t.Fatalf("%v", e.failures())
	}
	e.r.TickAndAutoInstall(ctx)
	if len(e.install.calls) != len(want)+0 {
		t.Fatalf("the same target is attempted once: %v", e.install.calls)
	}
	e.r.Attempts.Clear(ctx, "local", "codex")
	e.r.TickAndAutoInstall(ctx)
	if got := e.install.calls[len(e.install.calls)-1]; got != "cli:local:codex:0.157.0" || len(e.install.calls) != len(want)+1 {
		t.Fatalf("a cleared attempt is tried again: %v", e.install.calls)
	}
}

func TestAutoUpdateSkipsIdleDisabledAndUpToDateHosts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.auto = []string{"claude", "codex", "grok"}
	e.liveEnv.mu.Lock()
	e.bodies["disk:claude"] = "2.1.283 (Claude Code)"
	ht := e.tools["local"]
	ht.Tools["codex"] = tools.ToolInfo{Installed: true, LoggedIn: bp(false)}
	e.liveEnv.mu.Unlock()
	e.r.TickAndAutoInstall(ctx)
	if !reflect.DeepEqual(e.install.calls, []string{"grok:local", "detect:local:grok"}) {
		t.Fatalf("claude is current and codex is idle, only grok installs: %v", e.install.calls)
	}
	e.install.calls = nil
	e.r.Attempts.Clear(ctx, "local", "grok")
	e.liveEnv.mu.Lock()
	e.disabled["local:grok"] = true
	e.liveEnv.mu.Unlock()
	e.installs()
	if len(e.install.calls) != 0 {
		t.Fatalf("a disabled kind is never installed: %v", e.install.calls)
	}
}

func TestAutoUpdateLeavesAnIdleBehindHostAloneWhileAnotherHostIsInUse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.auto = []string{"codex"}
	e.r.Live.HostNames = func(context.Context) []string { return []string{"local", "far"} }
	e.liveEnv.mu.Lock()
	e.tools["far"] = tools.HostTools{Tools: map[string]tools.ToolInfo{"codex": {Installed: true, LoggedIn: bp(false)}}}
	e.liveEnv.mu.Unlock()
	e.r.TickAndAutoInstall(ctx)
	s, _ := e.r.Watch.status("codex")
	var far *HostDisk
	for i := range s.Hosts {
		if s.Hosts[i].Host == "far" {
			far = &s.Hosts[i]
		}
	}
	if !s.HasUpdate || far == nil || !far.Behind || far.InUse {
		t.Fatalf("far must be behind but idle while local is behind and in use: %+v", s)
	}
	if !reflect.DeepEqual(e.install.calls, []string{"cli:local:codex:0.157.0"}) {
		t.Fatalf("only the host in use is updated: %v", e.install.calls)
	}
}

func TestAFailedAutoInstallIsAnnouncedAndABusyOneIsNot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.auto = []string{"claude", "agy", "grok"}
	e.install.cliErr = errors.New("npm exit 1")
	e.install.agyErr = ErrInstallBusy
	e.install.grokErr = errors.New("exit exit status: 1：no network")
	e.r.TickAndAutoInstall(ctx)
	fails := e.failures()
	if len(fails) != 2 {
		t.Fatalf("claude and grok failed, agy was only busy: %v", fails)
	}
	want := map[string]any{
		"kind": "claude", "host": "local", "has_update": true, "notify": "error",
		"error_kind": "auto_update", "text": "local 的 claude 自動安裝失敗：npm exit 1", "auto_update": true,
	}
	if !reflect.DeepEqual(fails[0], want) {
		t.Fatalf("failure event = %v", fails[0])
	}
	if fails[1]["text"] != "local 的 grok 自動安裝失敗：exit exit status: 1：no network" {
		t.Fatalf("%v", fails[1])
	}
	for _, c := range e.install.calls {
		if strings.HasPrefix(c, "detect:") {
			t.Fatalf("a failed grok update must not probe the version: %v", e.install.calls)
		}
	}
	e.install.cliErr = fmt.Errorf("wrapped: %w", ErrInstallBusy)
	e.r.Attempts.Clear(ctx, "local", "claude")
	e.installs()
	if len(e.failures()) != 2 {
		t.Fatalf("a busy cli update is skipped silently: %v", e.failures())
	}
}

func TestRefreshNowRecomputesFromTheCachedUpstreamWithoutFetching(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.r.TickAndAutoInstall(ctx)
	e.liveEnv.mu.Lock()
	fetched := len(e.fetched)
	e.bodies["disk:codex"] = "codex-cli 0.157.0"
	e.liveEnv.mu.Unlock()
	e.kicked = nil
	e.r.RefreshNow(ctx)
	if len(e.fetched) != fetched {
		t.Fatalf("a refresh must not fetch upstream again: %v", e.fetched[fetched:])
	}
	if !reflect.DeepEqual(e.kicked, []string{"codex"}) {
		t.Fatalf("only the kind whose snapshot changed is announced: %v", e.kicked)
	}
	if s, _ := e.r.Watch.status("codex"); s.HasUpdate {
		t.Fatalf("%+v", s)
	}
	items, _ := e.r.Items()["items"].([]any)
	if len(items) != len(Kinds) {
		t.Fatalf("items = %d", len(items))
	}
	if empty := (&Runner{Watch: &Watch{}}).Items(); !reflect.DeepEqual(empty, map[string]any{"items": []any{}}) {
		t.Fatalf("before the first round the list is empty, not null: %v", empty)
	}
}

func TestRunnerWaitsForTheFirstDelayAndStopsWithItsContext(t *testing.T) {
	t.Parallel()
	e := newRunnerEnv(t)
	if e.r.first != FirstTick || e.r.every != Sweep {
		t.Fatalf("periods = %v, %v", e.r.first, e.r.every)
	}
	if _, err := NewRunner(&Runner{Watch: &Watch{}}); err == nil {
		t.Fatal("a runner without its dependencies must be refused")
	}
	e.r.first, e.r.every = 20*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.r.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(e.r.Watch.Snapshot()) != len(Kinds) {
		if time.Now().After(deadline) {
			t.Fatal("the first round never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the runner must stop with its context")
	}
}

func TestGrokUpdateRunsTheOfficialCommandAndReportsHowItFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	local, far := ports.HostFence{HostID: "local"}, ports.HostFence{HostID: "far"}
	var scripts []string
	res, execErr := ports.ExecResult{}, error(nil)
	g := GrokExec{Exec: func(c context.Context, fence ports.HostFence, script string) (ports.ExecResult, error) {
		scripts = append(scripts, fence.HostID+"|"+script)
		if _, ok := c.Deadline(); !ok {
			t.Error("the update must carry a deadline")
		}
		return res, execErr
	}}
	if err := g.Update(ctx, local, true); err != nil {
		t.Fatal(err)
	}
	if err := g.Update(ctx, far, false); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(scripts, []string{"local|exec 2>&1\ngrok update", "far|grok update"}) {
		t.Fatalf("%q", scripts)
	}
	res = ports.ExecResult{ExitCode: 1, Stderr: " no network \n"}
	if err := g.Update(ctx, local, true); err == nil || err.Error() != "exit exit status: 1：no network" {
		t.Fatalf("%v", err)
	}
	res, execErr = ports.ExecResult{}, context.DeadlineExceeded
	if err := g.Update(ctx, local, true); err == nil || err.Error() != "超過 300 秒逾時" {
		t.Fatalf("%v", err)
	}
	execErr = errors.New("主機不存在或連線中斷")
	if err := g.Update(ctx, far, false); err == nil || err.Error() != "主機不存在或連線中斷" {
		t.Fatalf("%v", err)
	}
	if filepath.Base(AttemptsPath("/d")) != AttemptsFile {
		t.Fatal(AttemptsPath("/d"))
	}
}
