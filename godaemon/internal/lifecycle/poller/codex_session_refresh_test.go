package poller

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	refreshSession  = "01a18888-0000-7000-8000-000000000201"
	refreshTerminal = "terminal-2012"
)

type codexRefreshFake struct {
	agent    *ports.HerdrAgentInfo
	err      error
	runErr   error
	host     string
	epoch    int64
	hasEpoch bool
	stale    bool
	before   func()
	gets     int
	resumes  []string
}

func (f *codexRefreshFake) CodexClient(context.Context, db.Run) (CodexAgentClient, error) {
	return f, nil
}

func (f *codexRefreshFake) Fence() ports.HostFence { return ports.HostFence{HostID: f.host} }

func (f *codexRefreshFake) AgentGet(context.Context, string) (*ports.HerdrAgentInfo, error) {
	f.gets++
	if f.err != nil {
		return nil, f.err
	}
	seen := *f.agent
	return &seen, nil
}

func (f *codexRefreshFake) TargetEpoch(ports.HostFence) (int64, bool) { return f.epoch, f.hasEpoch }

func (f *codexRefreshFake) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	if f.before != nil {
		f.before()
	}
	if f.runErr != nil {
		return false, f.runErr
	}
	if f.stale {
		return false, nil
	}
	return true, fn(ctx)
}

func (f *codexRefreshFake) ConsumeResume(_ context.Context, _ db.Run, native string) error {
	f.resumes = append(f.resumes, native)
	return nil
}

type refreshFixture struct {
	*fbEnv
	fake *codexRefreshFake
	bot  string
	run  string
	turn string
}

func newRefreshFixture(t *testing.T, remote bool) *refreshFixture {
	e := newFB(t)
	bot := e.bot("late-codex", "codex")
	run := e.fakeRun(bot)
	e.exec("UPDATE runs SET adopted=1, terminal_id=?, native_session_id=NULL WHERE id=?", refreshTerminal, run)
	term, kind := refreshTerminal, "id"
	fake := &codexRefreshFake{host: "local", agent: &ports.HerdrAgentInfo{
		Name: "agent", Kind: "codex", PaneID: "pane-" + bot, TerminalID: &term, Status: "idle", WorkspaceID: "ws-1", TabID: "tab-1",
		AgentSession: &ports.HerdrAgentSession{Kind: &kind, Value: refreshSession},
	}}
	if remote {
		fake.host, fake.epoch, fake.hasEpoch = "synthetic-remote", 7, true
		e.exec("UPDATE runs SET host=?, host_generation=? WHERE id=?", fake.host, fake.epoch, run)
		e.exec("UPDATE projects SET host=? WHERE id='p'", fake.host)
	}
	turn := e.aTurn(bot, run, "in_flight")
	return &refreshFixture{fbEnv: e, fake: fake, bot: bot, run: run, turn: turn}
}

func (f *refreshFixture) loadRun() db.Run {
	f.t.Helper()
	var run *db.Run
	if err := f.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](f.ctx, q, f.run)
		return err
	}); err != nil || run == nil {
		f.t.Fatalf("run %s: %v", f.run, err)
	}
	return *run
}

func (f *refreshFixture) loadBot() db.Bot {
	f.t.Helper()
	var bot *db.Bot
	if err := f.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](f.ctx, q, f.bot)
		return err
	}); err != nil || bot == nil {
		f.t.Fatalf("bot %s: %v", f.bot, err)
	}
	return *bot
}

func (f *refreshFixture) native() *string {
	return f.nullable("SELECT native_session_id FROM runs WHERE id=?", f.run)
}

func (f *refreshFixture) refresh() (db.Run, bool) {
	return RefreshCodexSession(f.ctx, f.store, f.clock, f.fake, f.loadRun(), f.loadBot(), ports.TurnID(f.turn))
}

func (f *refreshFixture) idle(binds *CodexIdleBinds) (db.Run, bool) {
	return binds.Refresh(f.ctx, f.store, f.clock, f.fake, f.loadRun())
}

func TestALateCodexSessionIsBoundForAnInFlightTurnOnLocalAndRemoteHosts(t *testing.T) {
	for _, remote := range []bool{false, true} {
		f := newRefreshFixture(t, remote)
		bound, ok := f.refresh()
		if !ok || bound.NativeSessionID == nil || *bound.NativeSessionID != refreshSession {
			t.Fatalf("remote=%v: %v %+v", remote, ok, bound.NativeSessionID)
		}
		if got := f.native(); got == nil || *got != refreshSession {
			t.Fatalf("remote=%v: stored %v", remote, got)
		}
		if len(f.fake.resumes) != 0 {
			t.Fatalf("remote=%v: resume checked without a resume target: %v", remote, f.fake.resumes)
		}
	}
}

func TestARefreshedCodexSessionSettlesTheResumeCheck(t *testing.T) {
	f := newRefreshFixture(t, false)
	f.exec("UPDATE runs SET resume_session_id=? WHERE id=?", refreshSession, f.run)
	if _, ok := f.refresh(); !ok {
		t.Fatal("not bound")
	}
	if len(f.fake.resumes) != 1 || f.fake.resumes[0] != refreshSession {
		t.Fatalf("resume check: %v", f.fake.resumes)
	}
}

func TestALateCodexSessionRefreshRejectsAnUnprovenInstanceOrAnExistingBinding(t *testing.T) {
	cases := map[string]func(f *refreshFixture){
		"terminal_missing":  func(f *refreshFixture) { f.exec("UPDATE runs SET terminal_id=NULL WHERE id=?", f.run) },
		"terminal_mismatch": func(f *refreshFixture) { other := "other"; f.fake.agent.TerminalID = &other },
		"pane_mismatch":     func(f *refreshFixture) { f.fake.agent.PaneID = "other-pane" },
		"kind_mismatch":     func(f *refreshFixture) { f.fake.agent.Kind = "claude" },
		"session_missing":   func(f *refreshFixture) { f.exec("UPDATE runs SET herdr_session=NULL WHERE id=?", f.run) },
		"native_empty":      func(f *refreshFixture) { f.fake.agent.AgentSession.Value = " " },
		"existing_native":   func(f *refreshFixture) { f.exec("UPDATE runs SET native_session_id='existing' WHERE id=?", f.run) },
		"wrong_generation":  func(f *refreshFixture) { f.exec("UPDATE runs SET host_generation=99 WHERE id=?", f.run) },
		"wrong_host":        func(f *refreshFixture) { f.exec("UPDATE runs SET host='other' WHERE id=?", f.run) },
		"exited":            func(f *refreshFixture) { f.exec("UPDATE runs SET state='exited' WHERE id=?", f.run) },
		"ended_at":          func(f *refreshFixture) { f.exec("UPDATE runs SET ended_at='2026-10-27T00:00:00Z' WHERE id=?", f.run) },
		"read_error":        func(f *refreshFixture) { f.fake.err = errors.New("refused") },
		"turn_not_in_flight": func(f *refreshFixture) {
			f.exec("UPDATE turns SET status='completed' WHERE id=?", f.turn)
		},
	}
	for name, change := range cases {
		f := newRefreshFixture(t, false)
		change(f)
		if _, ok := f.refresh(); ok {
			t.Fatalf("%s: bound", name)
		}
		got := f.native()
		if name == "existing_native" {
			if got == nil || *got != "existing" {
				t.Fatalf("%s: %v", name, got)
			}
		} else if got != nil {
			t.Fatalf("%s: stored %q", name, *got)
		}
	}
}

func TestACodexSessionRefreshIsNotWrittenWhenTheRunChangesAfterTheObservation(t *testing.T) {
	cases := map[string]func(f *refreshFixture){
		"ended": func(f *refreshFixture) {
			f.exec("UPDATE runs SET state='exited',ended_at='2026-10-27T00:00:00Z' WHERE id=?", f.run)
		},
		"pane":            func(f *refreshFixture) { f.exec("UPDATE runs SET pane_id='other' WHERE id=?", f.run) },
		"session":         func(f *refreshFixture) { f.exec("UPDATE runs SET herdr_session='other' WHERE id=?", f.run) },
		"terminal":        func(f *refreshFixture) { f.exec("UPDATE runs SET terminal_id='other' WHERE id=?", f.run) },
		"native":          func(f *refreshFixture) { f.exec("UPDATE runs SET native_session_id='existing' WHERE id=?", f.run) },
		"adopted":         func(f *refreshFixture) { f.exec("UPDATE runs SET adopted=0 WHERE id=?", f.run) },
		"run_host":        func(f *refreshFixture) { f.exec("UPDATE runs SET host='other' WHERE id=?", f.run) },
		"host_generation": func(f *refreshFixture) { f.exec("UPDATE runs SET host_generation=99 WHERE id=?", f.run) },
		"turn":            func(f *refreshFixture) { f.exec("UPDATE turns SET status='completed' WHERE id=?", f.turn) },
		"project_host":    func(f *refreshFixture) { f.exec("UPDATE projects SET host='other' WHERE id='p'") },
		"stale_fence":     func(f *refreshFixture) { f.fake.stale = true },
		"expired":         func(f *refreshFixture) { f.clock.Advance(5100 * time.Millisecond) },
	}
	for name, change := range cases {
		f := newRefreshFixture(t, false)
		f.fake.before = func() { change(f) }
		if _, ok := f.refresh(); ok {
			t.Fatalf("%s: bound", name)
		}
		got := f.native()
		if name == "native" {
			if got == nil || *got != "existing" {
				t.Fatalf("%s: %v", name, got)
			}
		} else if got != nil {
			t.Fatalf("%s: stored %q", name, *got)
		}
	}
}

func TestAnIdleCodexRunIsBoundWithoutATurnOnLocalAndRemoteHosts(t *testing.T) {
	for _, remote := range []bool{false, true} {
		f := newRefreshFixture(t, remote)
		f.exec("DELETE FROM turns WHERE run_id=?", f.run)
		bound, ok := f.idle(NewCodexIdleBinds())
		if !ok || bound.NativeSessionID == nil || *bound.NativeSessionID != refreshSession {
			t.Fatalf("remote=%v: %v %+v", remote, ok, bound.NativeSessionID)
		}
		if got := f.native(); got == nil || *got != refreshSession {
			t.Fatalf("remote=%v: stored %v", remote, got)
		}
	}
}

func TestAnIdleCodexBindRefusesWhenTheTerminalOrPaneDoesNotMatch(t *testing.T) {
	cases := map[string]func(f *refreshFixture){
		"terminal": func(f *refreshFixture) { f.exec("UPDATE runs SET terminal_id='some-other-terminal' WHERE id=?", f.run) },
		"pane":     func(f *refreshFixture) { f.fake.agent.PaneID = "other-pane" },
		"not_codex": func(f *refreshFixture) {
			f.exec("UPDATE bots SET kind='claude' WHERE id=?", f.bot)
		},
	}
	for name, change := range cases {
		f := newRefreshFixture(t, false)
		change(f)
		if _, ok := f.idle(NewCodexIdleBinds()); ok {
			t.Fatalf("%s: bound", name)
		}
		if got := f.native(); got != nil {
			t.Fatalf("%s: stored %q", name, *got)
		}
	}
}

func TestAnIdleCodexBindSkipsRunsThatAreBoundOrNotLive(t *testing.T) {
	for _, state := range []string{"stopping", "exited"} {
		f := newRefreshFixture(t, false)
		f.exec("UPDATE runs SET state=? WHERE id=?", state, f.run)
		if _, ok := f.idle(NewCodexIdleBinds()); ok || f.fake.gets != 0 {
			t.Fatalf("%s: bound=%v gets=%d", state, ok, f.fake.gets)
		}
	}
	f := newRefreshFixture(t, false)
	f.exec("UPDATE runs SET native_session_id='existing' WHERE id=?", f.run)
	if _, ok := f.idle(NewCodexIdleBinds()); ok || f.fake.gets != 0 {
		t.Fatalf("bound run asked again: %v %d", ok, f.fake.gets)
	}
}

func TestAnIdleCodexBindIsThrottledPerRun(t *testing.T) {
	f := newRefreshFixture(t, false)
	binds := NewCodexIdleBinds()
	f.exec("UPDATE runs SET terminal_id='some-other-terminal' WHERE id=?", f.run)
	if _, ok := f.idle(binds); ok {
		t.Fatal("bound with a mismatched terminal")
	}
	f.exec("UPDATE runs SET terminal_id=? WHERE id=?", refreshTerminal, f.run)
	if _, ok := f.idle(binds); ok || f.native() != nil || f.fake.gets != 1 {
		t.Fatalf("retried inside the throttle window: %v gets=%d", ok, f.fake.gets)
	}
	f.clock.Advance(CodexIdleBindEvery)
	if _, ok := f.idle(binds); !ok {
		t.Fatal("not retried after the throttle window")
	}
	if got := f.native(); got == nil || *got != refreshSession {
		t.Fatalf("stored %v", got)
	}
}

func TestIdleCodexBindThrottlePrunesStaleRuns(t *testing.T) {
	binds := NewCodexIdleBinds()
	for range codexIdleBindKeep + 1 {
		if !binds.due(db.NewULID(), 0) {
			t.Fatal("first attempt throttled")
		}
	}
	later := ports.MonoTime(CodexIdleBindEvery)
	if !binds.due("fresh", later) {
		t.Fatal("fresh run throttled")
	}
	if len(binds.entries) != 1 {
		t.Fatalf("stale entries kept: %d", len(binds.entries))
	}
	if binds.due("fresh", later+1) {
		t.Fatal("fresh run not throttled")
	}
}

func TestIdleCodexBindBacksOffPerRunUpToCap(t *testing.T) {
	f := newRefreshFixture(t, false)
	f.fake.agent.AgentSession = nil
	binds := NewCodexIdleBinds()

	if _, ok := f.idle(binds); ok || f.fake.gets != 1 {
		t.Fatalf("first attempt: ok=%v gets=%d", ok, f.fake.gets)
	}

	steps := []time.Duration{
		30 * time.Second,
		1 * time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		10 * time.Minute,
		10 * time.Minute,
	}
	for i, wait := range steps {
		wantGets := i + 1
		f.clock.Advance(wait - time.Second)
		if _, ok := f.idle(binds); ok || f.fake.gets != wantGets {
			t.Fatalf("step %d before %v: ok=%v gets=%d want=%d", i, wait, ok, f.fake.gets, wantGets)
		}
		f.clock.Advance(time.Second)
		if _, ok := f.idle(binds); ok || f.fake.gets != wantGets+1 {
			t.Fatalf("step %d at %v: ok=%v gets=%d want=%d", i, wait, ok, f.fake.gets, wantGets+1)
		}
	}

	otherRun := f.fakeRun(f.fbEnv.bot("other-codex", "codex"))
	if !binds.due(otherRun, f.clock.MonoNow()) {
		t.Fatal("independent run was throttled by another run's backoff")
	}
}

func TestIdleCodexBindResetsOnTurnStartAndAgentInfoChange(t *testing.T) {
	t.Run("turn_start_reset", func(t *testing.T) {
		f := newRefreshFixture(t, false)
		f.fake.agent.AgentSession = nil
		binds := NewCodexIdleBinds()

		f.idle(binds)
		f.clock.Advance(30 * time.Second)
		f.idle(binds)
		if f.fake.gets != 2 {
			t.Fatalf("gets=%d want 2", f.fake.gets)
		}

		f.clock.Advance(10 * time.Second)
		f.idle(binds)
		if f.fake.gets != 2 {
			t.Fatalf("retried during 1m backoff: gets=%d", f.fake.gets)
		}

		binds.Reset(f.run)
		f.idle(binds)
		if f.fake.gets != 3 {
			t.Fatalf("did not retry immediately after Reset: gets=%d", f.fake.gets)
		}

		f.clock.Advance(29 * time.Second)
		f.idle(binds)
		if f.fake.gets != 3 {
			t.Fatalf("did not restart 30s backoff after Reset: gets=%d", f.fake.gets)
		}
		f.clock.Advance(time.Second)
		f.idle(binds)
		if f.fake.gets != 4 {
			t.Fatalf("did not retry after fresh 30s window: gets=%d", f.fake.gets)
		}
	})

	t.Run("arm_progress_resets_backoff", func(t *testing.T) {
		e := newEnv(t)
		binds := NewCodexIdleBinds()
		e.s.d.CodexIdle = binds
		now := e.clock.MonoNow()
		if !binds.due("r", now) {
			t.Fatal("first attempt throttled")
		}
		if binds.due("r", now+ports.MonoTime(time.Second)) {
			t.Fatal("second attempt not throttled")
		}
		e.arm()
		if !binds.due("r", now+ports.MonoTime(2*time.Second)) {
			t.Fatal("ArmProgress did not reset backoff")
		}
	})

	t.Run("observe_status_only_resets_on_change", func(t *testing.T) {
		f := newRefreshFixture(t, false)
		f.fake.agent.AgentSession = nil
		binds := NewCodexIdleBinds()

		f.idle(binds)
		f.clock.Advance(30 * time.Second)
		f.idle(binds)
		if f.fake.gets != 2 {
			t.Fatalf("gets=%d want 2", f.fake.gets)
		}

		binds.ObserveStatus(f.run, "idle")
		f.clock.Advance(5 * time.Second)
		f.idle(binds)
		if f.fake.gets != 2 {
			t.Fatalf("unchanged status reset backoff: gets=%d", f.fake.gets)
		}

		binds.ObserveStatus(f.run, "working")
		f.idle(binds)
		if f.fake.gets != 3 {
			t.Fatalf("status change did not reset backoff: gets=%d", f.fake.gets)
		}
	})

	t.Run("run_agent_status_change_in_refresh", func(t *testing.T) {
		f := newRefreshFixture(t, false)
		f.fake.agent.AgentSession = nil
		binds := NewCodexIdleBinds()

		f.idle(binds)
		f.clock.Advance(30 * time.Second)
		f.idle(binds)
		if f.fake.gets != 2 {
			t.Fatalf("gets=%d want 2", f.fake.gets)
		}

		f.exec("UPDATE runs SET agent_status='working' WHERE id=?", f.run)
		f.idle(binds)
		if f.fake.gets != 3 {
			t.Fatalf("run agent_status change did not reset backoff: gets=%d", f.fake.gets)
		}
	})

	t.Run("herdr_agent_info_change_resets_delay", func(t *testing.T) {
		f := newRefreshFixture(t, false)
		f.fake.agent.AgentSession = nil
		binds := NewCodexIdleBinds()

		f.idle(binds)
		f.clock.Advance(30 * time.Second)
		f.fake.agent.Status = "working"
		f.idle(binds)
		if f.fake.gets != 2 {
			t.Fatalf("gets=%d want 2", f.fake.gets)
		}

		f.clock.Advance(30 * time.Second)
		f.idle(binds)
		if f.fake.gets != 3 {
			t.Fatalf("herdr agent info change did not reset delay to 30s: gets=%d", f.fake.gets)
		}
	})

	t.Run("retain_runs_prunes_inactive", func(t *testing.T) {
		binds := NewCodexIdleBinds()
		binds.due("keep", 0)
		binds.due("drop", 0)
		binds.RetainRuns([]ports.RunID{"keep"})
		if len(binds.entries) != 1 || binds.entries["keep"] == nil {
			t.Fatalf("unexpected entries after RetainRuns: %v", binds.entries)
		}
	})
}

func TestIdleCodexBindLogsFirstMissAndStateChangesOnly(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	f := newRefreshFixture(t, false)
	f.fake.agent.AgentSession = nil
	binds := NewCodexIdleBinds()

	countReason := func(reason string) int {
		want := "reason=" + reason
		n := 0
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, "codex native session idle bind") && strings.Contains(line, want) {
				n++
			}
		}
		return n
	}

	f.idle(binds)
	if got := countReason("not_proven"); got != 1 {
		t.Fatalf("first miss logged %d times, want 1:\n%s", got, buf.String())
	}

	f.clock.Advance(30 * time.Second)
	f.idle(binds)
	f.clock.Advance(1 * time.Minute)
	f.idle(binds)
	binds.Reset(f.run)
	f.idle(binds)
	if f.fake.gets != 4 {
		t.Fatalf("gets=%d want 4", f.fake.gets)
	}
	if got := countReason("not_proven"); got != 1 {
		t.Fatalf("repeated misses logged %d times, want 1:\n%s", got, buf.String())
	}

	kind := "id"
	f.fake.agent.AgentSession = &ports.HerdrAgentSession{Kind: &kind, Value: refreshSession}
	f.fake.runErr = errors.New("db busy")
	binds.Reset(f.run)
	f.idle(binds)
	if got := countReason("read_or_write_failed"); got != 1 {
		t.Fatalf("first error state change logged %d times, want 1:\n%s", got, buf.String())
	}
	binds.Reset(f.run)
	f.idle(binds)
	if got := countReason("read_or_write_failed"); got != 1 {
		t.Fatalf("repeated error logged %d times, want 1:\n%s", got, buf.String())
	}

	f.fake.runErr = nil
	f.fake.agent.AgentSession = nil
	binds.Reset(f.run)
	f.idle(binds)
	if got := countReason("not_proven"); got != 2 {
		t.Fatalf("return to not_proven logged %d times, want 2:\n%s", got, buf.String())
	}

	f.fake.agent.AgentSession = &ports.HerdrAgentSession{Kind: &kind, Value: refreshSession}
	binds.Reset(f.run)
	if _, ok := f.idle(binds); !ok {
		t.Fatal("expected bind to succeed")
	}
	if got := countReason("bound"); got != 1 {
		t.Fatalf("bound state change logged %d times, want 1:\n%s", got, buf.String())
	}
}
