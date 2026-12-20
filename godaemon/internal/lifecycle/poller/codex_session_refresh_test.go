package poller

import (
	"context"
	"errors"
	"log/slog"
	"sync"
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
	runErr   error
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
	if f.runErr != nil {
		return true, f.runErr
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
		binds.noteMiss(db.NewULID(), 0, "", false, "not_proven")
	}
	later := ports.MonoTime(CodexIdleBindEvery)
	if !binds.due("fresh", later) {
		t.Fatal("fresh run throttled")
	}
	binds.noteMiss("fresh", later, "", false, "not_proven")
	if len(binds.runs) != 1 {
		t.Fatalf("stale entries kept: %d", len(binds.runs))
	}
	if binds.due("fresh", later+1) {
		t.Fatal("fresh run not throttled")
	}
}

func TestAnIdleCodexBindBacksOffPerRun(t *testing.T) {
	f := newRefreshFixture(t, false)
	f.exec("UPDATE runs SET terminal_id='some-other-terminal' WHERE id=?", f.run)
	binds := NewCodexIdleBinds()
	delays := []time.Duration{
		0,
		CodexIdleBindEvery,
		2 * CodexIdleBindEvery,
		4 * CodexIdleBindEvery,
		8 * CodexIdleBindEvery,
		16 * CodexIdleBindEvery,
		codexIdleBindMax,
		codexIdleBindMax,
	}
	for i, d := range delays {
		if i > 0 {
			f.clock.Advance(d - time.Second)
			if _, ok := f.idle(binds); ok || f.fake.gets != i {
				t.Fatalf("attempt %d fired before its delay: bound=%v gets=%d", i, ok, f.fake.gets)
			}
			f.clock.Advance(time.Second)
		}
		if _, ok := f.idle(binds); ok || f.fake.gets != i+1 {
			t.Fatalf("attempt %d: bound=%v gets=%d", i, ok, f.fake.gets)
		}
	}
}

func TestAnIdleCodexBindResetReprobesImmediately(t *testing.T) {
	f := newRefreshFixture(t, false)
	f.exec("UPDATE runs SET terminal_id='some-other-terminal' WHERE id=?", f.run)
	binds := NewCodexIdleBinds()
	if _, ok := f.idle(binds); ok || f.fake.gets != 1 {
		t.Fatalf("first attempt: bound=%v gets=%d", ok, f.fake.gets)
	}
	if _, ok := f.idle(binds); ok || f.fake.gets != 1 {
		t.Fatalf("retry inside backoff: bound=%v gets=%d", ok, f.fake.gets)
	}
	binds.Reset(f.run)
	if _, ok := f.idle(binds); ok || f.fake.gets != 2 {
		t.Fatalf("no immediate retry after reset: bound=%v gets=%d", ok, f.fake.gets)
	}
}

func TestAnIdleCodexBindAgentChangeResetsBackoff(t *testing.T) {
	f := newRefreshFixture(t, false)
	f.exec("UPDATE runs SET terminal_id='some-other-terminal' WHERE id=?", f.run)
	binds := NewCodexIdleBinds()
	if _, ok := f.idle(binds); ok || f.fake.gets != 1 {
		t.Fatalf("first attempt: bound=%v gets=%d", ok, f.fake.gets)
	}
	f.clock.Advance(CodexIdleBindEvery)
	f.fake.agent.Status = "working"
	if _, ok := f.idle(binds); ok || f.fake.gets != 2 {
		t.Fatalf("second attempt: bound=%v gets=%d", ok, f.fake.gets)
	}
	f.clock.Advance(CodexIdleBindEvery - time.Second)
	if _, ok := f.idle(binds); ok || f.fake.gets != 2 {
		t.Fatalf("retry inside the reset backoff: bound=%v gets=%d", ok, f.fake.gets)
	}
	f.clock.Advance(time.Second)
	if _, ok := f.idle(binds); ok || f.fake.gets != 3 {
		t.Fatalf("no retry after the reset delay: bound=%v gets=%d", ok, f.fake.gets)
	}
}

type slogCapture struct {
	mu      sync.Mutex
	records []slog.Record
}

func (c *slogCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *slogCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, r)
	return nil
}

func (c *slogCapture) WithAttrs([]slog.Attr) slog.Handler { return c }

func (c *slogCapture) WithGroup(string) slog.Handler { return c }

func (c *slogCapture) reasons(message string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, r := range c.records {
		if r.Message != message {
			continue
		}
		reason := ""
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "reason" {
				reason = a.Value.String()
			}
			return true
		})
		out = append(out, reason)
	}
	return out
}

func TestAnIdleCodexBindLogsTheFirstMissAndStateChangesOnly(t *testing.T) {
	f := newRefreshFixture(t, false)
	f.exec("UPDATE runs SET terminal_id='some-other-terminal' WHERE id=?", f.run)
	binds := NewCodexIdleBinds()
	cap := &slogCapture{}
	slog.SetDefault(slog.New(cap))
	defer slog.SetDefault(slog.New(slog.DiscardHandler))
	const message = "codex native session idle bind"
	if _, ok := f.idle(binds); ok {
		t.Fatal("bound with a mismatched terminal")
	}
	if got := cap.reasons(message); len(got) != 1 || got[0] != "not_proven" {
		t.Fatalf("first miss: %v", got)
	}
	f.clock.Advance(CodexIdleBindEvery)
	if _, ok := f.idle(binds); ok {
		t.Fatal("bound with a mismatched terminal")
	}
	if got := cap.reasons(message); len(got) != 1 {
		t.Fatalf("repeated miss logged again: %v", got)
	}
	f.exec("UPDATE runs SET terminal_id=? WHERE id=?", refreshTerminal, f.run)
	f.fake.runErr = errors.New("write failed")
	f.clock.Advance(2 * CodexIdleBindEvery)
	if _, ok := f.idle(binds); ok {
		t.Fatal("bound while writes fail")
	}
	if got := cap.reasons(message); len(got) != 2 || got[1] != "read_or_write_failed" {
		t.Fatalf("reason change: %v", got)
	}
	f.fake.runErr = nil
	f.clock.Advance(4 * CodexIdleBindEvery)
	if _, ok := f.idle(binds); !ok {
		t.Fatal("not bound after the terminal matched")
	}
	if got := cap.reasons(message); len(got) != 3 || got[2] != "bound" {
		t.Fatalf("bind: %v", got)
	}
}
