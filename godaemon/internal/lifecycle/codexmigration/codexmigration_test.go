package codexmigration

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const fixtures = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/"
const composer = "› Ask Codex to do anything\n"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(fixtures + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type env struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	path    string
	tr      *Tracker
	flushes int
	emits   int
	child   int
	forgot  int
}

func newEnv(t *testing.T) *env {
	store, path := testdb.ShadowStore(t, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
		INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','codex-migration','codex','h','t');
		INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r','b','running','idle','pane-1','2026-01-01T00:00:00.000Z');`)
	e := &env{t: t, ctx: context.Background(), store: store, path: path}
	e.tr = New(Deps{
		Store:   store,
		BotKind: func(context.Context, string) (string, bool) { return "codex", true },
		InsertSystem: func(ctx context.Context, conv, content string) error {
			return store.Write(ctx, func(q db.CoreConn) error {
				_, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, Role: "system", Content: content, Source: "system"})
				return err
			})
		},
		EmitBotStatus:  func(context.Context, string) { e.emits++ },
		OnChildBlocked: func(context.Context, db.Run) { e.child++ },
		ForgetChild:    func(string) { e.forgot++ },
		FlushQueued:    func(string) { e.flushes++ },
	})
	return e
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(e.ctx, func(c db.CoreConn) error {
		_, err := c.ExecContext(e.ctx, q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) ddl(q string) {
	e.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(q); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) run(id string) db.Run {
	e.t.Helper()
	var r db.Run
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(e.ctx, "SELECT id, bot_id, state, agent_status, pane_id, started_at FROM runs WHERE id = ?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&r.ID, &r.BotID, &r.State, &r.AgentStatus, &r.PaneID, &r.StartedAt)
	}); err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) systemMessages() []string {
	e.t.Helper()
	var out []string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(e.ctx, "SELECT m.content FROM messages m JOIN conversations c ON c.id = m.conversation_id WHERE c.bot_id = 'b' AND m.role = 'system' ORDER BY m.created_at, m.rowid")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) takeFlushes() int {
	n := e.flushes
	e.flushes = 0
	return n
}

func eq(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("messages = %q, want %q", got, want)
	}
}

func TestMigrationScreenBlocksWithoutSendingKeysAndReleasesAfterUserChoice(t *testing.T) {
	e := newEnv(t)
	e.tr.ObserveScreen(e.ctx, e.run("r"), fixture(t, "codex-0.157-model-migration.txt"))
	if e.run("r").AgentStatus != "blocked" || !e.tr.IsOpen("r") {
		t.Fatal("要補標 blocked 並開 episode")
	}
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint)
	e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
	if e.run("r").AgentStatus != "idle" || e.tr.IsOpen("r") {
		t.Fatal("框關掉要還原")
	}
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint, ClosedNote)
}

func TestAStartupDialogIsMarkedWhileTheRunIsStillStarting(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET state='starting', agent_status='unknown' WHERE id='r'")
	e.tr.ObserveScreen(e.ctx, e.run("r"), fixture(t, "codex-0.157-model-migration.txt"))
	if e.run("r").AgentStatus != "blocked" {
		t.Fatal("starting 期間的啟動框也要標")
	}
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint)
	e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
	if e.run("r").AgentStatus != "unknown" {
		t.Fatal("框關掉之後還原成啟動前的狀態")
	}
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint, ClosedNote)
}

func TestStaleDialogObservationDoesNotMutateEndedRun(t *testing.T) {
	e := newEnv(t)
	old := e.run("r")
	e.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r2','b','running','idle','pane-2','t')")
	e.tr.ObserveScreen(e.ctx, old, fixture(t, "codex-0.157-model-migration.txt"))
	if e.run("r").AgentStatus != "idle" || e.run("r2").AgentStatus != "idle" || e.tr.IsOpen("r") {
		t.Fatal("結束的 run 不能被補標")
	}
	if len(e.systemMessages()) != 0 || e.takeFlushes() != 0 {
		t.Fatal("過期的畫面不插訊息、不叫醒佇列")
	}
}

func TestOtherStartupDialogsBlockWithTheirOwnReasonAndReleaseWhenClosed(t *testing.T) {
	for _, c := range []struct{ name, file, has string }{
		{"update", "codex-0.155-update-menu.txt", "更新"},
		{"rate", "codex-0.157-rate-limit-switch.txt", "切換模型"},
	} {
		e := newEnv(t)
		screen := fixture(t, c.file)
		e.tr.ObserveScreen(e.ctx, e.run("r"), screen)
		if e.run("r").AgentStatus != "blocked" || !e.tr.IsOpen("r") {
			t.Fatalf("%s：要補標 blocked", c.name)
		}
		notes := e.systemMessages()
		if len(notes) != 1 || !strings.Contains(notes[0], c.has) || !strings.Contains(notes[0], "終端") {
			t.Fatalf("%s：%q", c.name, notes)
		}
		e.tr.ObserveScreen(e.ctx, e.run("r"), screen)
		if len(e.systemMessages()) != 1 {
			t.Fatalf("%s：同一個選單不重複講", c.name)
		}
		e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
		if e.run("r").AgentStatus != "idle" || e.tr.IsOpen("r") {
			t.Fatalf("%s：關掉後回到原本的狀態", c.name)
		}
		if m := e.systemMessages(); m[len(m)-1] != ClosedNote {
			t.Fatalf("%s：%q", c.name, m)
		}
	}
}

func TestANewerHerdrStatusSupersedesTheSyntheticBlockBeforeQueueRelease(t *testing.T) {
	e := newEnv(t)
	e.tr.ObserveScreen(e.ctx, e.run("r"), fixture(t, "codex-0.157-model-migration.txt"))
	e.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	e.takeFlushes()
	e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
	if e.run("r").AgentStatus != "working" || e.tr.IsOpen("r") {
		t.Fatal("不覆寫 herdr 較新的狀態")
	}
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint, ClosedNote)
	if e.takeFlushes() != 1 {
		t.Fatal("佇列要放行一次")
	}
}

func TestAnEndedRunReleasesTheSyntheticBlockedEpisode(t *testing.T) {
	e := newEnv(t)
	e.tr.ObserveScreen(e.ctx, e.run("r"), fixture(t, "codex-0.157-model-migration.txt"))
	e.exec("UPDATE runs SET state='exited' WHERE id='r'")
	e.takeFlushes()
	e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
	r := e.run("r")
	if r.State != "exited" || r.AgentStatus != "blocked" || e.tr.IsOpen("r") {
		t.Fatalf("結束的 run 不改寫、episode 收掉：%+v", r)
	}
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint)
	if e.takeFlushes() != 0 {
		t.Fatal("結束的 run 不叫醒佇列")
	}
}

func TestAFailedRestoreKeepsTheEpisodeUntilALaterPatrolSucceeds(t *testing.T) {
	e := newEnv(t)
	e.tr.ObserveScreen(e.ctx, e.run("r"), fixture(t, "codex-0.157-model-migration.txt"))
	e.takeFlushes()
	e.ddl(`CREATE TRIGGER refuse_codex_migration_restore BEFORE UPDATE OF agent_status ON runs
		WHEN OLD.agent_status='blocked' AND NEW.agent_status='idle' BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
	if e.run("r").AgentStatus != "blocked" || !e.tr.IsOpen("r") {
		t.Fatal("還原沒寫進去要留著 episode 重試")
	}
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint)
	if e.takeFlushes() != 0 {
		t.Fatal("還不能叫醒佇列")
	}
	e.ddl("DROP TRIGGER refuse_codex_migration_restore")
	e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
	if e.run("r").AgentStatus != "idle" || e.tr.IsOpen("r") {
		t.Fatal("下一輪要還原")
	}
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint, ClosedNote)
	if e.takeFlushes() != 1 {
		t.Fatal("放行一次")
	}
	e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
	eq(t, e.systemMessages(), composerdraft.CodexMigrationHint, ClosedNote)
	if e.takeFlushes() != 0 {
		t.Fatal("已收掉的 episode 不再放行")
	}
}

func TestADialogThatTurnsIntoAnotherDialogUpdatesTheReasonAndHint(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status='blocked' WHERE id='r'")
	e.tr.ObserveScreen(e.ctx, e.run("r"), fixture(t, "codex-0.157-model-migration.txt"))
	if r, _ := e.tr.OpenDialog("r"); r.Code != "codex_migration" {
		t.Fatalf("%+v", r)
	}
	update := fixture(t, "codex-0.155-update-menu.txt")
	e.tr.ObserveScreen(e.ctx, e.run("r"), update)
	if r, _ := e.tr.OpenDialog("r"); r.Code != "codex_update_menu" || r.Text != "codex 更新提示等待選擇" {
		t.Fatalf("%+v", r)
	}
	msgs := e.systemMessages()
	count := func(s string) int {
		n := 0
		for _, m := range msgs {
			if m == s {
				n++
			}
		}
		return n
	}
	if count(composerdraft.CodexMigrationHint) != 1 || count(composerdraft.CodexUpdateHint) != 1 {
		t.Fatalf("%q", msgs)
	}
	e.tr.ObserveScreen(e.ctx, e.run("r"), update)
	if len(e.systemMessages()) != len(msgs) {
		t.Fatal("同一張框不重講")
	}
}

func TestTheHookReviewBoxBlocksWithARestartHintAndSurvivesADaemonRestart(t *testing.T) {
	e := newEnv(t)
	review := fixture(t, "codex-0.169.1-hooks-review.txt")
	if d, ok := DialogOf(review); !ok || d.Code != "codex_hook_review" {
		t.Fatal("hook review")
	}
	e.tr.ObserveScreen(e.ctx, e.run("r"), review)
	if r, _ := e.tr.OpenDialog("r"); e.run("r").AgentStatus != "blocked" || r.Code != "codex_hook_review" {
		t.Fatalf("%+v", r)
	}
	notes := e.systemMessages()
	eq(t, notes, composerdraft.CodexHookReviewHint)
	if !strings.Contains(notes[0], "重新啟動這顆 bot 即可") || !strings.Contains(notes[0], "不會自動按鍵") {
		t.Fatal(notes[0])
	}
	e.tr.RetainRuns(nil)
	e.tr.ObserveScreen(e.ctx, e.run("r"), review)
	if r, _ := e.tr.OpenDialog("r"); !e.tr.IsOpen("r") || r.Code != "codex_hook_review" {
		t.Fatal("重啟後重新接手這個框")
	}
	eq(t, e.systemMessages(), composerdraft.CodexHookReviewHint)
	e.tr.ObserveScreen(e.ctx, e.run("r"), composer)
	if e.run("r").AgentStatus != "idle" || e.tr.IsOpen("r") {
		t.Fatal("框關掉後還原")
	}
	eq(t, e.systemMessages(), composerdraft.CodexHookReviewHint, ClosedNote)
}

func TestAnEpisodeOfARunThatEndedIsDropped(t *testing.T) {
	tr := New(Deps{})
	for _, id := range []string{"cmm-gone", "cmm-kept"} {
		tr.ep[id] = &episode{dialog: Dialog{Code: "codex_migration"}}
	}
	tr.RetainRuns([]string{"cmm-kept"})
	if tr.IsOpen("cmm-gone") || !tr.IsOpen("cmm-kept") {
		t.Fatal("retain")
	}
}

func TestSQLAndTextsMatchTheRustSource(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	dbrs := read("../../../../crates/am-base/src/db.rs")
	runner := read("../../../../daemon/src/runners/codex_model_migration.rs")
	module := read("../../../../crates/am-lifecycle/src/codex_model_migration.rs")
	for _, c := range []struct{ src, s string }{
		{dbrs, sqlCASStatus}, {dbrs, sqlIsCurrent}, {runner, sqlLastMessage}, {runner, "Duration::from_millis(800)"},
		{module, ClosedNote}, {module, composerdraft.CodexMigrationHint}, {module, composerdraft.CodexUpdateHint},
		{module, composerdraft.CodexRateLimitSwitchHint}, {module, composerdraft.CodexHookReviewHint},
	} {
		if !strings.Contains(c.src, c.s) {
			t.Errorf("Rust 來源找不到 %q", c.s)
		}
	}
	for code, text := range reasonText {
		if !strings.Contains(module, `code: "`+code+`", text: "`+text+`".into()`) {
			t.Errorf("reason %s/%s 與 Rust 不一致", code, text)
		}
	}
}

func TestOnBlockedWaitsTheSettleThenReadsTheScreen(t *testing.T) {
	e := newEnv(t)
	var slept time.Duration
	screen := fixture(t, "codex-0.157-model-migration.txt")
	e.tr.D.Go = func(ctx context.Context, _ string, fn func(context.Context)) { fn(ctx) }
	e.tr.D.Sleep = func(_ context.Context, d time.Duration) error { slept = d; return nil }
	e.tr.D.ReadPane = func(context.Context, db.Run, string) (string, bool) { return screen, true }
	answered := false
	e.tr.D.AnswerCwd = func(context.Context, db.Run, string) bool { return answered }
	e.tr.OnBlocked(e.ctx, e.run("r"))
	if slept != Settle || e.run("r").AgentStatus != "blocked" {
		t.Fatalf("slept %v status %s", slept, e.run("r").AgentStatus)
	}
	e.tr.RetainRuns(nil)
	e.exec("UPDATE runs SET agent_status='idle' WHERE id='r'")
	answered = true
	e.takeFlushes()
	e.tr.Observe(e.ctx, e.run("r"))
	if e.run("r").AgentStatus != "idle" || e.takeFlushes() != 1 {
		t.Fatal("cwd 提示答掉了就放行佇列，不再看框")
	}
	e.tr.D.BotKind = func(context.Context, string) (string, bool) { return "claude", true }
	answered = false
	e.tr.Observe(e.ctx, e.run("r"))
	if e.tr.IsOpen("r") {
		t.Fatal("不是 codex 不看")
	}
}
