package start

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type readyFake struct {
	clock    *portstest.FakeClock
	waits    int
	timeouts []uint64
	script   func(call int) (herdr.AgentInfo, error)
	get      func() (*herdr.AgentInfo, error)
	instant  bool
}

func (f *readyFake) WorkspaceGet(string) (*herdr.WorkspaceInfo, error) { return nil, nil }
func (f *readyFake) WorkspaceCreate(string, string, any) (herdr.WorkspaceInfo, herdr.PaneInfo, error) {
	return herdr.WorkspaceInfo{}, herdr.PaneInfo{}, nil
}
func (f *readyFake) WorkspaceClose(string) error { return nil }
func (f *readyFake) TabCreate(string, string, string, any) (herdr.PaneInfo, error) {
	return herdr.PaneInfo{}, nil
}
func (f *readyFake) TabList(string) ([]herdr.TabInfo, error) { return nil, nil }
func (f *readyFake) TabClose(string) (bool, error)           { return false, nil }
func (f *readyFake) PaneClose(string) error                  { return nil }
func (f *readyFake) PaneSendText(string, string) error       { return nil }
func (f *readyFake) AgentStart(string, string, string, []string, uint64) (herdr.AgentInfo, error) {
	return herdr.AgentInfo{}, nil
}
func (f *readyFake) AgentGet(string) (*herdr.AgentInfo, error) {
	if f.get != nil {
		return f.get()
	}
	return &herdr.AgentInfo{AgentStatus: herdr.StatusIdle}, nil
}
func (f *readyFake) AgentWaitReady(_ string, _ string, _ []herdr.AgentStatus, timeoutMS uint64) (herdr.AgentInfo, error) {
	f.waits++
	f.timeouts = append(f.timeouts, timeoutMS)
	if !f.instant {
		f.clock.Advance(time.Second)
	}
	return f.script(f.waits)
}
func (f *readyFake) AgentSendKeys(string, []string) error { return nil }
func (f *readyFake) PaneGet(string) (*herdr.PaneInfo, error) {
	return nil, nil
}

func readyUntil() []herdr.AgentStatus {
	return []herdr.AgentStatus{herdr.StatusIdle, herdr.StatusDone, herdr.StatusBlocked}
}

func settledInfo() herdr.AgentInfo {
	return herdr.AgentInfo{AgentStatus: herdr.StatusIdle}
}

func TestWaitReadyResumedStuckScreenFinishesIdleInSeconds(t *testing.T) {
	e := newEnv(t, "")
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	fake := &readyFake{
		clock: clock,
		script: func(int) (herdr.AgentInfo, error) {
			return herdr.AgentInfo{}, errors.New("still working")
		},
		get: func() (*herdr.AgentInfo, error) {
			raw, _ := json.Marshal(map[string]any{"kind": "id", "value": "sess-1"})
			return &herdr.AgentInfo{AgentStatus: herdr.StatusWorking, AgentSession: raw}, nil
		},
	}
	var checks []ports.MonoTime
	panes := []string{}
	e.svc.d.ScreenProvesIdle = func(_ context.Context, run db.Run) bool {
		checks = append(checks, clock.MonoNow())
		if run.PaneID != nil {
			panes = append(panes, *run.PaneID)
		}
		return true
	}
	bot := db.Bot{ID: "b1", Name: "k8", Kind: "muse-claude"}
	start := clock.MonoNow()
	status, session, err := e.svc.waitReady(context.Background(), bot, "r1", fake, "pane-1", readyUntil())
	if err != nil {
		t.Fatal(err)
	}
	if status != herdr.StatusIdle {
		t.Fatalf("status = %q, want idle", status)
	}
	if session == nil || *session != "sess-1" {
		t.Fatalf("session = %v", session)
	}
	if elapsed := clock.Since(start); elapsed >= 10*time.Second {
		t.Fatalf("elapsed = %v, want seconds not the 60s budget", elapsed)
	}
	if len(checks) < 2 {
		t.Fatalf("screen checks = %d, want at least two readings", len(checks))
	}
	if gap := time.Duration(checks[1] - checks[0]); gap < 2*time.Second {
		t.Fatalf("idle readings %v apart, want at least 2s", gap)
	}
	if len(panes) == 0 || panes[0] != "pane-1" {
		t.Fatalf("screen checks ran on panes %v", panes)
	}
}

func TestWaitReadyLiveTurnKeepsWaitingForHerdr(t *testing.T) {
	e := newEnv(t, "")
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	fake := &readyFake{
		clock: clock,
		script: func(call int) (herdr.AgentInfo, error) {
			if call < 3 {
				return herdr.AgentInfo{}, errors.New("still working")
			}
			return herdr.AgentInfo{AgentStatus: herdr.StatusBlocked}, nil
		},
	}
	calls := 0
	e.svc.d.ScreenProvesIdle = func(context.Context, db.Run) bool {
		calls++
		return false
	}
	bot := db.Bot{ID: "b1", Name: "k8", Kind: "claude"}
	status, _, err := e.svc.waitReady(context.Background(), bot, "r1", fake, "pane-1", readyUntil())
	if err != nil {
		t.Fatal(err)
	}
	if status != herdr.StatusBlocked {
		t.Fatalf("status = %q, want blocked from herdr", status)
	}
	if fake.waits != 3 {
		t.Fatalf("waits = %d, want 3", fake.waits)
	}
	if calls == 0 {
		t.Fatal("screen was never consulted while herdr had not settled")
	}
}

func TestWaitReadyFreshStartWithoutIdleScreenWaitsFullBudget(t *testing.T) {
	e := newEnv(t, "")
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	fake := &readyFake{
		clock: clock,
		script: func(int) (herdr.AgentInfo, error) {
			return herdr.AgentInfo{}, errors.New("still starting")
		},
	}
	e.svc.d.ScreenProvesIdle = func(context.Context, db.Run) bool { return false }
	bot := db.Bot{ID: "b1", Name: "k8", Kind: "claude"}
	start := clock.MonoNow()
	if _, _, err := e.svc.waitReady(context.Background(), bot, "r1", fake, "pane-1", readyUntil()); err == nil {
		t.Fatal("waitReady settled without herdr or screen proof")
	}
	if elapsed := clock.Since(start); elapsed < 60*time.Second {
		t.Fatalf("elapsed = %v, want the full 60s budget", elapsed)
	}
}

func TestWaitReadyOtherKindsNeverReadTheScreen(t *testing.T) {
	e := newEnv(t, "")
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	fake := &readyFake{
		clock: clock,
		script: func(int) (herdr.AgentInfo, error) {
			return settledInfo(), nil
		},
	}
	calls := 0
	e.svc.d.ScreenProvesIdle = func(context.Context, db.Run) bool {
		calls++
		return true
	}
	bot := db.Bot{ID: "b1", Name: "k8", Kind: "codex"}
	status, _, err := e.svc.waitReady(context.Background(), bot, "r1", fake, "pane-1", readyUntil())
	if err != nil {
		t.Fatal(err)
	}
	if status != herdr.StatusIdle {
		t.Fatalf("status = %q", status)
	}
	if calls != 0 {
		t.Fatalf("screen consulted %d times for a codex bot", calls)
	}
	if fake.waits != 1 || fake.timeouts[0] != 60_000 {
		t.Fatalf("waits = %d timeouts = %v, want one 60s wait", fake.waits, fake.timeouts)
	}
}

func TestWaitReadyClaudeWithoutScreenHookKeepsSingleWait(t *testing.T) {
	e := newEnv(t, "")
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	fake := &readyFake{
		clock: clock,
		script: func(int) (herdr.AgentInfo, error) {
			return settledInfo(), nil
		},
	}
	bot := db.Bot{ID: "b1", Name: "k8", Kind: "claude"}
	status, _, err := e.svc.waitReady(context.Background(), bot, "r1", fake, "pane-1", readyUntil())
	if err != nil {
		t.Fatal(err)
	}
	if status != herdr.StatusIdle {
		t.Fatalf("status = %q", status)
	}
	if fake.waits != 1 || fake.timeouts[0] != 60_000 {
		t.Fatalf("waits = %d timeouts = %v, want one 60s wait", fake.waits, fake.timeouts)
	}
}

func TestWaitReadyInstantErrorsDoNotSpin(t *testing.T) {
	bot := db.Bot{ID: "b1", Name: "k8", Kind: "claude"}
	failing := func(int) (herdr.AgentInfo, error) { return herdr.AgentInfo{}, errors.New("connection refused") }
	for _, tc := range []struct {
		name     string
		gone     bool
		maxWaits int
	}{{"herdr unreachable", true, 5}, {"agent still there", false, 90}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, "")
			clock := e.svc.d.Clock.(*portstest.FakeClock)
			done := make(chan struct{})
			defer close(done)
			go func() {
				for {
					select {
					case <-done:
						return
					case <-time.After(time.Millisecond):
						clock.Advance(time.Second)
					}
				}
			}()
			fake := &readyFake{clock: clock, instant: true, script: failing}
			if tc.gone {
				fake.get = func() (*herdr.AgentInfo, error) { return nil, errors.New("connection refused") }
			}
			e.svc.d.ScreenProvesIdle = func(context.Context, db.Run) bool { return false }
			if _, _, err := e.svc.waitReady(context.Background(), bot, "r1", fake, "pane-1", readyUntil()); err == nil {
				t.Fatal("want an error")
			}
			if fake.waits > tc.maxWaits {
				t.Fatalf("waits = %d, want at most %d", fake.waits, tc.maxWaits)
			}
		})
	}
}
