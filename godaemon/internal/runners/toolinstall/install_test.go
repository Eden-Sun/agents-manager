package toolinstall

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type fakeFences struct {
	mu      sync.Mutex
	current bool
}

func (f *fakeFences) setCurrent(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current = v
}

func (f *fakeFences) isCurrent() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current
}

func (f *fakeFences) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	fence := ports.HostFence{HostID: host, Generation: 1}
	return &fence, nil
}

func (f *fakeFences) IsCurrent(context.Context, ports.HostFence) (bool, error) {
	return f.isCurrent(), nil
}

func (f *fakeFences) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	if !f.isCurrent() {
		return false, nil
	}
	return true, fn(ctx)
}

type fakeShells struct {
	mu     sync.Mutex
	sent   []string
	closed []string
}

func (f *fakeShells) Open(context.Context, string, *string) (hostshell.Shell, error) {
	return hostshell.Shell{PaneID: "pane-1", HerdrSession: "sess"}, nil
}

func (f *fakeShells) SendText(_ context.Context, _, _, text string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, text)
	return nil
}

func (f *fakeShells) Close(_ context.Context, _, paneID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, paneID)
	return nil
}

func (f *fakeShells) closedPanes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.closed...)
}

type fakeHerdr struct{}

func (fakeHerdr) PaneShell(context.Context, ports.HostFence, ports.SessionID, string) (ports.HerdrPaneShell, error) {
	return ports.HerdrPaneShell{}, errors.New("not used")
}

func newTestService(current bool) (*Service, *fakeShells, chan map[string]any, *fakeFences) {
	shells := &fakeShells{}
	events := make(chan map[string]any, 8)
	fences := &fakeFences{current: current}
	d := Deps{
		Hosts:       fences,
		Shells:      shells,
		Herdr:       fakeHerdr{},
		Emit:        func(_ context.Context, _ string, payload map[string]any) { events <- payload },
		HostChanged: func(context.Context, ports.HostFence) {},
		Lifetime:    context.Background(),
		Now:         time.Now,
		Sleep:       func(context.Context, time.Duration) bool { return true },
	}
	return &Service{d: d, running: map[slot]bool{}}, shells, events, fences
}

func i64(v int64) *int64 { return &v }

func recvEvent(t *testing.T, events <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case ev := <-events:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no tool_install_done event within 5s")
		return nil
	}
}

func proc(pid int64, argv ...string) ports.HerdrProcessInfo {
	return ports.HerdrProcessInfo{Argv: argv, PID: i64(pid)}
}

func TestOnlyTheThreeOfficialInstallersExist(t *testing.T) {
	if got, _ := tools.InstallShellCommand("claude"); got != "curl -fsSL https://claude.ai/install.sh | bash" {
		t.Fatalf("claude = %q", got)
	}
	codex, ok := tools.InstallShellCommand("codex")
	if !ok {
		t.Fatal("codex has no installer")
	}
	if !strings.HasPrefix(codex, "sh -c '") || !strings.HasSuffix(codex, "'") {
		t.Fatalf("codex installer must be wrapped in sh -c so fish and zsh users can run it: %q", codex)
	}
	if strings.Index(codex, "npm i -g @openai/codex") > strings.Index(codex, "brew install codex") {
		t.Fatalf("npm must come before brew: %q", codex)
	}
	if !strings.Contains(codex, "exit 1") {
		t.Fatalf("codex installer must fail when neither npm nor brew exists: %q", codex)
	}
	if got, _ := tools.InstallShellCommand("grok"); got != "curl -fsSL https://x.ai/cli/install.sh | bash" {
		t.Fatalf("grok = %q", got)
	}
	if _, ok := tools.InstallShellCommand("agy"); ok {
		t.Fatal("agy must not have a shell installer")
	}
	if _, ok := tools.InstallShellCommand("rm -rf /"); ok {
		t.Fatal("arbitrary command accepted as a kind")
	}
}

func TestTheInstallerIsBusyUntilOnlyTheShellIsLeftInTheForeground(t *testing.T) {
	idle := ports.HerdrPaneShell{ShellPID: i64(10), ForegroundProcesses: []ports.HerdrProcessInfo{proc(10, "-zsh")}}
	none := ports.HerdrPaneShell{ShellPID: i64(10), ForegroundProcesses: []ports.HerdrProcessInfo{}}
	busy := ports.HerdrPaneShell{ShellPID: i64(10), ForegroundProcesses: []ports.HerdrProcessInfo{proc(11, "curl", "-fsSL", "x"), proc(12, "bash")}}
	if InstallerBusy(idle) {
		t.Error("idle shell reported busy")
	}
	if InstallerBusy(none) {
		t.Error("empty foreground reported busy")
	}
	if InstallerBusy(ports.HerdrPaneShell{}) {
		t.Error("unreadable pane reported busy")
	}
	if !InstallerBusy(busy) {
		t.Error("running installer reported idle")
	}
	if !InstallerBusy(ports.HerdrPaneShell{ShellPID: i64(10), ForegroundProcesses: []ports.HerdrProcessInfo{proc(11, "bash")}}) {
		t.Error("a process with another pid than the shell must count as busy even when named like a shell")
	}
	unknownBusy := ports.HerdrPaneShell{ForegroundProcesses: []ports.HerdrProcessInfo{proc(11, "npm", "i")}}
	unknownIdle := ports.HerdrPaneShell{ForegroundProcesses: []ports.HerdrProcessInfo{proc(10, "-bash")}}
	if !InstallerBusy(unknownBusy) {
		t.Error("without shell_pid a non-shell process must count as busy")
	}
	if InstallerBusy(unknownIdle) {
		t.Error("without shell_pid a login shell must count as idle")
	}
}

func TestOneInstallPerHostAndKindAndTheSlotFreesWhenReleased(t *testing.T) {
	s, _, _, _ := newTestService(true)
	a := slot{"slot-host-a", "claude"}
	if !s.take(a) {
		t.Fatal("first install refused")
	}
	if s.take(a) {
		t.Fatal("same host and kind accepted twice")
	}
	if !s.take(slot{"slot-host-a", "codex"}) {
		t.Fatal("other kind on the same host refused")
	}
	if !s.take(slot{"slot-host-b", "claude"}) {
		t.Fatal("same kind on another host refused")
	}
	s.release(a)
	if !s.take(a) {
		t.Fatal("slot not free after release")
	}
}

func TestAStartWhileTheSlotIsHeldAnswersConflictAndStartsNothing(t *testing.T) {
	s, shells, _, _ := newTestService(true)
	if !s.take(slot{"local", "codex"}) {
		t.Fatal("setup take failed")
	}
	_, err := s.Start(context.Background(), "local", "codex", nil)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "tool_install_in_progress" {
		t.Fatalf("err = %v, want conflict tool_install_in_progress", err)
	}
	if len(shells.sent) != 0 {
		t.Fatalf("a refused start typed a command into a pane: %v", shells.sent)
	}
}

func TestAPaneThatStaysUnreadableEndsTheWatchInsteadOfWaitingForTheDeadline(t *testing.T) {
	var tr Tracker
	sec := func(n int) time.Duration { return time.Duration(n) * time.Second }
	steps := []struct {
		seen Observed
		at   int
		want End
	}{
		{Busy, 5, Running},
		{Unreadable, 6, Running},
		{Unreadable, 7, Running},
		{Busy, 8, Running},
		{Unreadable, 9, Running},
		{Unreadable, 10, Running},
		{Unreadable, 11, PaneGone},
	}
	for _, st := range steps {
		if got := tr.Step(st.seen, sec(st.at)); got != st.want {
			t.Fatalf("step at %ds = %v, want %v", st.at, got, st.want)
		}
	}
}

func TestTheWatchEndsWhenTheInstallerLeavesTheForegroundOrNeverShowsUp(t *testing.T) {
	var tr Tracker
	if got := tr.Step(Idle, 2*time.Second); got != Running {
		t.Fatalf("idle before the startup window = %v, want Running", got)
	}
	if got := tr.Step(Idle, Startup); got != Finished {
		t.Fatalf("command that finished instantly = %v, want Finished", got)
	}
	tr = Tracker{}
	if got := tr.Step(Busy, time.Second); got != Running {
		t.Fatalf("busy = %v, want Running", got)
	}
	if got := tr.Step(Idle, 60*time.Second); got != Finished {
		t.Fatalf("installer left the foreground = %v, want Finished", got)
	}
	tr = Tracker{}
	if got := tr.Step(Busy, Deadline); got != Timeout {
		t.Fatalf("at the deadline = %v, want Timeout", got)
	}
}

func TestTimeoutNeverClosesADetectableButRunningInstaller(t *testing.T) {
	in := install{host: "local", kind: "codex", pane: "pane", id: "attempt"}
	done := completion(in, Timeout, true, false)
	if done["installed"] != false {
		t.Fatalf("installed = %v, want false", done["installed"])
	}
	if done["pane_kept"] != true {
		t.Fatalf("pane_kept = %v, want true", done["pane_kept"])
	}
	if done["timed_out"] != true {
		t.Fatalf("timed_out = %v, want true", done["timed_out"])
	}
	if done["outcome"] != "timeout" {
		t.Fatalf("outcome = %v, want timeout", done["outcome"])
	}
	var tr Tracker
	if got := tr.Step(Idle, Deadline); got != Timeout {
		t.Fatalf("idle at the deadline = %v, want Timeout", got)
	}
}

func TestStaleCompletionReleasesOnlyItsRequestWithoutExposingAPane(t *testing.T) {
	s, shells, events, _ := newTestService(false)
	in := install{host: "local", kind: "codex", pane: "old-pane", id: "attempt-old", fence: ports.HostFence{HostID: "local", Generation: 1}}
	s.finish(context.Background(), in, Finished, true)
	done := recvEvent(t, events)
	if done["install_id"] != "attempt-old" || done["outcome"] != "superseded" {
		t.Fatalf("event = %v, want superseded for attempt-old", done)
	}
	if done["pane_id"] != "" || done["installed"] != false || done["pane_kept"] != false {
		t.Fatalf("stale completion must not expose or keep a pane: %v", done)
	}
	if len(shells.closedPanes()) != 0 {
		t.Fatalf("stale completion closed a pane: %v", shells.closedPanes())
	}
}

func TestCurrentTimeoutPublishesFailureAndPreservesThePane(t *testing.T) {
	s, shells, events, _ := newTestService(true)
	in := install{host: "local", kind: "codex", pane: "still-running", id: "attempt", fence: ports.HostFence{HostID: "local", Generation: 1}}
	s.finish(context.Background(), in, Timeout, true)
	done := recvEvent(t, events)
	if done["outcome"] != "timeout" || done["installed"] != false || done["pane_kept"] != true {
		t.Fatalf("event = %v, want timeout with the pane kept", done)
	}
	if len(shells.closedPanes()) != 0 {
		t.Fatalf("timeout closed the running installer's pane: %v", shells.closedPanes())
	}
}

func TestWatcherReconnectEmitsSupersededAndReleasesTheSlot(t *testing.T) {
	s, _, events, fences := newTestService(true)
	s.d.Sleep = func(context.Context, time.Duration) bool {
		fences.setCurrent(false)
		return true
	}
	if _, err := s.Start(context.Background(), "local", "claude", nil); err != nil {
		t.Fatal(err)
	}
	done := recvEvent(t, events)
	if done["outcome"] != "superseded" || done["install_id"] == "" {
		t.Fatalf("event = %v, want superseded for the started install", done)
	}
	k := slot{"local", "claude"}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if s.take(k) {
			s.release(k)
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("slot still held after the watcher emitted its completion")
		}
		runtime.Gosched()
	}
}
