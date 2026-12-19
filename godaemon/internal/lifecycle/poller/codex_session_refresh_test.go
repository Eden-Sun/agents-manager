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
	for range codexIdleBindKeep {
		if !binds.due(db.NewULID(), 0) {
			t.Fatal("first attempt throttled")
		}
	}
	later := ports.MonoTime(CodexIdleBindEvery + CodexIdleBindMax)
	if !binds.due("fresh", later) {
		t.Fatal("fresh run throttled")
	}
	if len(binds.runs) != 1 {
		t.Fatalf("stale entries kept: %d", len(binds.runs))
	}
	if binds.due("fresh", later+1) {
		t.Fatal("fresh run not throttled")
	}
}

func unboundRefreshFixture(t *testing.T) *refreshFixture {
	f := newRefreshFixture(t, false)
	f.exec("DELETE FROM turns WHERE run_id=?", f.run)
	f.fake.agent.AgentSession = nil
	return f
}

func (f *refreshFixture) attemptsOver(binds *CodexIdleBinds, span time.Duration) []time.Duration {
	f.t.Helper()
	var at []time.Duration
	for elapsed := time.Duration(0); elapsed <= span; elapsed += time.Second {
		before := f.fake.gets
		if _, ok := f.idle(binds); ok {
			f.t.Fatalf("bound without a session at %s", elapsed)
		}
		if f.fake.gets != before {
			at = append(at, elapsed)
		}
		f.clock.Advance(time.Second)
	}
	return at
}

func gaps(at []time.Duration) []time.Duration {
	var out []time.Duration
	for i := 1; i < len(at); i++ {
		out = append(out, at[i]-at[i-1])
	}
	return out
}

func TestAnUnprovenIdleCodexBindBacksOffUpToTheCap(t *testing.T) {
	f := unboundRefreshFixture(t)
	got := gaps(f.attemptsOver(NewCodexIdleBinds(), 46*time.Minute))
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	if len(got) != len(want) {
		t.Fatalf("gaps %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("gaps %v, want %v", got, want)
		}
	}
}

func TestAnIdleCodexBindBackoffResetsWhenATurnStarts(t *testing.T) {
	f := unboundRefreshFixture(t)
	binds := NewCodexIdleBinds()
	f.attemptsOver(binds, 4*time.Minute)
	gets := f.fake.gets
	if _, ok := f.idle(binds); ok || f.fake.gets != gets {
		t.Fatalf("attempted inside the backoff: gets=%d", f.fake.gets)
	}
	binds.TurnStarted(f.run)
	if f.idle(binds); f.fake.gets != gets+1 {
		t.Fatalf("not retried after a turn started: gets=%d", f.fake.gets)
	}
	if got := f.attemptsOver(binds, 2*time.Minute); len(got) != 2 || got[0] != CodexIdleBindEvery || got[1] != 90*time.Second {
		t.Fatalf("backoff did not restart from the base: %v", got)
	}
}

func TestAnIdleCodexBindBackoffResetsWhenThePaneAgentChanges(t *testing.T) {
	f := unboundRefreshFixture(t)
	binds := NewCodexIdleBinds()
	f.attemptsOver(binds, 8*time.Minute)
	f.fake.agent.Status = "working"
	at := f.attemptsOver(binds, 20*time.Minute)
	got := gaps(at)
	if len(got) < 2 || got[0] != CodexIdleBindEvery || got[1] != time.Minute {
		t.Fatalf("backoff did not restart after the agent changed: %v", got)
	}
	kind := "id"
	f.fake.agent.AgentSession = &ports.HerdrAgentSession{Kind: &kind, Value: refreshSession}
	f.clock.Advance(CodexIdleBindMax)
	if _, ok := f.idle(binds); !ok {
		t.Fatal("not bound once the session appeared")
	}
	if _, ok := binds.runs[f.run]; ok {
		t.Fatal("bound run kept its backoff")
	}
}

func TestAnIdleCodexBindLogsTheFirstMissAndThenOnlyChanges(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.DiscardHandler)) })
	lines := func() int { return strings.Count(buf.String(), "codex native session idle bind") }
	f := unboundRefreshFixture(t)
	binds := NewCodexIdleBinds()
	f.attemptsOver(binds, 30*time.Minute)
	if f.fake.gets < 5 || lines() != 1 {
		t.Fatalf("gets=%d lines=%d", f.fake.gets, lines())
	}
	f.fake.agent.Status = "working"
	f.attemptsOver(binds, 10*time.Minute)
	if lines() != 2 {
		t.Fatalf("state change logged %d lines", lines())
	}
	binds.TurnStarted(f.run)
	f.attemptsOver(binds, 5*time.Minute)
	if lines() != 2 {
		t.Fatalf("an unchanged miss after a turn logged %d lines", lines())
	}
	kind := "id"
	f.fake.agent.AgentSession = &ports.HerdrAgentSession{Kind: &kind, Value: refreshSession}
	f.clock.Advance(CodexIdleBindMax)
	if _, ok := f.idle(binds); !ok || lines() != 3 || !strings.Contains(buf.String(), "reason=bound") {
		t.Fatalf("bind not logged: %v\n%s", ok, buf.String())
	}
}
