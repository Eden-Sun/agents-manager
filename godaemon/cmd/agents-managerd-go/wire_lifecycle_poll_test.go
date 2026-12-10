package main

import (
	"context"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const pollSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','k8','codex','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, native_session_id, started_at) VALUES ('r','b','running','idle','w1:p1','agm','sess-1','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('t1','c','r','web','in_flight','ok','typed text','2026-01-01T00:00:00.000Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES ('m1','c','t1','user','typed text','web',0,'2026-01-01T00:00:00.000Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES ('m2','c','t1','user','second','web',0,'2026-01-01T00:00:01.000Z');
`

type pollEnv struct {
	c     *core
	w     *lifecyclePollWiring
	herdr *ansiHerdr
	hosts *portstest.FakeHostRuntime
	fence ports.HostFence
}

type ansiHerdr struct {
	*portstest.FakeHerdrPort
	mu   sync.Mutex
	ansi []ports.HerdrPaneRead
}

func (h *ansiHerdr) PaneReadANSI(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	if _, err := h.FakeHerdrPort.PaneReadANSI(ctx, fence, session, paneID, source, lines); err != nil {
		return ports.HerdrPaneRead{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.ansi) == 0 {
		return ports.HerdrPaneRead{}, nil
	}
	r := h.ansi[0]
	h.ansi = h.ansi[1:]
	return r, nil
}

func recvSoon[T any](r *eventbus.Receiver[T]) (T, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return r.Recv(ctx)
}

func newPollEnv(t *testing.T) *pollEnv {
	t.Helper()
	c := shadowCore(t, nil)
	ctx := context.Background()
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		for _, stmt := range strings.Split(strings.TrimSpace(pollSeed), ";\n") {
			if _, err := q.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e := &pollEnv{c: c, herdr: &ansiHerdr{FakeHerdrPort: portstest.NewFakeHerdrPort(nil)}, hosts: portstest.NewFakeHostRuntime(nil),
		fence: ports.HostFence{HostID: "local", Generation: 3}}
	e.hosts.SetFence("local", e.fence)
	e.hosts.SetConnected(e.fence, "agm", true)
	c.rt.HerdrPort = e.herdr
	c.rt.HostRuntime = e.hosts
	e.w = &c.lcPoll
	return e
}

func TestLifecyclePollLeavesNoNilDependency(t *testing.T) {
	e := newPollEnv(t)
	if problems := nilFields(reflect.ValueOf(*e.w), "lcPoll", true); len(problems) > 0 {
		t.Fatalf("lifecycle poll wiring has holes:\n%s", strings.Join(problems, "\n"))
	}
	names := map[string]bool{}
	for _, l := range e.c.loops {
		names[l.name] = true
		if knownLoops[l.name] == "" {
			t.Errorf("loop %s is not registered in knownLoops", l.name)
		}
	}
	if len(e.c.loops) != len(names) || !names["stuck-turn-sweeper"] || names["hook-spool-scanner"] {
		t.Fatalf("loops = %v", names)
	}
	if e.c.state.Background.Unfinished() != nil && len(e.c.state.Background.Unfinished()) != 0 {
		t.Fatalf("wiring spawned work: %v", e.c.state.Background.Unfinished())
	}
}

func TestStuckHostEmitsThroughTheRealMessagesService(t *testing.T) {
	e := newPollEnv(t)
	sub := e.c.bus.Subscribe()
	turns := e.w.turns.Subscribe()
	pollStuckHost{c: e.c, w: e.w}.EmitTurn(context.Background(), "t1")
	got, err := recvSoon(sub)
	if err != nil || got.Kind != eventbus.KindTurnUpdated {
		t.Fatalf("turn_updated = %+v %v", got, err)
	}
	tev, err := recvSoon(turns)
	if err != nil || tev.TurnID != "t1" || tev.BotID != "b" {
		t.Fatalf("turn bus = %+v %v", tev, err)
	}
}

func TestTurnEchoTextsPutTheTypedPromptFirstWithoutDuplicates(t *testing.T) {
	e := newPollEnv(t)
	got, err := pollStuckHost{c: e.c, w: e.w}.TurnEchoTexts(context.Background(), "t1")
	if err != nil || strings.Join(got, "|") != "typed text|second" {
		t.Fatalf("echo texts = %q %v", got, err)
	}
	if s, err := (pollStuckHost{c: e.c, w: e.w}).TurnEchoTexts(context.Background(), "missing"); err != nil || len(s) != 0 {
		t.Fatalf("missing turn = %q %v", s, err)
	}
}

func TestJudgeReportInsertsASystemMessageAndEmitsIt(t *testing.T) {
	e := newPollEnv(t)
	sub := e.c.bus.Subscribe()
	if err := e.w.judgeDeps(e.c).InsertSystemMessage(context.Background(), "c", "回報可能有問題"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT count(*) FROM messages WHERE conversation_id='c' AND role='system' AND source='system' AND content='回報可能有問題'")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil || n != 1 {
		t.Fatalf("system message rows = %d %v", n, err)
	}
	if ev, err := recvSoon(sub); err != nil || ev.Kind != eventbus.KindMessageAdded {
		t.Fatalf("message_added = %+v %v", ev, err)
	}
}

type fakePollQueue struct {
	mu      sync.Mutex
	flushed []ports.BotID
	exited  []string
	revoked int
}

func (q *fakePollQueue) ScheduleFlushQueued(bot ports.BotID) {
	q.mu.Lock()
	q.flushed = append(q.flushed, bot)
	q.mu.Unlock()
}

func (q *fakePollQueue) FlushQueuedLocked(context.Context, ports.BotLockGuard) error { return nil }

func (q *fakePollQueue) RevokeAllOrphanedQueuedTurns(context.Context) []ports.TurnID {
	q.mu.Lock()
	q.revoked++
	q.mu.Unlock()
	return nil
}

func (q *fakePollQueue) MarkRunExited(_ context.Context, run ports.RunID, reason string) (queue.RunExit, *queue.ExitProof) {
	q.mu.Lock()
	q.exited = append(q.exited, run+":"+reason)
	q.mu.Unlock()
	return queue.ExitRecorded, nil
}

var _ pollQueue = (*queue.Service)(nil)

func TestPeersAreReachedOnlyAfterTheyAreFilledIn(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	e.c.rt.EventSink = &portstest.FakeEventSink{}
	pollMessageHooks{e.w}.ScheduleFlushQueued("b")
	pollRelayHooks{c: e.c, w: e.w}.MarkRunExited(ctx, "r", "pane gone")
	q := &fakePollQueue{}
	e.w.peers.mu.Lock()
	e.w.peers.queue = q
	e.w.peers.mu.Unlock()
	e.w.messages.EmitTurn(ctx, "t1")
	if err := e.c.store.Write(ctx, func(cq db.CoreConn) error {
		_, err := cq.ExecContext(ctx, "UPDATE turns SET status='completed', completed_at='2026-01-01T00:00:05.000Z' WHERE id='t1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.w.messages.EmitTurn(ctx, "t1")
	pollRelayHooks{c: e.c, w: e.w}.MarkRunExited(ctx, "r", "pane gone")
	pollHousekeeping{c: e.c, w: e.w}.RevokeAllOrphanedQueuedTurns(ctx)
	if strings.Join(q.flushed, ",") != "b" || strings.Join(q.exited, ",") != "r:pane gone" || q.revoked != 1 {
		t.Fatalf("queue peer calls: flushed=%v exited=%v revoked=%d", q.flushed, q.exited, q.revoked)
	}
}

func TestRelayScreensRejectTruncatedOrForeignSnapshots(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	var run *db.Run
	if err := e.c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, "r")
		return err
	}); err != nil || run == nil {
		t.Fatal(err)
	}
	screens, pane, ok := pollRelayHooks{c: e.c, w: e.w}.ScreensFor(ctx, *run)
	if !ok || pane != "w1:p1" {
		t.Fatalf("screens for = %v %q", ok, pane)
	}
	e.herdr.ansi = []ports.HerdrPaneRead{
		{Text: "a", PaneID: "w1:p1", Source: "visible", Truncated: true},
		{Text: "b", PaneID: "w1:p9", Source: "visible"},
		{Text: "c", PaneID: "w1:p1", Source: "recent"},
		{Text: "d", PaneID: "w1:p1", Source: "visible", Format: "ansi"},
	}
	for i := 0; i < 3; i++ {
		if _, err := screens.ReadStyled(ctx, pane); err == nil {
			t.Fatalf("read %d should be refused", i)
		}
	}
	snap, err := screens.ReadStyled(ctx, pane)
	if err != nil || snap.Text != "d" || snap.Format != "ansi" {
		t.Fatalf("snapshot = %+v %v", snap, err)
	}
	for _, call := range e.herdr.CallsSnapshot() {
		if call.Method == "pane.read_ansi" && (call.Lines != relayStyledRows || call.Fence != e.fence || call.Session != "agm") {
			t.Fatalf("styled read = %+v", call)
		}
	}
	e.hosts.SetConnected(e.fence, "agm", false)
	if _, _, ok := (pollRelayHooks{c: e.c, w: e.w}).ScreensFor(ctx, *run); ok {
		t.Fatal("a disconnected session has no screens")
	}
}

func TestPaneGoneTrustsOnlyAMissingPaneOrAForeignAgent(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	var run *db.Run
	_ = e.c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, "r")
		return err
	})
	if !pollPaneGone(ctx, e.c, *run) {
		t.Fatal("herdr has no such pane")
	}
	e.herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:p1"})
	if pollPaneGone(ctx, e.c, *run) {
		t.Fatal("the pane is there with no agent")
	}
	kind := "id"
	e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "w1:p1", PaneID: "w1:p1", AgentSession: &ports.HerdrAgentSession{Kind: &kind, Value: "other"}})
	if !pollPaneGone(ctx, e.c, *run) {
		t.Fatal("another agent session holds the pane")
	}
	e.herdr.SetErr(context.DeadlineExceeded)
	if pollPaneGone(ctx, e.c, *run) {
		t.Fatal("an unreadable herdr is not evidence")
	}
}

func TestGapsAreConservativeAndListedInTheMapping(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	if (pollJudgeDeps{c: e.c, w: e.w}).KeyReady(ctx) {
		t.Fatal("an unwired key gate must say not ready")
	}
	if ok, err := (pollFallback{}).TryFallback(ctx, "r", nil); ok || err == nil {
		t.Fatal("fallback gap must not complete a turn")
	}
	if rec, err := (pollStuckHost{c: e.c, w: e.w}).BeforeIdleClose(ctx, db.Run{}, db.Turn{}); rec == 0 || err == nil {
		t.Fatal("before-idle-close gap must hold the turn")
	}
	for name, why := range pollGaps {
		if why == "" {
			t.Errorf("gap %s has no reason", name)
		}
	}
}

func TestLifecyclePollLoopsJoinOnShutdown(t *testing.T) {
	e := newPollEnv(t)
	e.c.loops = append(e.c.loops, loop{name: "hook-spool-scanner", run: pollSpoolScanner(e.c)})
	e.c.opts.shadowRun = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.c.start(ctx)
	time.Sleep(50 * time.Millisecond)
	e.c.bgWait = 30 * time.Second
	if left := e.c.shutdown(nil); len(left) != 0 {
		t.Fatalf("unfinished after shutdown: %v", left)
	}
}

func TestJudgeKeyReadyReadsTheConfiguredKeyFile(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	d := pollJudgeDeps{c: e.c, w: e.w}
	path := filepath.Join(e.c.shadowRoot, "judge.key")
	e.w.peers.mu.Lock()
	e.w.peers.judgeKey = func(context.Context) string { return path }
	e.w.peers.mu.Unlock()
	if d.KeyReady(ctx) {
		t.Fatal("a missing key file is not ready")
	}
	if err := os.WriteFile(path, []byte("sk-test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d.KeyReady(ctx) {
		t.Fatal("a key readable by others is refused")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if !d.KeyReady(ctx) {
		t.Fatal("a private key file is ready")
	}
}

func TestJudgeQuestionPendingNeedsAnAllowedLocalTranscript(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	path := filepath.Join(e.c.shadowRoot, "t.jsonl")
	line := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu1","name":"AskUserQuestion","input":{"questions":[{"question":"q"}]}}]}}`
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := db.Run{TranscriptPath: &path}
	if (pollJudgeDeps{c: e.c, w: e.w}).QuestionPending(ctx, db.Bot{ID: "b"}, run, "tu1") {
		t.Fatal("transcript roots are not wired yet, so the question must not count as pending")
	}
}

func TestPollEffectsClearTheTurnErrorAndReadLowPriority(t *testing.T) {
	e := newPollEnv(t)
	ctx := context.Background()
	if err := e.c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET turn_error='api_error' WHERE id='r'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fx := pollEffects{c: e.c, w: e.w}
	if err := fx.ClearTurnError(ctx, "r", "b"); err != nil {
		t.Fatal(err)
	}
	var left *string
	if err := e.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT turn_error FROM runs WHERE id='r'")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&left)
	}); err != nil || left != nil {
		t.Fatal(left, err)
	}
	fx.ObserveClaudeScreen("wire-lp-bot", "Continuing now at lower priority")
	if !lowpriority.StateOf("wire-lp-bot").Active {
		t.Fatal("low priority reading not recorded")
	}
}
