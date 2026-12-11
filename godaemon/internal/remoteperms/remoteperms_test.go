package remoteperms

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func runScript(t *testing.T, home, path string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", Script(hosts.RemoteRoot))
	cmd.Env = []string{"HOME=" + home, "PATH=" + path}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("one chmod failure never fails the whole sweep: %v", err)
	}
	return string(out)
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func fakeChmod(t *testing.T, home, body string) string {
	t.Helper()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "chmod"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin + ":/usr/bin:/bin"
}

func TestASweepTightensDirectoriesThatWereLeftWideOpen(t *testing.T) {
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
	for p, m := range map[string]os.FileMode{spool: 0o644, old: 0o755, bots: 0o755} {
		if err := os.Chmod(p, m); err != nil {
			t.Fatal(err)
		}
	}
	if got := Count(runScript(t, home, "/usr/bin:/bin")); got != (Tightened{Tightened: 1}) {
		t.Fatalf("count = %+v", got)
	}
	if modeOf(t, bots) != 0o700 || modeOf(t, old) != 0o700 || modeOf(t, spool) != 0o600 {
		t.Fatalf("modes %o %o %o", modeOf(t, bots), modeOf(t, old), modeOf(t, spool))
	}
	if raw, _ := os.ReadFile(spool); string(raw) != "{\"payload\":\"secret\"}\n" {
		t.Fatal("only permissions change")
	}
}

func TestADirectoryWhoseChmodFailsIsReportedAsFailed(t *testing.T) {
	home := t.TempDir()
	bad := filepath.Join(home, hosts.RemoteRoot, "bots", "b-bad")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "hook-spool.jsonl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := fakeChmod(t, home, "#!/bin/sh\necho 'chmod: Read-only file system' >&2\nexit 1\n")
	if got := Count(runScript(t, home, path)); got != (Tightened{Failed: 1}) {
		t.Fatalf("count = %+v", got)
	}
}

func TestABotsRootChmodFailureIsReportedAsFailed(t *testing.T) {
	home := t.TempDir()
	old := filepath.Join(home, hosts.RemoteRoot, "bots", "b-old")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "hook-spool.jsonl"), []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := fakeChmod(t, home, "#!/bin/sh\ncase \"$2\" in */bots) exit 1 ;; esac\nexec /bin/chmod \"$@\"\n")
	if got := Count(runScript(t, home, path)); got != (Tightened{Failed: 1}) {
		t.Fatalf("a bots root that stays open is a failure so the retry runs: %+v", got)
	}
}

func TestAHostWithNoBotDirectoryIsNotAnError(t *testing.T) {
	if out := runScript(t, t.TempDir(), "/usr/bin:/bin"); strings.TrimSpace(out) != "" {
		t.Fatalf("out = %q", out)
	}
}

type fakeHosts struct{ local, connected, missing bool }

func (h fakeHosts) Fence(_ context.Context, host string) (ports.HostFence, bool, bool, bool) {
	return ports.HostFence{HostID: ports.HostID(host), Generation: 1}, h.local, h.connected, !h.missing
}

type fakeExec struct {
	ports.HostExecPort
	calls  int
	res    ports.ExecResult
	err    error
	cmd    string
	budget time.Duration
	ran    chan struct{}
}

func (f *fakeExec) PortMode() ports.Mode { return ports.ModeLive }

func (f *fakeExec) Exec(ctx context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	f.calls++
	f.cmd = cmd
	f.budget, _ = ports.ExecBudget(ctx)
	if f.ran != nil {
		f.ran <- struct{}{}
	}
	return f.res, f.err
}

func newT(h fakeHosts, x *fakeExec, mode ports.Mode) *Tightener {
	return New(Deps{Hosts: h, Exec: x, Root: func() string { return hosts.RemoteRoot }, Mode: mode})
}

func owes(t *Tightener, host string) bool {
	for _, h := range t.Owed() {
		if h == host {
			return true
		}
	}
	return false
}

func TestAHostWhoseSweepFailedStaysOwedUntilItSucceeds(t *testing.T) {
	x := &fakeExec{err: errors.New("ssh: connection reset")}
	tt := newT(fakeHosts{connected: true}, x, ports.ModeLive)
	ctx := context.Background()
	tt.RunOnce(ctx, "owed")
	if !owes(tt, "owed") {
		t.Fatal("a failed sweep is owed")
	}
	x.err, x.res = nil, ports.ExecResult{Stdout: "AM_TIGHTENED\n"}
	tt.RetryOwed(ctx)
	if owes(tt, "owed") {
		t.Fatal("a tightened host is no longer owed")
	}
	x.res = ports.ExecResult{Stdout: "AM_TIGHTENED\nAM_TIGHTEN_FAILED\n"}
	tt.RunOnce(ctx, "owed")
	if !owes(tt, "owed") {
		t.Fatal("one failed directory keeps the host owed")
	}
	x.res = ports.ExecResult{Stdout: "AM_TIGHTENED\n", ExitCode: 1}
	tt.RunOnce(ctx, "exit")
	if !owes(tt, "exit") {
		t.Fatal("a non-zero exit is a failure like ssh_exec")
	}
}

func TestLocalDisconnectedOrUnknownHostsAreSkippedWithoutSSH(t *testing.T) {
	for name, h := range map[string]fakeHosts{
		"local":        {local: true, connected: true},
		"disconnected": {},
		"unknown":      {connected: true, missing: true},
	} {
		x := &fakeExec{res: ports.ExecResult{Stdout: "AM_TIGHTEN_FAILED\n"}}
		tt := newT(h, x, ports.ModeLive)
		tt.RunOnce(context.Background(), "h")
		if x.calls != 0 || owes(tt, "h") {
			t.Errorf("%s: calls=%d owed=%v", name, x.calls, owes(tt, "h"))
		}
	}
}

func TestOnlyAnExplicitlyLiveTightenerRunsSSH(t *testing.T) {
	ctx := context.Background()
	x := &fakeExec{res: ports.ExecResult{Stdout: "AM_TIGHTEN_FAILED\n"}}
	zero := New(Deps{Hosts: fakeHosts{connected: true}, Exec: x, Root: func() string { return hosts.RemoteRoot }})
	zero.RunOnce(ctx, "remote")
	zero.RetryOwed(ctx)
	if x.calls != 0 || owes(zero, "remote") {
		t.Fatalf("zero-value Deps ran ssh %d times, owed=%v", x.calls, owes(zero, "remote"))
	}
	for _, mode := range []ports.Mode{ports.ModeReplay, "shadow", "Live"} {
		tt := newT(fakeHosts{connected: true}, x, mode)
		tt.RunOnce(ctx, "remote")
		tt.RetryOwed(ctx)
		if x.calls != 0 || owes(tt, "remote") {
			t.Fatalf("mode %q ran ssh %d times, owed=%v", mode, x.calls, owes(tt, "remote"))
		}
	}
	live := newT(fakeHosts{connected: true}, x, ports.ModeLive)
	live.RunOnce(ctx, "remote")
	if x.calls != 1 {
		t.Fatal("the same host runs ssh once declared live")
	}
}

func TestTheScriptIsTheRustOneVerbatim(t *testing.T) {
	raw, err := os.ReadFile("../../../daemon/src/remote_perms.rs")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)pub\(crate\) fn tighten_script\(root: &str\) -> String \{\s*format!\(\s*"(.*?)"\s*\)\s*\}`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("tighten_script not found in the Rust source")
	}
	body := regexp.MustCompile(`\\\n\s*`).ReplaceAllString(string(m[1]), "")
	body = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\"`, `"`).Replace(body)
	body = strings.ReplaceAll(body, "{root}", "ROOT")
	if got := Script("ROOT"); got != body {
		t.Fatalf("script drifted from Rust\ngo:\n%s\nrust:\n%s", got, body)
	}
	if !strings.Contains(string(raw), "const RETRY_EVERY: std::time::Duration = std::time::Duration::from_secs(300);") || RetryEvery.Seconds() != 300 {
		t.Fatal("retry interval drifted")
	}
}

func TestTightenRunsTheRootScriptUnderTheSSHExecBudgetAndCountsEachDirectory(t *testing.T) {
	x := &fakeExec{res: ports.ExecResult{Stdout: " AM_TIGHTENED \nAM_TIGHTENED\nnoise\nAM_TIGHTEN_FAILED\r\n"}}
	tt := New(Deps{Hosts: fakeHosts{connected: true}, Exec: x, Root: func() string { return ".config/agents-manager/instances/x" }, Mode: ports.ModeLive})
	got, err := tt.Tighten(context.Background(), "remote")
	if err != nil || got != (Tightened{Tightened: 2, Failed: 1}) {
		t.Fatalf("got %+v %v", got, err)
	}
	if x.cmd != Script(".config/agents-manager/instances/x") || !strings.HasPrefix(x.cmd, "B=\"$HOME/.config/agents-manager/instances/x/bots\"") {
		t.Fatalf("cmd = %q", x.cmd)
	}
	if x.budget != 30*time.Second {
		t.Fatalf("budget = %v, want the 30 s ssh_exec limit", x.budget)
	}
	x.res = ports.ExecResult{ExitCode: 2, Stderr: "boom"}
	if _, err := tt.Tighten(context.Background(), "remote"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("a failed exit carries stderr: %v", err)
	}
}

func TestThePollerRetriesOnlyOwedHostsOnEachTickAndStopsWithTheContext(t *testing.T) {
	x := &fakeExec{err: errors.New("ssh: connection reset"), ran: make(chan struct{}, 4)}
	tt := newT(fakeHosts{connected: true}, x, ports.ModeLive)
	tt.RunOnce(context.Background(), "owed")
	wait(t, x.ran, "the first sweep")
	ctx, cancel := context.WithCancel(context.Background())
	tick := make(chan time.Time)
	done := make(chan struct{})
	go func() {
		tt.pollOn(ctx, tick)
		close(done)
	}()
	x.err, x.res = nil, ports.ExecResult{Stdout: "AM_TIGHTENED\n"}
	send(t, tick, "the first tick")
	wait(t, x.ran, "the owed host is retried on a tick")
	send(t, tick, "the second tick")
	cancel()
	wait(t, done, "the poller stops with its context")
	if x.calls != 2 || owes(tt, "owed") {
		t.Fatalf("calls=%d owed=%v: one retry clears the host and a cleared host is not retried", x.calls, owes(tt, "owed"))
	}
}

func wait[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never happened", what)
	}
}

func send(t *testing.T, ch chan<- time.Time, what string) {
	t.Helper()
	select {
	case ch <- time.Time{}:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s was never taken", what)
	}
}

func TestPollRetriesOwedHostsOnItsOwnTickerEveryFiveMinutes(t *testing.T) {
	x := &fakeExec{err: errors.New("ssh: connection reset"), ran: make(chan struct{}, 64)}
	tt := newT(fakeHosts{connected: true}, x, ports.ModeLive)
	if tt.every != RetryEvery {
		t.Fatalf("the poller ticks every %v, want %v", tt.every, RetryEvery)
	}
	tt.RunOnce(context.Background(), "owed")
	wait(t, x.ran, "the first sweep")
	tt.every = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		tt.Poll(ctx)
		close(done)
	}()
	wait(t, x.ran, "a retry on the poller's own ticker")
	cancel()
	wait(t, done, "Poll stops with its context")
}
