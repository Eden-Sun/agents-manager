package idlesleep

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type stopMode int

const (
	stopOK stopMode = iota
	stopUncommitted
	stopRefused
	stopUnconfirmed
)

type fakeTurns struct {
	s         *db.CoreStore
	mu        sync.Mutex
	stop      stopMode
	starts    []ports.StartOpts
	startErrs []error
	stops     int
}

func (f *fakeTurns) setRunState(ctx context.Context, botID, state string) error {
	return f.s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET state=? WHERE bot_id=? AND state IN ('starting','running','stopping')", state, botID)
		return err
	})
}

func (f *fakeTurns) StopBotLockedIfIdle(ctx context.Context, guard ports.BotLockGuard) (bool, error) {
	f.mu.Lock()
	f.stops++
	mode := f.stop
	f.mu.Unlock()
	bot := string(guard.BotID())
	switch mode {
	case stopOK:
	case stopUncommitted:
		if err := f.setRunState(ctx, bot, "stopping"); err != nil {
			return false, err
		}
		return false, &ports.LcError{Kind: ports.LcUncommitted, Message: "stop_state_uncommitted"}
	case stopRefused:
		return false, &ports.LcError{Kind: ports.LcConflict, Message: "injected: cannot write runs.state = stopping"}
	case stopUnconfirmed:
		if err := f.setRunState(ctx, bot, "stopping"); err != nil {
			return false, err
		}
		return false, &ports.LcError{Kind: ports.LcUnavailable, Message: "stop_not_confirmed"}
	}
	return true, f.setRunState(ctx, bot, "stopped")
}

func (f *fakeTurns) StartBotLockedWith(ctx context.Context, guard ports.BotLockGuard, opts ports.StartOpts) (ports.RunID, error) {
	f.mu.Lock()
	f.starts = append(f.starts, opts)
	var err error
	if len(f.startErrs) > 0 {
		err, f.startErrs = f.startErrs[0], f.startErrs[1:]
	}
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	id := db.NewULID()
	werr := f.s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO runs (id,bot_id,state,agent_status,native_session_id,started_at) VALUES (?,?,'running','idle',?,?)",
			id, string(guard.BotID()), opts.ResumeSession, db.Now())
		return err
	})
	return ports.RunID(id), werr
}

func (f *fakeTurns) InsertMessage(ctx context.Context, conversationID string, turnID *ports.TurnID, role, content, source string, incomplete bool, snapshot *string) (ports.MessageRecord, error) {
	id := db.NewULID()
	err := f.s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,?,?,?,?,?)", id, conversationID, role, content, source, db.Now())
		return err
	})
	return ports.MessageRecord{ID: id, ConversationID: conversationID, Role: role, Content: content, Source: source}, err
}

func (f *fakeTurns) startedWithResume(sid string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, o := range f.starts {
		if o.ResumeNative && o.ResumeSession != nil && *o.ResumeSession == sid {
			return true
		}
	}
	return false
}

type fakePanes struct {
	mu   sync.Mutex
	pids map[string]int64
	err  error
}

func (p *fakePanes) PaneShell(ctx context.Context, run db.Run, pane string) (ports.HerdrPaneShell, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return ports.HerdrPaneShell{}, p.err
	}
	out := ports.HerdrPaneShell{}
	if pid, ok := p.pids[pane]; ok {
		out.ShellPID = &pid
	}
	return out, nil
}

type fakeProbes struct {
	mu   sync.Mutex
	tree string
	err  error
}

func (p *fakeProbes) ProcessDump(ctx context.Context, host ports.HostID) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tree, p.err
}

type fakeJobs struct {
	mu   sync.Mutex
	runs map[string]uint32
}

func (j *fakeJobs) BackgroundJobsKnown(runID ports.RunID) (uint32, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	n, ok := j.runs[string(runID)]
	return n, ok
}

func (j *fakeJobs) record(runID string, n uint32) {
	j.mu.Lock()
	j.runs[runID] = n
	j.mu.Unlock()
}

type env struct {
	t      *testing.T
	s      *db.CoreStore
	close  func()
	turns  *fakeTurns
	panes  *fakePanes
	probes *fakeProbes
	jobs   *fakeJobs
	race   sync.Map
	d      Deps
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, closeDB := shadowStoreCloser(t)
	t.Cleanup(func() { RetainRuns(nil) })
	e := &env{t: t, s: s, close: closeDB, turns: &fakeTurns{s: s}, panes: &fakePanes{pids: map[string]int64{}}, probes: &fakeProbes{}, jobs: &fakeJobs{runs: map[string]uint32{}}}
	e.d = Deps{
		Store:      s,
		Locks:      portstest.NewFakeBotLock(),
		Turns:      e.turns,
		Probes:     e.probes,
		Background: e.jobs,
		Panes:      e.panes,
		RacePoint: func(point, botID string) {
			if f, ok := e.race.Load(point + "|" + botID); ok {
				f.(func())()
			}
		},
	}
	return e
}

func (e *env) arm(point, botID string, f func()) {
	var once sync.Once
	e.race.Store(point+"|"+botID, func() { once.Do(f) })
}

const shellPID = 4242

func (e *env) idleBot(name string) (string, string) {
	e.t.Helper()
	bot, run := "bot-"+name, "run-"+name
	seedBot(e.t, e.s, bot, name)
	execSQL(e.t, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,pane_id,native_session_id,started_at) VALUES (?,?,'running','idle',?,'sid-1',?)",
		run, bot, "pane-"+bot, time.Now().Add(-120*time.Minute).UTC().Format(time.RFC3339))
	return bot, run
}

func (e *env) provablyNoBackgroundWork(bot string) {
	e.panes.mu.Lock()
	e.panes.pids["pane-"+bot] = shellPID
	e.panes.mu.Unlock()
	e.probes.mu.Lock()
	e.probes.tree = fmt.Sprintf("  900     1  4000 herdr\n %d   900  8000 -zsh\n 4300 %d 900000 /usr/local/bin/claude\n", shellPID, shellPID)
	e.probes.mu.Unlock()
}

func (e *env) candidate(bot string) Cand {
	e.t.Helper()
	cs, err := e.d.Candidates(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	for _, c := range cs {
		if c.BotID == bot {
			return c
		}
	}
	e.t.Fatalf("%s not in candidates", bot)
	return Cand{}
}

func (e *env) staleCand(bot string) Cand {
	e.t.Helper()
	c := e.candidate(bot)
	if Decide(c, 90) != SkipNone {
		e.t.Fatalf("precondition: %s idle, got %s", bot, Decide(c, 90).Code())
	}
	return c
}

func (e *env) asleep(bot string) *SleepMarker {
	e.t.Helper()
	m, err := readAsleep(context.Background(), e.s, bot)
	if err != nil {
		return nil
	}
	return m
}

func (e *env) assertLeftRunning(bot, why string) {
	e.t.Helper()
	if e.asleep(bot) != nil {
		e.t.Fatalf("%s: must not leave a sleep marker", why)
	}
	if activeRun(e.t, e.s, bot) == nil {
		e.t.Fatalf("%s: run must stay alive", why)
	}
}

func (e *env) runState(run string) string {
	e.t.Helper()
	var st string
	if err := e.s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT state FROM runs WHERE id=?", run)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return errors.New("no run")
		}
		return rows.Scan(&st)
	}); err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *env) wake(bot string) (bool, error) {
	return e.d.Wake(context.Background(), bot, "測試")
}

func (e *env) conv(bot string) string {
	e.t.Helper()
	c, err := db.EnsureConversationID(context.Background(), e.s, bot)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}
