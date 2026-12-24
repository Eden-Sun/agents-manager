package stop

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','alfa','claude','h1','t'), ('api','p','api','claude-api','h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t'), ('capi','api','t');
INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, tab_id, pane_id, agent_name, herdr_session, started_at)
  VALUES ('r','b','running','idle','ws','tab','p1','proj-alfa','s','t');
`

var startAt = time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)

type testClock struct{ *portstest.FakeClock }

func (c testClock) Sleep(ctx context.Context, d time.Duration) error {
	if d < time.Second {
		c.Advance(d)
		return nil
	}
	return c.FakeClock.Sleep(ctx, d)
}

type paneState struct {
	transcript []string
	composer   []string
	raw        string
}

func (p paneState) render() string {
	if p.raw != "" {
		return p.raw
	}
	rule := strings.Repeat("─", 40)
	rows := append(slices.Clone(p.transcript), rule)
	if len(p.composer) == 0 {
		rows = append(rows, "❯ ")
	}
	for i, line := range p.composer {
		if i == 0 {
			rows = append(rows, "❯ "+line)
		} else {
			rows = append(rows, "  "+line)
		}
	}
	return strings.Join(append(rows, rule, "  ? for shortcuts"), "\n")
}

type fakeHerdr struct {
	*portstest.FakeHerdrPort
	mu            sync.Mutex
	panes         map[string]*ports.HerdrPaneInfo
	agents        map[string]ports.HerdrAgentInfo
	screens       map[string]*paneState
	tabs          []ports.HerdrTabInfo
	plain         string
	calls         []string
	ignoreExit    bool
	escErr        error
	afterEsc      []string
	agentGetCalls int
	agentGetErr   error
	agentGetErrAt int
	keysErr       error
}

func (h *fakeHerdr) log(s string) { h.calls = append(h.calls, s) }

func (h *fakeHerdr) count(call string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (h *fakeHerdr) total() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func (h *fakeHerdr) AgentGet(_ context.Context, _ ports.HostFence, _ ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agentGetCalls++
	if h.agentGetErr != nil && h.agentGetCalls > h.agentGetErrAt {
		return nil, h.agentGetErr
	}
	if a, ok := h.agents[target]; ok {
		return &a, nil
	}
	return nil, nil
}

func (h *fakeHerdr) AgentList(context.Context, ports.HostFence, ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []ports.HerdrAgentInfo
	for _, a := range h.agents {
		out = append(out, a)
	}
	return out, nil
}

func (h *fakeHerdr) PaneGet(_ context.Context, _ ports.HostFence, _ ports.SessionID, id string) (*ports.HerdrPaneInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p, ok := h.panes[id]; ok {
		cp := *p
		return &cp, nil
	}
	return nil, nil
}

func (h *fakeHerdr) AgentSendKeys(_ context.Context, _ ports.HostFence, _ ports.SessionID, target string, keys []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log("agent.send_keys:" + keys[0])
	if h.keysErr != nil {
		return h.keysErr
	}
	if keys[0] == "esc" {
		if h.escErr == nil && len(h.afterEsc) > 0 {
			h.screens[target] = &paneState{raw: h.afterEsc[0]}
			h.afterEsc = h.afterEsc[1:]
		}
		return h.escErr
	}
	if keys[0] == "ctrl+c" && !h.ignoreExit {
		delete(h.agents, target)
		if p := h.panes[target]; p != nil {
			p.Agent = nil
		}
	}
	return nil
}

func (h *fakeHerdr) PaneSendKeys(_ context.Context, _ ports.HostFence, _ ports.SessionID, id string, keys []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log("pane.send_keys:" + keys[0])
	if s := h.screens[id]; s != nil && keys[0] == "ctrl+c" {
		s.composer = nil
	}
	return nil
}

func (h *fakeHerdr) PaneClose(_ context.Context, _ ports.HostFence, _ ports.SessionID, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log("pane.close")
	delete(h.panes, id)
	return nil
}

func (h *fakeHerdr) PaneReadANSI(_ context.Context, _ ports.HostFence, _ ports.SessionID, id string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.screens[id]
	if s == nil {
		return ports.HerdrPaneRead{PaneID: id, Source: string(source), Format: "ansi"}, nil
	}
	return ports.HerdrPaneRead{PaneID: id, Source: string(source), Format: "ansi", Text: s.render()}, nil
}

func (h *fakeHerdr) PaneRead(_ context.Context, _ ports.HostFence, _ ports.SessionID, id string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return ports.HerdrPaneRead{PaneID: id, Source: string(source), Format: "text", Text: h.plain}, nil
}

func (h *fakeHerdr) TabList(context.Context, ports.HostFence, ports.SessionID, string) ([]ports.HerdrTabInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.tabs), nil
}

func (h *fakeHerdr) TabClose(_ context.Context, _ ports.HostFence, _ ports.SessionID, id string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log("tab.close:" + id)
	return true, nil
}

func (h *fakeHerdr) PaneMoveToNewTab(context.Context, ports.HostFence, ports.SessionID, string, string) (string, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log("pane.move")
	return "tab-new", "tab", nil
}

type fakeHosts struct{ *portstest.FakeHostRuntime }

func (h fakeHosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	now, err := h.CurrentFence(ctx, fence.HostID)
	if err != nil || now == nil || !now.SameAuthority(fence) {
		return false, nil
	}
	return true, fn(ctx)
}

type world struct {
	mu            sync.Mutex
	events        []string
	status        int
	previews      []string
	revoked       []string
	announced     []string
	reconciled    []ports.HostID
	agyCleared    []string
	deliveries    []string
	restarting    bool
	flushed       []string
	forgotBlocked []string
	jobs          uint32
	jobsUnread    bool
	sent          []string
	partial       string
	idle          time.Duration
	withdrawErr   error
}

func (w *world) add(list *[]string, v string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	*list = append(*list, v)
}

func (w *world) EmitTurn(_ context.Context, turn ports.TurnID) { w.add(&w.events, "turn:"+turn) }
func (w *world) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	w.add(&w.events, "message:"+m.Content)
}
func (w *world) BotStatusChanged(context.Context, ports.BotID) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status++
	return nil
}
func (w *world) WithdrawWaitingTx(ctx context.Context, q db.CoreConn, _ ports.BotID) ([]Withdrawn, error) {
	if w.withdrawErr != nil {
		return nil, w.withdrawErr
	}
	res, err := q.ExecContext(ctx, "UPDATE turns SET status='failed' WHERE status='queued' AND awaits_start=1")
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	return []Withdrawn{{TurnID: "waiting"}}, nil
}
func (w *world) AnnounceRevoked(_ context.Context, turn ports.TurnID, _ Revoked) {
	w.add(&w.announced, turn)
}
func (w *world) RevokeOrphanedQueuedTurns(_ context.Context, bot ports.BotID, _ string) []ports.TurnID {
	w.add(&w.revoked, bot)
	return nil
}
func (w *world) RefuseHandedOff(context.Context, ports.BotID) error { return nil }
func (w *world) RefreshBackgroundJobs(context.Context, db.Run, string) bool {
	return !w.jobsUnread
}
func (w *world) BackgroundJobsCount(ports.RunID) (uint32, bool) { return w.jobs, true }
func (w *world) StopPreview(_ context.Context, bot ports.BotID, fence *ports.HostFence) bool {
	w.add(&w.previews, bot)
	return fence == nil || fence.Generation == 1
}
func (w *world) RestartInProgress(ports.BotID) bool { return w.restarting }
func (w *world) CancelAPIErrorNudge(ports.BotID)    {}
func (w *world) ReconcileHost(_ context.Context, host ports.HostID) error {
	w.add(&w.reconciled, host)
	return nil
}
func (w *world) TurnEchoTexts(context.Context, ports.TurnID) ([]string, error) { return w.sent, nil }
func (w *world) CodexPartialReply(string, []string) (string, bool) {
	return w.partial, w.partial != ""
}
func (w *world) RecordDelivery(_ context.Context, _ ports.BotID, turn ports.TurnID, rec DeliveryRecord, _ string) {
	w.add(&w.deliveries, turn+":"+rec.Stored)
}
func (w *world) RestoreAgyEcho(context.Context, ports.HostFence, ports.SessionID, string) {}
func (w *world) ClearAgyBusy(_ context.Context, run ports.RunID) error {
	w.add(&w.agyCleared, run)
	return nil
}
func (w *world) ClearAgyBusyForFailedTurn(_ context.Context, turn ports.TurnID) error {
	w.add(&w.agyCleared, turn)
	return nil
}
func (w *world) ObserveIdle(ports.RunID, string)           {}
func (w *world) IdleFor(ports.RunID) (time.Duration, bool) { return w.idle, true }
func (w *world) LocalTranscriptAllowed(_ context.Context, _ db.Bot, path string) bool {
	return !strings.Contains(path, "outside")
}
func (w *world) CodexInterruptedAfter(context.Context, db.Bot, db.Run, []string) bool { return false }

type fakeAPI struct {
	ready       bool
	begin       func(APIRunKey, APIBeginStopMode) (APIBeginStopResult, error)
	interrupted []APITurnKey
	completed   bool
	err         error
}

func (a *fakeAPI) RecoveryReady() bool { return a.ready }
func (a *fakeAPI) BeginStop(_ context.Context, k APIRunKey, m APIBeginStopMode) (APIBeginStopResult, error) {
	return a.begin(k, m)
}
func (a *fakeAPI) StopProof(_ context.Context, k APIRunKey) (APIRunKey, error) { return k, a.err }
func (a *fakeAPI) CancelAndJoin(context.Context, APITurnKey) error             { return a.err }
func (a *fakeAPI) InterruptTurn(_ context.Context, k APITurnKey) (bool, error) {
	a.interrupted = append(a.interrupted, k)
	return a.completed, a.err
}
func (a *fakeAPI) RecoverUnknown(context.Context, ports.RunID) error { return nil }

type env struct {
	t     *testing.T
	s     *Service
	raw   *sql.DB
	h     *fakeHerdr
	hosts *portstest.FakeHostRuntime
	w     *world
	api   *fakeAPI
	clock testClock
	tasks *appstate.Background
	locks *appstate.BotLocks
	logs  *portstest.FakeTranscriptAccess
	store *db.CoreStore
}

var (
	templateOnce sync.Once
	template     []byte
)

func buildTemplate(t *testing.T) []byte {
	t.Helper()
	live, _ := testdb.Fresh(t, seed)
	path := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func newEnv(t *testing.T) *env {
	t.Helper()
	live := t.TempDir()
	path := filepath.Join(t.TempDir(), db.FileName)
	templateOnce.Do(func() { template = buildTemplate(t) })
	if err := errors.Join(os.WriteFile(path, template, 0o600), os.WriteFile(db.Path(live), template, 0o600)); err != nil {
		t.Fatal(err)
	}
	shadow, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shadow.Close() })
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	store, err := db.NewCoreStore(shadow)
	if err != nil {
		t.Fatal(err)
	}
	log := &portstest.CallLog{}
	agent := "claude"
	h := &fakeHerdr{
		FakeHerdrPort: portstest.NewFakeHerdrPort(log),
		panes:         map[string]*ports.HerdrPaneInfo{"p1": {ID: "p1", WorkspaceID: "ws", TabID: "tab", Agent: &agent}},
		agents:        map[string]ports.HerdrAgentInfo{"p1": {Name: "proj-alfa", PaneID: "p1"}},
		screens:       map[string]*paneState{},
		tabs:          []ports.HerdrTabInfo{{ID: "tab", WorkspaceID: "ws", PaneCount: 0}},
	}
	hosts := portstest.NewFakeHostRuntime(log)
	fence := ports.HostFence{HostID: "local", Generation: 1}
	hosts.SetFence("local", fence)
	hosts.SetConnected(fence, "s", true)
	hosts.SetRunSession("r", "s")
	e := &env{t: t, raw: raw, h: h, hosts: hosts, w: &world{}, clock: testClock{portstest.NewFakeClock(startAt.UnixMilli())},
		tasks: appstate.NewBackground(), locks: appstate.NewBotLocks(), logs: portstest.NewFakeTranscriptAccess(), store: store}
	e.api = &fakeAPI{ready: true}
	t.Cleanup(func() {
		e.tasks.Stop()
		e.tasks.Wait()
	})
	e.s = e.restart()
	e.api.begin = func(k APIRunKey, m APIBeginStopMode) (APIBeginStopResult, error) {
		return e.s.APIBeginStopTransaction(context.Background(), k, m, e.tasks.Shutdown())
	}
	return e
}

func (e *env) restart() *Service {
	e.t.Helper()
	s, err := New(Deps{Store: e.store, Locks: e.locks, Herdr: e.h, Hosts: fakeHosts{e.hosts}, Clock: e.clock, Tasks: e.tasks,
		FS: localfs.New(), Transcripts: e.logs, Events: e.w, Status: e.w, Watches: messages.NewPaneWatches(), Queue: e.w, Runtime: e.w, Turns: e.w, API: e.api,
		FlushQueued:   func(b ports.BotID) { e.w.add(&e.w.flushed, string(b)) },
		ForgetBlocked: func(r ports.RunID, b ports.BotID) { e.w.add(&e.w.forgotBlocked, string(r)+":"+string(b)) }})
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if _, err := e.raw.Exec(stmt, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) str(stmt string, args ...any) string {
	e.t.Helper()
	var v sql.NullString
	if err := e.raw.QueryRow(stmt, args...).Scan(&v); err != nil {
		e.t.Fatal(err)
	}
	return v.String
}

func (e *env) state() string             { return e.str("SELECT state FROM runs WHERE id='r'") }
func (e *env) status(turn string) string { return e.str("SELECT status FROM turns WHERE id=?", turn) }
func (e *env) delivery(turn string) string {
	return e.str("SELECT delivery FROM turns WHERE id=?", turn)
}
func (e *env) notes(turn string) string {
	return e.str("SELECT group_concat(content, '|') FROM (SELECT content FROM messages WHERE turn_id=? AND role='system' ORDER BY rowid)", turn)
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func (e *env) turn(id, status string) string {
	e.t.Helper()
	run := any("r")
	if status == "queued" || status == "failed" {
		run = nil
	}
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES (?,'c',?,'web',?,'ok','派工',?)",
		id, run, status, iso(startAt.Add(-time.Minute)))
	return id
}

func (e *env) refuseState(state string) {
	e.exec("CREATE TRIGGER refuse_state_" + state + " BEFORE UPDATE OF state ON runs WHEN NEW.state = '" + state + "' BEGIN SELECT RAISE(ABORT, 'injected'); END")
}

func (e *env) acceptState(state string) { e.exec("DROP TRIGGER refuse_state_" + state) }

func (e *env) refuseTurnClose(turn string) {
	e.exec("CREATE TRIGGER refuse_turn_close BEFORE UPDATE OF status ON turns WHEN OLD.id = '" + turn + "' BEGIN SELECT RAISE(ABORT, 'injected'); END")
}

func (e *env) transcript(lines ...string) string {
	e.t.Helper()
	path := filepath.Join(e.t.TempDir(), "log.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
	e.exec("UPDATE runs SET transcript_path=? WHERE id='r'", path)
	return path
}

func (e *env) locked(fn func(ports.BotLockGuard)) {
	e.t.Helper()
	g, err := e.locks.LockBot(context.Background(), "b")
	if err != nil {
		e.t.Fatal(err)
	}
	defer g.Unlock()
	fn(g)
}

func reason(t *testing.T, err error, kind ports.LcErrorKind) map[string]any {
	t.Helper()
	e, ok := err.(*ports.LcError)
	if !ok || e.Kind != kind {
		t.Fatalf("want %s, got %v", kind, err)
	}
	return e.Body
}

type dbConn = db.CoreConn

func fetchBot(e *env, id string) (db.Bot, error) {
	b, err := fetch[db.Bot](context.Background(), e.s, id)
	if err != nil {
		return db.Bot{}, err
	}
	return *b, nil
}
