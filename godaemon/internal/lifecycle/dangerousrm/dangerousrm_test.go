package dangerousrm

import (
	"context"
	"database/sql"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

const (
	fixtures = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/"
	seed     = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','rm','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES ('r','b','running','idle','ws','pane-b','agent','test','t');
`
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(fixtures + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type sink struct {
	mu      sync.Mutex
	store   *db.CoreStore
	status  int
	flushes int
}

func (s *sink) Insert(ctx context.Context, m messages.NewMessage) (db.Message, error) {
	var out db.Message
	err := s.store.Write(ctx, func(q db.CoreConn) (err error) {
		out, err = messages.InsertTx(ctx, q, m)
		return err
	})
	return out, err
}

func (s *sink) EmitBotStatus(context.Context, ports.BotID) {
	s.mu.Lock()
	s.status++
	s.mu.Unlock()
}

func (s *sink) ScheduleFlushQueued(ports.BotID) {
	s.mu.Lock()
	s.flushes++
	s.mu.Unlock()
}

func (s *sink) takeFlushes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.flushes
	s.flushes = 0
	return n
}

type env struct {
	t     *testing.T
	s     *Service
	store *db.CoreStore
	path  string
	sink  *sink
	box   string
	gone  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	k := &sink{store: store}
	s, err := New(Deps{Store: store, Messages: k, Status: k, Flush: k})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, s: s, store: store, path: path, sink: k, box: fixture(t, "claude-2.1.281-dangerous-rm.txt"), gone: fixture(t, "claude-2.1.281-dangerous-rm-auto-denied.txt")}
}

func (e *env) run(id string) db.Run {
	e.t.Helper()
	var run *db.Run
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](testCtx, q, id)
		return err
	}); err != nil || run == nil {
		e.t.Fatalf("run %s: %v", id, err)
	}
	return *run
}

func (e *env) exec(q string) {
	e.t.Helper()
	if err := e.store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, q)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) raw(q string) {
	e.t.Helper()
	other, err := sql.Open("sqlite", "file:"+e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.ExecContext(testCtx, q); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) systemMessages() []string {
	e.t.Helper()
	var out []string
	if err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, "SELECT content FROM messages WHERE conversation_id='c' AND role='system' ORDER BY created_at, rowid")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) observe(screen string) { e.s.ObserveScreen(testCtx, e.run("r"), screen) }

func TestThePromptIsAnnouncedOnceMarkedBlockedAndReleasedAfterTheAutoDeny(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.observe(e.box)
	msgs := e.systemMessages()
	if len(msgs) != 1 {
		t.Fatal(msgs)
	}
	if !strings.Contains(msgs[0], "command substitution output") || !strings.Contains(msgs[0], "zz-nonexistent)/*") {
		t.Fatalf("目標與指令都要寫：%s", msgs[0])
	}
	if !strings.Contains(msgs[0], "不會替你按") {
		t.Fatal(msgs[0])
	}
	if e.run("r").AgentStatus != "blocked" || !e.s.IsOpen("r") {
		t.Fatal("herdr 判 idle 時補標")
	}
	e.observe(strings.ReplaceAll(e.box, "in 1:52", "in 0:31"))
	if len(e.systemMessages()) != 1 {
		t.Fatal("同一個框只講一次")
	}
	e.observe(e.gone)
	msgs = e.systemMessages()
	if len(msgs) != 2 || msgs[1] != ClosedNote {
		t.Fatal(msgs)
	}
	if e.run("r").AgentStatus != "idle" || e.s.IsOpen("r") {
		t.Fatal("補標的 blocked 還回去")
	}
	if e.sink.status != 2 || e.sink.takeFlushes() != 1 {
		t.Fatalf("status=%d", e.sink.status)
	}
}

func TestStaleDialogObservationDoesNotMutateEndedRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	old := e.run("r")
	e.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r2','b','running','idle','pane-b','t')")
	e.s.ObserveScreen(testCtx, old, e.box)
	if e.run("r").AgentStatus != "idle" {
		t.Fatal("ended run must not be synthetically blocked")
	}
	if e.run("r2").AgentStatus != "idle" {
		t.Fatal("new run remains untouched")
	}
	if e.s.IsOpen("r") {
		t.Fatal("stale screen must not create an episode")
	}
	if len(e.systemMessages()) != 0 {
		t.Fatal("stale screen must not insert an alert")
	}
	if e.sink.takeFlushes() != 0 {
		t.Fatal("stale screen must not wake queued work")
	}
}

func TestABlockedStatusThatHerdrSetIsLeftToHerdr(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status='blocked' WHERE id='r'")
	e.observe(e.box)
	e.observe(e.gone)
	if e.run("r").AgentStatus != "blocked" {
		t.Fatal("herdr's own blocked is not ours to change")
	}
	if len(e.systemMessages()) != 2 {
		t.Fatal(e.systemMessages())
	}
}

func TestRestoringDoesNotOverwriteANewerHerdrStatus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.observe(e.box)
	e.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	e.sink.takeFlushes()
	e.observe(e.gone)
	if e.run("r").AgentStatus != "working" {
		t.Fatal("the restore is a CAS")
	}
	if e.s.IsOpen("r") {
		t.Fatal("the newer herdr status authoritatively superseded our marker")
	}
	msgs := e.systemMessages()
	if msgs[len(msgs)-1] != ClosedNote || e.sink.takeFlushes() != 1 {
		t.Fatal(msgs)
	}
}

func TestAHerdrBlockedStatusAfterTheSyntheticMarkerIsNotRestoredToIdle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.observe(e.box)
	if e.run("r").AgentStatus != "blocked" {
		t.Fatal("dangerous-rm detection adds a synthetic blocked status")
	}
	for _, status := range []string{"working", "blocked"} {
		e.exec("UPDATE runs SET agent_status='" + status + "' WHERE id='r'")
		e.s.OnHerdrStatus("r")
	}
	e.observe(e.gone)
	if e.run("r").AgentStatus != "blocked" {
		t.Fatal("closing the old rm episode must not erase herdr's later blocked state")
	}
	if e.s.IsOpen("r") {
		t.Fatal("closed")
	}
}

func TestAnEndedRunReleasesTheSyntheticBlockedEpisode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.observe(e.box)
	e.exec("UPDATE runs SET state='exited' WHERE id='r'")
	e.sink.takeFlushes()
	e.observe(e.gone)
	run := e.run("r")
	if run.State != "exited" || run.AgentStatus != "blocked" {
		t.Fatalf("don't rewrite an ended run: %+v", run)
	}
	if e.s.IsOpen("r") {
		t.Fatal("the ended run authoritatively resolves the restore debt")
	}
	if len(e.systemMessages()) != 1 {
		t.Fatal("an ended run gets no stale close message")
	}
	if e.sink.takeFlushes() != 0 {
		t.Fatal("an ended run cannot wake the queue")
	}
}

func TestAFailedRestoreKeepsTheEpisodeUntilALaterPatrolSucceeds(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES ('t1','c','web','queued','pending','next prompt','t')")
	e.observe(e.box)
	if e.run("r").AgentStatus != "blocked" {
		t.Fatal("blocked")
	}
	e.sink.takeFlushes()
	e.raw(`CREATE TRIGGER refuse_dangerous_rm_restore BEFORE UPDATE OF agent_status ON runs
             WHEN OLD.agent_status='blocked' AND NEW.agent_status='idle' BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	e.observe(e.gone)
	if e.run("r").AgentStatus != "blocked" {
		t.Fatal("restore did not commit")
	}
	if !e.s.IsOpen("r") {
		t.Fatal("the patrol needs the retained episode to retry")
	}
	if len(e.systemMessages()) != 1 {
		t.Fatal("don't announce closure before restore")
	}
	if e.sink.takeFlushes() != 0 {
		t.Fatal("don't wake the queue yet")
	}
	e.raw("DROP TRIGGER refuse_dangerous_rm_restore")
	e.observe(e.gone)
	if e.run("r").AgentStatus != "idle" || e.s.IsOpen("r") {
		t.Fatal("restored")
	}
	rm, _ := tuiprompts.DangerousRmPrompt(e.box)
	if got := e.systemMessages(); !reflect.DeepEqual(got, []string{Notice(rm), ClosedNote}) {
		t.Fatal(got)
	}
	if e.sink.takeFlushes() != 1 {
		t.Fatal("wake once")
	}
	e.observe(e.gone)
	if len(e.systemMessages()) != 2 {
		t.Fatal("closure note is written once")
	}
	if e.sink.takeFlushes() != 0 {
		t.Fatal("resolved episode wakes the queue once")
	}
}

func TestAnEpisodeOfARunThatEndedWhileTheBoxWasOpenIsForgotten(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.observe(e.box)
	if !e.s.IsOpen("r") {
		t.Fatal("open")
	}
	active := []db.Run{e.run("r")}
	e.s.ForgetEnded(testCtx, nil)
	if !e.s.IsOpen("r") {
		t.Fatal("DB 說還在進行中（只是這一輪名單沒帶到）：留著")
	}
	e.s.ForgetEnded(testCtx, active)
	if !e.s.IsOpen("r") {
		t.Fatal("active")
	}
	e.exec("UPDATE runs SET state='exited' WHERE id='r'")
	e.s.ForgetEnded(testCtx, nil)
	if e.s.IsOpen("r") {
		t.Fatal("結束的 run 不留記錄")
	}
}

func TestASecondBoxWithTheSameWarningButAnotherCommandIsAnnouncedAgain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.observe(e.box)
	second := strings.ReplaceAll(e.box, "which-dir", "other-dir")
	a, _ := tuiprompts.DangerousRmPrompt(e.box)
	b, ok := tuiprompts.DangerousRmPrompt(second)
	if !ok || a.Warning != b.Warning {
		t.Fatal("前提：警語一樣")
	}
	e.observe(second)
	msgs := e.systemMessages()
	if len(msgs) != 2 || !strings.Contains(msgs[1], "other-dir") {
		t.Fatalf("第二則要寫第二個指令：%v", msgs)
	}
	e.observe(second)
	if len(e.systemMessages()) != 2 {
		t.Fatal("once")
	}
	e.observe(e.gone)
	if e.run("r").AgentStatus != "idle" || e.s.IsOpen("r") {
		t.Fatal("補標的 blocked 沿用並還原")
	}
}

func TestSQLAndWordingMatchTheRustSource(t *testing.T) {
	t.Parallel()
	mod, err := os.ReadFile("../../../../crates/am-lifecycle/src/dangerous_rm.rs")
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile("../../../../crates/am-base/src/db.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(mod), "\\\n         ", "") + string(base)
	for _, s := range []string{CasStatusSQL, CurrentRunSQL, ClosedNote, noticeTail, noTarget, "⚠ claude 要執行危險的 rm，停在防誤刪確認框等你本人核准。\\n{}\\n目標：{}\\n", "指令：\\n{fence}text\\n{cmd}\\n{fence}\\n"} {
		if !strings.Contains(src, s) {
			t.Fatalf("與 Rust 原始碼不一致：%q", s)
		}
	}
	if got := Notice(tuiprompts.DangerousRm{Warning: "w"}); got != "⚠ claude 要執行危險的 rm，停在防誤刪確認框等你本人核准。\nw\n目標：（畫面上沒寫）\n"+noticeTail {
		t.Fatal(got)
	}
	if _, err := New(Deps{}); err != ErrMissingDeps {
		t.Fatal(err)
	}
}
