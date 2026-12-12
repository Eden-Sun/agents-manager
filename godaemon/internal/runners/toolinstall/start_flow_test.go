package toolinstall

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type flowShells struct {
	mu       sync.Mutex
	failOpen bool
	failSend int
	sent     []string
	closed   []string
}

func (f *flowShells) Open(context.Context, string, *string) (hostshell.Shell, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOpen {
		return hostshell.Shell{}, errors.New("pane refused")
	}
	return hostshell.Shell{PaneID: "pane-1", HerdrSession: "sess"}, nil
}

func (f *flowShells) SendText(_ context.Context, _, _, text string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSend > 0 {
		f.failSend--
		return errors.New("send refused")
	}
	f.sent = append(f.sent, text)
	return nil
}

func (f *flowShells) Close(_ context.Context, _, paneID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, paneID)
	return nil
}

func (f *flowShells) snapshot() (sent, closed []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...), append([]string(nil), f.closed...)
}

type flowHerdr struct {
	shells chan ports.HerdrPaneShell
}

func (h flowHerdr) PaneShell(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) (ports.HerdrPaneShell, error) {
	select {
	case s := <-h.shells:
		return s, nil
	case <-ctx.Done():
		return ports.HerdrPaneShell{}, ctx.Err()
	}
}

var (
	flowIdleShell = ports.HerdrPaneShell{ShellPID: i64(10), ForegroundProcesses: []ports.HerdrProcessInfo{proc(10, "-zsh")}}
	flowBusyShell = ports.HerdrPaneShell{ShellPID: i64(10), ForegroundProcesses: []ports.HerdrProcessInfo{proc(11, "curl", "-fsSL", "x")}}
)

type flow struct {
	svc     *Service
	shells  *flowShells
	herdr   chan ports.HerdrPaneShell
	events  chan map[string]any
	changed atomic.Int32
}

func newFlow(t *testing.T, detect func(host string) (tools.HostTools, error)) *flow {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f := &flow{
		shells: &flowShells{},
		herdr:  make(chan ports.HerdrPaneShell),
		events: make(chan map[string]any, 8),
	}
	d := Deps{
		Hosts:       &fakeFences{current: true},
		Shells:      f.shells,
		Herdr:       flowHerdr{shells: f.herdr},
		Detect:      func(_ context.Context, host string, _ ports.HostFence) (tools.HostTools, error) { return detect(host) },
		HostChanged: func(context.Context, ports.HostFence) { f.changed.Add(1) },
		Emit:        func(_ context.Context, _ string, payload map[string]any) { f.events <- payload },
		Lifetime:    ctx,
		Now:         time.Now,
		Sleep:       func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil },
	}
	f.svc = &Service{d: d, running: map[slot]bool{}}
	return f
}

func (f *flow) nextEvent(t *testing.T) map[string]any {
	t.Helper()
	select {
	case ev := <-f.events:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no tool_install_done event within 5s")
		return nil
	}
}

func waitSlotFree(t *testing.T, s *Service, k slot) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !s.take(k) {
		if time.Now().After(deadline) {
			t.Fatal("slot still held after the watcher finished")
		}
		runtime.Gosched()
	}
	s.release(k)
}

func detectOnly(kind string, installed bool) func(string) (tools.HostTools, error) {
	return func(string) (tools.HostTools, error) {
		return tools.HostTools{Tools: map[string]tools.ToolInfo{kind: {Installed: installed}}}, nil
	}
}

func isConflict(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcConflict
}

func TestAnInstallRunsToCompletionOnceAndAStartWhileItRunsConflicts(t *testing.T) {
	f := newFlow(t, detectOnly("codex", true))
	command, _ := tools.InstallShellCommand("codex")
	out, err := f.svc.Start(context.Background(), "local", "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out["pane_id"] != "pane-1" || out["mode"] != "shell" {
		t.Fatalf("start result = %v", out)
	}
	if _, err := f.svc.Start(context.Background(), "local", "codex", nil); !isConflict(err) {
		t.Fatalf("second start while running = %v, want conflict", err)
	}
	f.herdr <- flowBusyShell
	f.herdr <- flowIdleShell
	done := f.nextEvent(t)
	if done["outcome"] != "installed" || done["installed"] != true || done["pane_id"] != "pane-1" || done["install_id"] != out["install_id"] {
		t.Fatalf("event = %v, want installed on pane-1 for the started install", done)
	}
	sent, closed := f.shells.snapshot()
	if !slices.Equal(sent, []string{command}) {
		t.Fatalf("typed into the pane = %v, want the one install command", sent)
	}
	if !slices.Equal(closed, []string{"pane-1"}) {
		t.Fatalf("closed panes = %v, want pane-1 closed once", closed)
	}
	if n := f.changed.Load(); n != 1 {
		t.Fatalf("host_changed fired %d times, want 1", n)
	}
	waitSlotFree(t, f.svc, slot{"local", "codex"})
	if _, err := f.svc.Start(context.Background(), "local", "codex", nil); err != nil {
		t.Fatalf("start after the install finished = %v, want a new install", err)
	}
	f.herdr <- flowBusyShell
	f.herdr <- flowIdleShell
	if again := f.nextEvent(t); again["outcome"] != "installed" {
		t.Fatalf("second install event = %v", again)
	}
	if _, closed := f.shells.snapshot(); len(closed) != 2 || f.changed.Load() != 2 {
		t.Fatalf("second install closed %v, host_changed %d", closed, f.changed.Load())
	}
}

func TestAPaneThatCannotOpenFreesTheSlotForAnImmediateRetry(t *testing.T) {
	f := newFlow(t, detectOnly("codex", false))
	f.shells.failOpen = true
	if _, err := f.svc.Start(context.Background(), "local", "codex", nil); err == nil || isConflict(err) {
		t.Fatalf("start with the pane refused = %v, want a plain failure", err)
	}
	f.shells.failOpen = false
	if _, err := f.svc.Start(context.Background(), "local", "codex", nil); err != nil {
		t.Fatalf("immediate retry = %v, want it to start", err)
	}
	f.herdr <- flowBusyShell
	f.herdr <- flowIdleShell
	if done := f.nextEvent(t); done["outcome"] != "failed" {
		t.Fatalf("event = %v, want failed (codex not detected)", done)
	}
}

func TestAFailedCommandSendClosesThePaneAndFreesTheSlotForAnImmediateRetry(t *testing.T) {
	f := newFlow(t, detectOnly("codex", true))
	f.shells.failSend = 1
	if _, err := f.svc.Start(context.Background(), "local", "codex", nil); err == nil || isConflict(err) {
		t.Fatalf("start with the send refused = %v, want a plain failure", err)
	}
	if _, closed := f.shells.snapshot(); !slices.Equal(closed, []string{"pane-1"}) {
		t.Fatalf("closed panes after a refused send = %v, want pane-1", closed)
	}
	if _, err := f.svc.Start(context.Background(), "local", "codex", nil); err != nil {
		t.Fatalf("immediate retry = %v, want it to start", err)
	}
	f.herdr <- flowBusyShell
	f.herdr <- flowIdleShell
	if done := f.nextEvent(t); done["outcome"] != "installed" {
		t.Fatalf("retried install event = %v, want installed", done)
	}
}

func TestASupersededDetectionReportsSupersededNotFailed(t *testing.T) {
	f := newFlow(t, func(string) (tools.HostTools, error) { return tools.HostTools{}, tools.ErrSuperseded })
	if _, err := f.svc.Start(context.Background(), "local", "claude", nil); err != nil {
		t.Fatal(err)
	}
	f.herdr <- flowBusyShell
	f.herdr <- flowIdleShell
	done := f.nextEvent(t)
	if done["outcome"] != "superseded" || done["installed"] != false || done["pane_id"] != "" {
		t.Fatalf("event = %v, want superseded without a pane", done)
	}
	if n := f.changed.Load(); n != 0 {
		t.Fatalf("host_changed fired %d times for a superseded detection, want 0", n)
	}
	if _, closed := f.shells.snapshot(); len(closed) != 0 {
		t.Fatalf("superseded install closed %v, want nothing closed", closed)
	}
}

func TestTheDetectionMustReportTheInstalledKindNotAnotherOne(t *testing.T) {
	cases := []struct {
		name         string
		codex, claud bool
		want         string
	}{
		{"only the other kind installed", false, true, "failed"},
		{"the kind itself installed", true, false, "installed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFlow(t, func(string) (tools.HostTools, error) {
				return tools.HostTools{Tools: map[string]tools.ToolInfo{
					"codex":  {Installed: c.codex},
					"claude": {Installed: c.claud},
				}}, nil
			})
			if _, err := f.svc.Start(context.Background(), "local", "codex", nil); err != nil {
				t.Fatal(err)
			}
			f.herdr <- flowBusyShell
			f.herdr <- flowIdleShell
			done := f.nextEvent(t)
			if done["outcome"] != c.want {
				t.Fatalf("outcome = %v, want %s", done["outcome"], c.want)
			}
		})
	}
}
