package codexasync

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const observeSeed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t'),('pr','/pr','pr','m4p','t');`

const collapsedOne = "• Working (39s • esc to interrupt)\n• Queued follow-up inputs\n  ? 1 question · 7s\n    shift+← to answer\n› Ask Codex to do anything\n"

type fakeSessions struct {
	mu     sync.Mutex
	live   map[string][]string
	onLive func()
}

func (f *fakeSessions) LiveSession(_ context.Context, _ db.Run, pane string) (string, bool) {
	f.mu.Lock()
	on := f.onLive
	f.onLive = nil
	f.mu.Unlock()
	if on != nil {
		on()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	q := f.live[pane]
	if len(q) == 0 {
		return "", false
	}
	s := q[0]
	if len(q) > 1 {
		f.live[pane] = q[1:]
	}
	return s, s != ""
}

type fakeRollouts struct {
	mu      sync.Mutex
	local   map[string]string
	remote  []AsyncQuestion
	failed  bool
	block   chan struct{}
	remotes int
}

func (f *fakeRollouts) LocalTail(_ context.Context, _ db.Bot, session string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.local[session]
	return s, ok
}

func (f *fakeRollouts) RemotePending(context.Context, db.Bot, db.Run, string, string) ([]AsyncQuestion, bool) {
	f.mu.Lock()
	f.remotes++
	block := f.block
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	return f.remote, f.remote != nil && !f.failed
}

type observeRig struct {
	t        *testing.T
	ctx      context.Context
	store    *db.CoreStore
	raw      *sql.DB
	panes    *portstest.FakeRunPaneReader
	sessions *fakeSessions
	rollouts *fakeRollouts
	tasks    *portstest.FakeBgTasks
	o        *Observer
	mu       sync.Mutex
	emits    int
}

func newObserveRig(t *testing.T) *observeRig {
	t.Helper()
	store, path := testdb.ShadowStore(t, observeSeed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { raw.Close() })
	g := &observeRig{t: t, ctx: context.Background(), store: store, raw: raw, panes: portstest.NewFakeRunPaneReader(),
		sessions: &fakeSessions{live: map[string][]string{}}, rollouts: &fakeRollouts{local: map[string]string{}}, tasks: &portstest.FakeBgTasks{}}
	g.o, err = New(g.ctx, Deps{Store: store, Panes: g.panes, Sessions: g.sessions, Rollouts: g.rollouts, Tasks: g.tasks,
		EmitBotStatus: func(context.Context, string) { g.mu.Lock(); g.emits++; g.mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *observeRig) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.raw.Exec(q, args...); err != nil {
		g.t.Fatal(q, err)
	}
}

func (g *observeRig) blockedRun(bot, kind, project, pane string) db.Run {
	g.t.Helper()
	g.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,?,?,?,?,'t')", bot, project, bot, kind, "h-"+bot)
	id := db.NewULID()
	g.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES (?,?,'running','blocked','ws-1',?, 'agent', 'test', ?)", id, bot, pane, db.Now())
	return g.run(id)
}

func (g *observeRig) run(id string) db.Run {
	g.t.Helper()
	var run *db.Run
	if err := g.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](g.ctx, q, id)
		return err
	}); err != nil || run == nil {
		g.t.Fatal(id, err)
	}
	return *run
}

func (g *observeRig) emitted() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.emits
}

func TestTheCollapsedPromptWithoutARolloutStillSaysThereIsAQuestion(t *testing.T) {
	g := newObserveRig(t)
	run := g.blockedRun("async-q", "codex", "p", "pane-async-q")
	g.panes.SetPlain("pane-async-q", collapsedOne)
	g.o.Observe(g.ctx, run)
	r, ok := g.o.Reason(run.ID)
	if !ok || !strings.Contains(r, "1 題非同步提問") || g.emitted() != 1 {
		t.Fatal(r, ok)
	}
	g.panes.SetPlain("pane-async-q", "› Ask Codex to do anything\n")
	g.o.Observe(g.ctx, run)
	if _, ok := g.o.Reason(run.ID); ok || g.emitted() != 2 {
		t.Fatal("cleared")
	}
}

func TestOnlyBlockedCodexRunsAreObserved(t *testing.T) {
	g := newObserveRig(t)
	run := g.blockedRun("async-q2", "codex", "p", "pane-async-q2")
	g.panes.SetPlain("pane-async-q2", collapsedOne)
	run.AgentStatus = "working"
	g.o.Observe(g.ctx, run)
	if _, ok := g.o.Reason(run.ID); ok {
		t.Fatal("working run observed")
	}
	cl := g.blockedRun("async-q3", "claude", "p", "pane-async-q3")
	g.panes.SetPlain("pane-async-q3", collapsedOne)
	g.o.Observe(g.ctx, cl)
	if _, ok := g.o.Reason(cl.ID); ok || g.emitted() != 0 {
		t.Fatal("claude run observed")
	}
}

func TestTheRolloutNamesTheQuestionAndAnUnchangedReasonIsNotReEmitted(t *testing.T) {
	g := newObserveRig(t)
	run := g.blockedRun("async-r", "codex", "p", "pane-async-r")
	g.panes.SetPlain("pane-async-r", collapsedOne)
	g.sessions.live["pane-async-r"] = []string{"sess-1"}
	g.rollouts.local["sess-1"] = ask("c1", titles("Which color?"))
	g.o.Observe(g.ctx, run)
	if r, _ := g.o.Reason(run.ID); r != "codex 提問等你回答：Which color?" {
		t.Fatal(r)
	}
	g.o.Observe(g.ctx, run)
	if g.emitted() != 1 {
		t.Fatal("same reason must not re-emit", g.emitted())
	}
}

func TestWithoutALiveSessionTheTitleMustBeOnScreen(t *testing.T) {
	g := newObserveRig(t)
	run := g.blockedRun("async-n", "codex", "p", "pane-async-n")
	g.exec("UPDATE runs SET native_session_id=' sess-n ' WHERE id=?", run.ID)
	run = g.run(run.ID)
	g.rollouts.local["sess-n"] = ask("c1", titles("Which color?"))
	g.panes.SetPlain("pane-async-n", collapsedOne)
	g.o.Observe(g.ctx, run)
	if r, _ := g.o.Reason(run.ID); !strings.Contains(r, "1 題非同步提問") {
		t.Fatal("native session without the title on screen degrades:", r)
	}
	g.panes.SetPlain("pane-async-n", "• Which color?\n"+collapsedOne)
	g.o.Observe(g.ctx, run)
	if r, _ := g.o.Reason(run.ID); r != "codex 提問等你回答：Which color?" {
		t.Fatal(r)
	}
}

func TestARunThatChangedDuringTheReadIsLeftAlone(t *testing.T) {
	g := newObserveRig(t)
	run := g.blockedRun("async-c", "codex", "p", "pane-async-c")
	g.panes.SetPlain("pane-async-c", collapsedOne)
	g.exec("UPDATE runs SET agent_status='working' WHERE id=?", run.ID)
	g.o.ObserveNow(g.ctx, db.Bot{ID: run.BotID, Kind: "codex"}, run)
	if _, ok := g.o.Reason(run.ID); ok || g.emitted() != 0 {
		t.Fatal("stale run must not get a reason")
	}
}

func TestARemoteRunIsObservedOffThePatrolOnceAtATimeAndRereadsTheScreen(t *testing.T) {
	g := newObserveRig(t)
	run := g.blockedRun("async-m", "codex", "pr", "pane-async-m")
	g.sessions.live["pane-async-m"] = []string{"sess-m"}
	g.rollouts.remote = []AsyncQuestion{q("c1", "Remote?")}
	g.rollouts.block = make(chan struct{})
	g.panes.EnqueuePlain("pane-async-m", collapsedOne, collapsedOne)
	g.o.Observe(g.ctx, run)
	g.o.Observe(g.ctx, run)
	deadline := time.Now().Add(5 * time.Second)
	for {
		g.rollouts.mu.Lock()
		n := g.rollouts.remotes
		g.rollouts.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(g.rollouts.block)
	g.tasks.Wait()
	if g.rollouts.remotes != 1 {
		t.Fatal("single flight per run", g.rollouts.remotes)
	}
	if r, _ := g.o.Reason(run.ID); r != "codex 提問等你回答：Remote?" {
		t.Fatal(r)
	}
	g.sessions.live["pane-async-m"] = []string{"sess-m", "sess-other"}
	g.rollouts.block = nil
	g.panes.EnqueuePlain("pane-async-m", collapsedOne, collapsedOne)
	g.o.Observe(g.ctx, run)
	g.tasks.Wait()
	if r, _ := g.o.Reason(run.ID); !strings.Contains(r, "1 題非同步提問") {
		t.Fatal("a session change between the two reads drops the rollout questions:", r)
	}
}

func TestAFailedRolloutReadDegradesToTheQuestionCount(t *testing.T) {
	g := newObserveRig(t)
	local := g.blockedRun("async-lf", "codex", "p", "pane-async-lf")
	g.sessions.live["pane-async-lf"] = []string{"sess-lf"}
	g.panes.SetPlain("pane-async-lf", "• Stale?\n"+collapsedOne)
	g.o.Observe(g.ctx, local)
	if r, _ := g.o.Reason(local.ID); r != "codex 有 1 題非同步提問等你回答（終端按 shift+← 展開）" {
		t.Fatal("an unreadable local rollout says only the count:", r)
	}
	remote := g.blockedRun("async-rf", "codex", "pr", "pane-async-rf")
	g.sessions.live["pane-async-rf"] = []string{"sess-rf"}
	g.rollouts.remote = []AsyncQuestion{q("c1", "Stale?")}
	g.rollouts.failed = true
	g.panes.EnqueuePlain("pane-async-rf", "• Stale?\n"+collapsedOne, "• Stale?\n"+collapsedOne)
	g.o.Observe(g.ctx, remote)
	g.tasks.Wait()
	if r, _ := g.o.Reason(remote.ID); r != "codex 有 1 題非同步提問等你回答（終端按 shift+← 展開）" {
		t.Fatal("a failed remote read must not use partial questions:", r)
	}
}

func TestARunThatChangedAfterTheScreenReadGetsNoReason(t *testing.T) {
	for name, change := range map[string]string{
		"state":      "UPDATE runs SET state='stopping' WHERE id=?",
		"pane":       "UPDATE runs SET pane_id='pane-moved' WHERE id=?",
		"started_at": "UPDATE runs SET started_at='2099-01-01T00:00:00Z' WHERE id=?",
	} {
		g := newObserveRig(t)
		run := g.blockedRun("async-x", "codex", "p", "pane-async-x")
		g.panes.SetPlain("pane-async-x", collapsedOne)
		g.sessions.onLive = func() { g.exec(change, run.ID) }
		g.o.Observe(g.ctx, run)
		if _, ok := g.o.Reason(run.ID); ok || g.emitted() != 0 {
			t.Fatal(name, "a run that changed after the read must not get a reason or a status event")
		}
	}
}

func TestRetainAndForgetDropReasons(t *testing.T) {
	g := newObserveRig(t)
	a, b := "run-a", "run-b"
	g.o.SetReason(a, &a)
	g.o.SetReason(b, &b)
	g.o.RetainRuns([]string{b})
	if _, ok := g.o.Reason(a); ok {
		t.Fatal("retain")
	}
	g.o.Forget(b)
	if _, ok := g.o.Reason(b); ok {
		t.Fatal("forget")
	}
	if g.o.SetReason(b, nil) {
		t.Fatal("clearing nothing is not a change")
	}
}

func TestObserverConstantsMatchRust(t *testing.T) {
	src, err := os.ReadFile("../../../daemon/src/runners/codex_async_question.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`client.pane_read(pane, "visible", 200)`,
		`codex 有 {n} 題非同步提問等你回答（終端按 shift+← 展開）`,
		`format!("codex 提問等你回答：{title}")`,
		`format!("codex 提問等你回答（共 {n} 題）：{title}")`,
		`current.agent_status != "blocked" || current.state != run.state || current.pane_id != run.pane_id || current.started_at != run.started_at`,
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("drifted from Rust: %s", want)
		}
	}
	base, err := os.ReadFile("../../../crates/am-base/src/codex_async_question.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), "pub const TAIL_BYTES: u64 = 8 * 1024 * 1024;") || TailBytes != 8*1024*1024 {
		t.Fatal("tail bytes drifted")
	}
}
