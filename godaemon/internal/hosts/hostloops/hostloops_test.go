package hostloops

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestNewRefusesAMissingDependency(t *testing.T) {
	t.Parallel()
	e := newEnv()
	full := e.set.d
	for i, drop := range []func(*Deps){
		func(d *Deps) { d.Hosts = nil }, func(d *Deps) { d.Detector = nil }, func(d *Deps) { d.DetectHooks = nil },
		func(d *Deps) { d.Aliases = nil }, func(d *Deps) { d.Versions = nil }, func(d *Deps) { d.Exec = nil },
	} {
		d := full
		drop(&d)
		if s, err := New(d); err == nil || s != nil {
			t.Fatalf("case %d must be refused", i)
		}
	}
	if h, err := NewHooks(nil, &fakeAfter{}); err == nil || h != nil {
		t.Fatal("hooks without events")
	}
	if h, err := NewHooks(fakeEvents{}, nil); err == nil || h != nil {
		t.Fatal("hooks without after-connect")
	}
	names := []string{}
	for _, l := range e.set.Loops() {
		names = append(names, l.Name)
	}
	if !slices.Equal(names, []string{"tools-detect", "tools-alias-poller", "host-baseline-poller", "herdr-version-poller", "remote-perms-poller"}) {
		t.Fatal(names)
	}
}

func TestDetectRequestsWaitForTheLoopAndPublishOnSuccess(t *testing.T) {
	t.Parallel()
	e := newEnv("gpu", "build")
	e.set.Detect("gpu")
	e.set.Detect("gpu")
	time.Sleep(50 * time.Millisecond)
	if len(e.rec.all()) != 0 {
		t.Fatal("nothing runs before the loop")
	}
	stop := e.start(DetectLoop)
	waitFor(t, "detect", func() bool { return slices.Contains(e.rec.all(), "baseline gpu 2026-12-10T00:00:00.000Z") })
	if got := e.rec.all(); !slices.Equal(got, []string{"detect gpu", "changed gpu", "baseline gpu 2026-12-10T00:00:00.000Z"}) {
		t.Fatalf("a queued duplicate runs once, then host_changed and the baseline follow-up: %v", got)
	}
	e.det.fail(tools.SupersededError{Host: "build"})
	e.set.Detect("build")
	waitFor(t, "superseded detect", func() bool { return slices.Contains(e.rec.all(), "detect build") })
	time.Sleep(50 * time.Millisecond)
	if slices.Contains(e.rec.all(), "changed build") {
		t.Fatal("a superseded detection publishes nothing")
	}
	e.det.fail(errors.New("ssh down"))
	e.set.Detect("missing")
	stop()
	e.set.Detect("gpu")
	time.Sleep(50 * time.Millisecond)
	if n := strings.Count(strings.Join(e.rec.all(), "|"), "detect gpu"); n != 1 {
		t.Fatalf("no detect after the loop stopped: %v", e.rec.all())
	}
}

func TestTheDetectLoopJoinsARunningDetection(t *testing.T) {
	t.Parallel()
	e := newEnv("gpu")
	e.det.block = make(chan struct{})
	stop := e.start(DetectLoop)
	e.set.Detect("gpu")
	waitFor(t, "detect started", func() bool { return slices.Contains(e.rec.all(), "detect gpu") })
	stop()
	if !slices.Contains(e.rec.all(), "detect canceled gpu") {
		t.Fatalf("the loop returns only after the running detection saw the cancel: %v", e.rec.all())
	}
}

func TestEveryLoopIsTrackedAndStopsAtShutdown(t *testing.T) {
	t.Parallel()
	e := newEnv("gpu")
	for _, l := range e.set.Loops() {
		e.start(l.Name)()
	}
}

func id(name string) tools.Identity { return tools.Identity{Name: name, Kind: "claude"} }

func TestTheAliasPollerReDetectsOnlyWhenTheAliasSetChanged(t *testing.T) {
	t.Parallel()
	e := newEnv(hosts.LocalHost, "same", "changed", "uncached", "offline")
	for _, h := range []string{"same", "changed", "offline"} {
		e.hosts.connected[h] = true
	}
	e.hosts.connected["offline"] = false
	e.hosts.connected["uncached"] = true
	e.al.cached[hosts.LocalHost] = []tools.Identity{id("cc1")}
	e.al.now[hosts.LocalHost] = []tools.Identity{id("cc1"), id("cc2")}
	e.al.cached["same"] = []tools.Identity{id("cc1")}
	e.al.now["same"] = []tools.Identity{id("cc1")}
	e.al.cached["changed"] = []tools.Identity{id("cc1")}
	e.al.now["changed"] = []tools.Identity{{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/x"}}}
	e.al.cached["offline"] = nil
	e.al.now["uncached"] = []tools.Identity{id("cc9")}
	e.set.pollAliases(context.Background())
	if got := e.rec.all(); !slices.Equal(got, []string{"poll local", "poll same", "poll changed"}) {
		t.Fatalf("uncached hosts wait for their on-connect detection and a disconnected remote is skipped: %v", got)
	}
	if got := e.set.detects.take(); !slices.Equal(got, []string{hosts.LocalHost, "changed"}) {
		t.Fatalf("re-detect only where the set changed: %v", got)
	}
}

func TestTheBaselinePollerReDetectsEveryConnectedHost(t *testing.T) {
	t.Parallel()
	e := newEnv(hosts.LocalHost, "gpu", "down")
	e.hosts.connected[hosts.LocalHost] = true
	e.hosts.connected["gpu"] = true
	e.set.recheckBaseline(context.Background())
	if got := e.set.detects.take(); !slices.Equal(got, []string{hosts.LocalHost, "gpu"}) {
		t.Fatal(got)
	}
}

func TestAHungHostProbeDoesNotDelayAHealthyHost(t *testing.T) {
	t.Parallel()
	e := newEnv("aa-herdr-hung", "zz-herdr-ok")
	e.set.d.Versions = fakeVersions{rec: e.rec, hang: map[string]bool{"aa-herdr-hung": true}}
	start := time.Now()
	e.set.RefreshVersions(context.Background())
	if got := e.rec.all(); !slices.Equal(got, []string{"refresh zz-herdr-ok herdr 0.9.2"}) {
		t.Fatalf("the healthy host refreshes and the hung one is skipped this round: %v", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("one round is bounded by the per-host budget: %v", elapsed)
	}
}

func TestAVersionRoundReturnsOnlyAfterEveryWorkerAndNeverRefreshesLate(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		budget time.Duration
		cancel bool
	}{{"shutdown", time.Hour, true}, {"budget", 50 * time.Millisecond, false}} {
		e := newEnv("gpu")
		v := fakeVersions{rec: e.rec, stuck: make(chan struct{}), release: make(chan struct{})}
		e.set.d.Versions = v
		e.set.d.VersionBudget = c.budget
		ctx, cancel := context.WithCancel(context.Background())
		returned := make(chan struct{})
		go func() {
			e.set.RefreshVersions(ctx)
			close(returned)
		}()
		<-v.stuck
		if c.cancel {
			cancel()
		} else {
			time.Sleep(3 * c.budget)
		}
		select {
		case <-returned:
			t.Fatalf("%s: the round returned while its worker was still probing", c.name)
		case <-time.After(100 * time.Millisecond):
		}
		close(v.release)
		<-returned
		cancel()
		if got := e.rec.all(); len(got) != 0 {
			t.Fatalf("%s: a probe that outlived its round must not refresh: %v", c.name, got)
		}
	}
}

func TestHostConnectedRunsTheRustOrderAndQueuesDetectAndTighten(t *testing.T) {
	t.Parallel()
	e := newEnv("gpu")
	e.hooks, _ = NewHooks(fakeEvents{e.rec}, &fakeAfter{rec: e.rec, set: e.set})
	e.hooks.Attach(e.set)
	e.hooks.HostConnected(context.Background(), "gpu")
	if got := e.rec.all(); !slices.Equal(got, []string{"reconcile", "rearm",
		"before-detect detect= tighten=", "before-tighten detect=gpu tighten=", "after-tighten detect=gpu tighten=gpu",
		"startup", "autostart gpu reconciled"}) {
		t.Fatalf("events/hook replay, then detect, then purge/shim, then tighten, then guard, all before startup and autostart: %v", got)
	}
	if !slices.Equal(e.set.detects.take(), []string{"gpu"}) || !slices.Equal(e.set.tightens.take(), []string{"gpu"}) {
		t.Fatal("connect queues one detection and one permission sweep")
	}
	f := newEnv("gpu")
	after := &fakeAfter{rec: f.rec, failRec: true}
	f.hooks, _ = NewHooks(fakeEvents{f.rec}, after)
	f.hooks.HostConnected(context.Background(), "gpu")
	if got := f.rec.all(); !slices.Equal(got, []string{"reconcile", "before-detect", "before-tighten", "after-tighten", "startup", "autostart gpu unreconciled"}) {
		t.Fatalf("a failed reconcile skips the relay rearm and tells autostart: %v", got)
	}
	f.hooks.SetLocalHerdrConnected(true)
	if !f.hooks.LocalHerdrConnected() {
		t.Fatal("local herdr state")
	}
	f.hooks.SetLocalHerdrConnected(false)
	if f.hooks.LocalHerdrConnected() {
		t.Fatal("local herdr state must follow the last report")
	}
}

func TestHostConnectedCanceledBeforeStartupBecameReadyNeverAutostarts(t *testing.T) {
	t.Parallel()
	e := newEnv("gpu")
	ctx, cancel := context.WithCancel(context.Background())
	e.hooks, _ = NewHooks(fakeEvents{e.rec}, &fakeAfter{rec: e.rec})
	e.hooks.HostConnected(ctx, "gpu")
	if got := e.rec.all(); !slices.Contains(got, "autostart gpu reconciled") {
		t.Fatalf("a live job autostarts: %v", got)
	}
	f := newEnv("gpu")
	f.hooks, _ = NewHooks(fakeEvents{f.rec}, &fakeAfter{rec: f.rec})
	cancel()
	f.hooks.HostConnected(ctx, "gpu")
	if got := f.rec.all(); !slices.Equal(got, []string{"reconcile", "rearm", "before-detect", "before-tighten", "after-tighten", "startup"}) {
		t.Fatalf("startup answered ready but the job was already canceled: no autostart: %v", got)
	}
}

func TestAHostWhoseSweepFailedStaysOwedUntilItSucceeds(t *testing.T) {
	t.Parallel()
	e := newEnv("owed")
	e.hosts.connected["owed"] = true
	e.exec.out = func(string) (ports.ExecResult, error) { return ports.ExecResult{}, errors.New("ssh: connection reset") }
	e.set.Tighten(context.Background(), "owed")
	if !slices.Equal(e.set.Owed(), []string{"owed"}) {
		t.Fatal("失敗要欠著，等週期補跑")
	}
	e.exec.out = func(string) (ports.ExecResult, error) { return ports.ExecResult{Stdout: "AM_TIGHTENED\n"}, nil }
	e.set.retryOwed(context.Background())
	if len(e.set.Owed()) != 0 {
		t.Fatal("收好了就不再欠")
	}
	e.exec.out = func(string) (ports.ExecResult, error) {
		return ports.ExecResult{Stdout: "AM_TIGHTENED\nAM_TIGHTEN_FAILED\n"}, nil
	}
	e.set.Tighten(context.Background(), "owed")
	if !slices.Equal(e.set.Owed(), []string{"owed"}) {
		t.Fatal("有一顆沒收成就還沒完")
	}
	e.exec.out = func(string) (ports.ExecResult, error) { return ports.ExecResult{ExitCode: 255, Stderr: "lost"}, nil }
	e.set.Tighten(context.Background(), "owed")
	if !slices.Equal(e.set.Owed(), []string{"owed"}) {
		t.Fatal("ssh 本身失敗（非 0）也要欠著")
	}
	before := len(e.exec.runs)
	e.hosts.connected["owed"] = false
	e.set.Tighten(context.Background(), hosts.LocalHost)
	e.set.Tighten(context.Background(), "owed")
	if len(e.exec.runs) != before || len(e.set.Owed()) != 0 {
		t.Fatal("local 與斷線的主機不跑、也不算欠")
	}
}

func TestTheOnConnectSweepRunsUnderThePermsLoop(t *testing.T) {
	t.Parallel()
	e := newEnv("gpu")
	e.hosts.connected["gpu"] = true
	e.exec.out = func(string) (ports.ExecResult, error) { return ports.ExecResult{Stdout: "AM_TIGHTENED\n"}, nil }
	e.set.TightenSoon("gpu")
	stop := e.start(PermsLoop)
	waitFor(t, "sweep", func() bool {
		e.exec.mu.Lock()
		defer e.exec.mu.Unlock()
		return len(e.exec.runs) == 1
	})
	stop()
}

func runScript(t *testing.T, home string, path string) (string, Tightened) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", TightenScript(hosts.RemoteRoot))
	cmd.Env = []string{"HOME=" + home, "PATH=" + path}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("一個 chmod 失敗不能中止整趟: %v", err)
	}
	return string(out), Count(string(out))
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestASweepTightensDirectoriesThatWereLeftWideOpen(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	bots := filepath.Join(home, hosts.RemoteRoot, "bots")
	old := filepath.Join(bots, "b-old")
	spool := filepath.Join(old, "hook-spool.jsonl")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spool, []byte("{\"payload\":\"secret\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{old, bots} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chmod(spool, 0o644)
	_, got := runScript(t, home, "/usr/bin:/bin")
	if got != (Tightened{Tightened: 1}) {
		t.Fatal(got)
	}
	if mode(t, bots) != 0o700 || mode(t, old) != 0o700 || mode(t, spool) != 0o600 {
		t.Fatal("bots 本身也收：擋住 traversal", mode(t, bots), mode(t, old), mode(t, spool))
	}
	if b, _ := os.ReadFile(spool); string(b) != "{\"payload\":\"secret\"}\n" {
		t.Fatal("只動權限")
	}
}

func writeExec(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestADirectoryWhoseChmodFailsIsReportedAsFailed(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	bad := filepath.Join(home, hosts.RemoteRoot, "bots", "b-bad")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(bad, "hook-spool.jsonl"), []byte("x\n"), 0o600)
	bin := filepath.Join(home, "bin")
	_ = os.MkdirAll(bin, 0o755)
	writeExec(t, filepath.Join(bin, "chmod"), "#!/bin/sh\necho 'chmod: Read-only file system' >&2\nexit 1\n")
	out, got := runScript(t, home, bin+":/usr/bin:/bin")
	if got != (Tightened{Failed: 1}) {
		t.Fatal(out)
	}
}

func TestABotsRootChmodFailureIsReportedAsFailed(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	old := filepath.Join(home, hosts.RemoteRoot, "bots", "b-old")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(old, "hook-spool.jsonl"), []byte("secret\n"), 0o600)
	bin := filepath.Join(home, "bin")
	_ = os.MkdirAll(bin, 0o755)
	writeExec(t, filepath.Join(bin, "chmod"), "#!/bin/sh\ncase \"$2\" in */bots) exit 1 ;; esac\nexec /bin/chmod \"$@\"\n")
	out, got := runScript(t, home, bin+":/usr/bin:/bin")
	if got != (Tightened{Failed: 1}) {
		t.Fatalf("bots 根目錄收不成也要回報失敗，讓週期補跑；輸出：%s", out)
	}
}

func TestAHostWithNoBotDirectoryIsNotAnError(t *testing.T) {
	t.Parallel()
	out, _ := runScript(t, t.TempDir(), "/usr/bin:/bin")
	if strings.TrimSpace(out) != "" {
		t.Fatal(out)
	}
}

func rustStringBody(src, start string) string {
	i := strings.Index(src, start)
	if i < 0 {
		return ""
	}
	rest := src[i+len(start):]
	rest = rest[strings.Index(rest, "\"")+1:]
	var b strings.Builder
	for j := 0; j < len(rest); j++ {
		c := rest[j]
		switch {
		case c == '"':
			return b.String()
		case c == '\\' && j+1 < len(rest):
			j++
			switch rest[j] {
			case 'n':
				b.WriteByte('\n')
			case '\n':
				for j+1 < len(rest) && (rest[j+1] == ' ' || rest[j+1] == '\t' || rest[j+1] == '\n') {
					j++
				}
			default:
				b.WriteByte(rest[j])
			}
		default:
			b.WriteByte(c)
		}
	}
	return ""
}

func TestTheTightenScriptIsTheRustScriptVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../daemon/src/remote_perms.rs")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(rustStringBody(string(src), "pub(crate) fn tighten_script(root: &str) -> String {"), "{root}", "ROOT")
	if want == "" || TightenScript("ROOT") != want {
		t.Fatalf("drifted:\n%q\n%q", TightenScript("ROOT"), want)
	}
	for _, c := range []string{"const RETRY_EVERY: std::time::Duration = std::time::Duration::from_secs(300);", `"AM_TIGHTENED" => t.tightened += 1,`, `"AM_TIGHTEN_FAILED" => t.failed += 1,`} {
		if !strings.Contains(string(src), c) {
			t.Fatalf("remote_perms.rs drifted: %s", c)
		}
	}
	version, err := os.ReadFile("../../../../daemon/src/runners/herdr_version.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"const REFRESH_EVERY: std::time::Duration = std::time::Duration::from_secs(60);", "const PROBE_BUDGET: std::time::Duration = std::time::Duration::from_secs(45);"} {
		if !strings.Contains(string(version), c) {
			t.Fatalf("herdr_version.rs drifted: %s", c)
		}
	}
	toolsSrc, err := os.ReadFile("../../../../crates/am-base/src/tools.rs")
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := os.ReadFile("../../../../crates/am-base/src/host_baseline.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(toolsSrc), "const ALIAS_POLL_EVERY: Duration = Duration::from_secs(60);") ||
		!strings.Contains(string(baseline), "pub const RECHECK_EVERY: std::time::Duration = std::time::Duration::from_secs(6 * 3600);") {
		t.Fatal("poll intervals drifted")
	}
	if AliasEvery != time.Minute || BaselineEvery != 6*time.Hour || VersionEvery != time.Minute || VersionBudget != 45*time.Second || PermsEvery != 5*time.Minute {
		t.Fatal("constants")
	}
}
