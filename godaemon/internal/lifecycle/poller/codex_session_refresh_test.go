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
	f.fake.agent.AgentSession = nil
	if _, ok := f.idle(binds); ok {
		t.Fatal("bound without a session")
	}
	kind := "id"
	f.fake.agent.AgentSession = &ports.HerdrAgentSession{Kind: &kind, Value: refreshSession}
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
		id := db.NewULID()
		if !binds.claim(db.Run{ID: id}, 0) {
			t.Fatal("first attempt throttled")
		}
		binds.finish(db.Run{ID: id}, 0, nil, "not_proven")
	}
	later := ports.MonoTime(CodexIdleBindEvery)
	fresh := db.Run{ID: "fresh"}
	if !binds.claim(fresh, later) {
		t.Fatal("fresh run throttled")
	}
	binds.finish(fresh, later, nil, "not_proven")
	if len(binds.entries) != 1 {
		t.Fatalf("stale entries kept: %d", len(binds.entries))
	}
	if binds.claim(fresh, later+1) {
		t.Fatal("fresh run not throttled")
	}
}

func TestIdleCodexBindBacksOffDoublingUpToTheCap(t *testing.T) {
	f := newRefreshFixture(t, false)
	binds := NewCodexIdleBinds()
	f.fake.agent.AgentSession = nil

	if _, ok := f.idle(binds); ok || f.fake.gets != 1 {
		t.Fatalf("initial attempt: ok=%v gets=%d", ok, f.fake.gets)
	}
	wantGets := 1
	for _, gap := range []time.Duration{
		30 * time.Second,
		time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		10 * time.Minute,
		10 * time.Minute,
	} {
		f.clock.Advance(gap - time.Second)
		if _, ok := f.idle(binds); ok || f.fake.gets != wantGets {
			t.Fatalf("gap=%v early: ok=%v gets=%d want=%d", gap, ok, f.fake.gets, wantGets)
		}
		f.clock.Advance(time.Second)
		wantGets++
		if _, ok := f.idle(binds); ok || f.fake.gets != wantGets {
			t.Fatalf("gap=%v due: ok=%v gets=%d want=%d", gap, ok, f.fake.gets, wantGets)
		}
	}
}

func TestIdleCodexBindResetsBackoffOnTurnStartOrAgentAndRunChanges(t *testing.T) {
	t.Run("turn_start_via_progress_poller", func(t *testing.T) {
		f := newRefreshFixture(t, false)
		binds := NewCodexIdleBinds()
		f.fake.agent.AgentSession = nil

		f.idle(binds)
		f.clock.Advance(CodexIdleBindEvery)
		f.idle(binds)
		f.clock.Advance(time.Minute)
		f.idle(binds)
		if f.fake.gets != 3 {
			t.Fatalf("gets=%d, want 3", f.fake.gets)
		}

		e := newEnv(t)
		e.s.d.CodexIdle = binds
		e.s.ArmProgress(f.ctx, ports.RunID(f.run), ports.BotID(f.bot), ports.TurnID(f.turn))
		e.tasks.Stop()
		e.tasks.Wait()

		kind := "id"
		f.fake.agent.AgentSession = &ports.HerdrAgentSession{Kind: &kind, Value: refreshSession}
		if _, ok := f.idle(binds); !ok || f.fake.gets != 4 {
			t.Fatalf("after ArmProgress reset: ok=%v gets=%d", ok, f.fake.gets)
		}
	})

	t.Run("run_identity_changes", func(t *testing.T) {
		f := newRefreshFixture(t, false)
		binds := NewCodexIdleBinds()
		f.fake.agent.AgentSession = nil

		f.idle(binds)
		f.clock.Advance(CodexIdleBindEvery)
		f.idle(binds)
		if f.fake.gets != 2 {
			t.Fatalf("gets=%d, want 2", f.fake.gets)
		}
		f.clock.Advance(10 * time.Second)
		if _, ok := f.idle(binds); ok || f.fake.gets != 2 {
			t.Fatalf("expected backoff before 1m: gets=%d", f.fake.gets)
		}

		nextTerm := "terminal-replaced"
		f.exec("UPDATE runs SET terminal_id=? WHERE id=?", nextTerm, f.run)
		f.fake.agent.TerminalID = &nextTerm
		if _, ok := f.idle(binds); ok || f.fake.gets != 3 {
			t.Fatalf("run terminal change did not reset immediately: ok=%v gets=%d", ok, f.fake.gets)
		}
		f.clock.Advance(CodexIdleBindEvery - time.Second)
		if _, ok := f.idle(binds); ok || f.fake.gets != 3 {
			t.Fatalf("retried before 30s after reset: gets=%d", f.fake.gets)
		}
		f.clock.Advance(time.Second)
		if _, ok := f.idle(binds); ok || f.fake.gets != 4 {
			t.Fatalf("not retried at 30s after reset: gets=%d", f.fake.gets)
		}
	})

	t.Run("pane_agent_info_changes", func(t *testing.T) {
		f := newRefreshFixture(t, false)
		binds := NewCodexIdleBinds()
		f.fake.agent.AgentSession = nil

		f.idle(binds)
		f.clock.Advance(CodexIdleBindEvery)
		f.idle(binds)
		f.clock.Advance(time.Minute)
		f.idle(binds)
		if f.fake.gets != 3 {
			t.Fatalf("gets=%d, want 3", f.fake.gets)
		}
		f.fake.agent.Status = "working"
		f.clock.Advance(2 * time.Minute)
		if _, ok := f.idle(binds); ok || f.fake.gets != 4 {
			t.Fatalf("due at 2m: gets=%d", f.fake.gets)
		}
		f.clock.Advance(CodexIdleBindEvery - time.Second)
		if _, ok := f.idle(binds); ok || f.fake.gets != 4 {
			t.Fatalf("retried before 30s after agent info change: gets=%d", f.fake.gets)
		}
		f.clock.Advance(time.Second)
		if _, ok := f.idle(binds); ok || f.fake.gets != 5 {
			t.Fatalf("agent info change did not reset backoff to 30s: gets=%d", f.fake.gets)
		}
	})
}

func TestIdleCodexBindLogsFirstMissAndStateChangesOnly(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	lines := func() []string {
		raw := strings.TrimSpace(buf.String())
		if raw == "" {
			return nil
		}
		return strings.Split(raw, "\n")
	}

	f := newRefreshFixture(t, false)
	binds := NewCodexIdleBinds()
	f.fake.agent.AgentSession = nil

	f.idle(binds)
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], "reason=not_proven") {
		t.Fatalf("first miss logs=%v", got)
	}

	f.clock.Advance(CodexIdleBindEvery)
	f.idle(binds)
	f.clock.Advance(time.Minute)
	f.idle(binds)
	if got := lines(); len(got) != 1 {
		t.Fatalf("repeated not_proven logged again: %v", got)
	}

	binds.Reset(f.run)
	f.idle(binds)
	if got := lines(); len(got) != 1 {
		t.Fatalf("reset with unchanged not_proven logged again: %v", got)
	}

	run := f.loadRun()
	f.store = nil
	f.clock.Advance(CodexIdleBindEvery)
	binds.Refresh(f.ctx, f.store, f.clock, f.fake, run)
	if got := lines(); len(got) != 2 || !strings.Contains(got[1], "reason=read_or_write_failed") {
		t.Fatalf("state change to error logs=%v", got)
	}

	f.clock.Advance(time.Minute)
	binds.Refresh(f.ctx, f.store, f.clock, f.fake, run)
	if got := lines(); len(got) != 2 {
		t.Fatalf("repeated read_or_write_failed logged again: %v", got)
	}

	f2 := newRefreshFixture(t, false)
	f2.fake.agent.AgentSession = nil
	buf.Reset()
	f2.idle(binds)
	kind := "id"
	f2.fake.agent.AgentSession = &ports.HerdrAgentSession{Kind: &kind, Value: refreshSession}
	f2.clock.Advance(CodexIdleBindEvery)
	if _, ok := f2.idle(binds); !ok {
		t.Fatal("expected bind to succeed")
	}
	got := lines()
	if len(got) != 2 || !strings.Contains(got[0], "reason=not_proven") || !strings.Contains(got[1], "reason=bound") {
		t.Fatalf("miss then bound logs=%v", got)
	}
}
