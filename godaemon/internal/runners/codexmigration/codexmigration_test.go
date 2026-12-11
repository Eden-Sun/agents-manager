package codexmigration

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const fixtures = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/"

const seed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');`

const idle = "› Ask Codex to do anything\n"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(fixtures + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type storeMessages struct{ store *db.CoreStore }

func (m storeMessages) Insert(ctx context.Context, n messages.NewMessage) (out db.Message, err error) {
	err = m.store.Write(ctx, func(q db.CoreConn) error {
		out, err = messages.InsertTx(ctx, q, n)
		return err
	})
	return out, err
}

type cwdFake struct {
	locks    *appstate.BotLocks
	answer   bool
	err      error
	calls    int
	unlocked int
}

func (c *cwdFake) AnswerIfShown(_ context.Context, run db.Run) (bool, error) {
	c.calls++
	if guard, ok := c.locks.TryLockBot(ports.BotID(run.BotID)); ok {
		c.unlocked++
		guard.Unlock()
	}
	return c.answer, c.err
}

type rig struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	raw     *sql.DB
	panes   *portstest.FakeRunPaneReader
	tr      *Tracker
	mu      sync.Mutex
	flushes map[string]int
	emits   map[string]int
	locks   *appstate.BotLocks
	cwd     *cwdFake
	changed map[string]int
	childs  []string
	forgets []string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { raw.Close() })
	g := &rig{t: t, ctx: context.Background(), store: store, raw: raw, panes: portstest.NewFakeRunPaneReader(), flushes: map[string]int{}, emits: map[string]int{},
		locks: appstate.NewBotLocks(), changed: map[string]int{}}
	g.cwd = &cwdFake{locks: g.locks}
	g.tr, err = New(g.ctx, Deps{
		Store:             store,
		Panes:             g.panes,
		Locks:             g.locks,
		Tasks:             &portstest.FakeBgTasks{},
		Messages:          storeMessages{store},
		CwdPrompt:         g.cwd,
		EmitBotStatus:     func(_ context.Context, bot string) { g.mu.Lock(); g.emits[bot]++; g.mu.Unlock() },
		BotStatusChanged:  func(_ context.Context, bot string) { g.mu.Lock(); g.changed[bot]++; g.mu.Unlock() },
		OnChildBlocked:    func(run db.Run) { g.mu.Lock(); g.childs = append(g.childs, run.ID); g.mu.Unlock() },
		ChildAlertsForget: func(bot string) { g.mu.Lock(); g.forgets = append(g.forgets, bot); g.mu.Unlock() },
		FlushQueued:       func(bot string) { g.mu.Lock(); g.flushes[bot]++; g.mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *rig) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.raw.Exec(q, args...); err != nil {
		g.t.Fatal(q, err)
	}
}

func (g *rig) codexBot(name string) string {
	g.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,'p',?,'codex',?,'t')", name, name, "h-"+name)
	return name
}

func (g *rig) fakeRun(bot string) string {
	id := db.NewULID()
	g.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES (?,?,'running','idle','ws-1',?, 'agent', 'test', ?)",
		id, bot, "pane-"+bot, db.Now())
	return id
}

func (g *rig) run(id string) db.Run {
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

func (g *rig) systemMessages(bot string) []string {
	g.t.Helper()
	rows, err := g.raw.Query("SELECT m.content FROM messages m JOIN conversations c ON c.id=m.conversation_id WHERE c.bot_id=? AND m.role='system' ORDER BY m.created_at, m.rowid", bot)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func (g *rig) takeFlushes(bot string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := g.flushes[bot]
	delete(g.flushes, bot)
	return n
}

func (g *rig) observe(runID, screen string) { g.tr.ObserveScreen(g.ctx, g.run(runID), screen) }

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestMigrationScreenBlocksWithoutSendingKeysAndReleasesAfterUserChoice(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-migration")
	id := g.fakeRun(bot)
	g.observe(id, fixture(t, "codex-0.157-model-migration.txt"))
	if g.run(id).AgentStatus != "blocked" || !g.tr.IsOpen(id) {
		t.Fatal("blocked episode expected")
	}
	eq(t, g.systemMessages(bot), []string{WaitingHint})
	g.observe(id, idle)
	if g.run(id).AgentStatus != "idle" || g.tr.IsOpen(id) {
		t.Fatal("restored expected")
	}
	eq(t, g.systemMessages(bot), []string{WaitingHint, ClosedNote})
}

func TestAStartupDialogIsMarkedWhileTheRunIsStillStarting(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-migration-starting")
	id := g.fakeRun(bot)
	g.exec("UPDATE runs SET state='starting', agent_status='unknown' WHERE id=?", id)
	g.observe(id, fixture(t, "codex-0.157-model-migration.txt"))
	if g.run(id).AgentStatus != "blocked" {
		t.Fatal("starting 期間的啟動框也要標")
	}
	eq(t, g.systemMessages(bot), []string{WaitingHint})
	g.observe(id, idle)
	if g.run(id).AgentStatus != "unknown" {
		t.Fatal("框關掉之後還原成啟動前的狀態")
	}
	eq(t, g.systemMessages(bot), []string{WaitingHint, ClosedNote})
}

func TestStaleDialogObservationDoesNotMutateEndedRun(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-migration-stale-run")
	oldID := g.fakeRun(bot)
	old := g.run(oldID)
	g.exec("UPDATE runs SET state='stopped' WHERE id=?", oldID)
	current := g.fakeRun(bot)
	g.tr.ObserveScreen(g.ctx, old, fixture(t, "codex-0.157-model-migration.txt"))
	if g.run(oldID).AgentStatus != "idle" || g.run(current).AgentStatus != "idle" {
		t.Fatal("runs must stay idle")
	}
	if g.tr.IsOpen(oldID) || len(g.systemMessages(bot)) != 0 || g.takeFlushes(bot) != 0 {
		t.Fatal("stale screen must not open an episode, alert or wake the queue")
	}
}

func TestOtherStartupDialogsBlockWithTheirOwnReasonAndReleaseWhenClosed(t *testing.T) {
	for _, c := range []struct{ name, file, has string }{
		{"update", "codex-0.155-update-menu.txt", "更新"},
		{"rate", "codex-0.157-rate-limit-switch.txt", "切換模型"},
	} {
		g := newRig(t)
		bot := g.codexBot("codex-dialog-" + c.name)
		id := g.fakeRun(bot)
		screen := fixture(t, c.file)
		g.observe(id, screen)
		if g.run(id).AgentStatus != "blocked" || !g.tr.IsOpen(id) {
			t.Fatal(c.name, "要補標 blocked")
		}
		notes := g.systemMessages(bot)
		if len(notes) != 1 || !strings.Contains(notes[0], c.has) || !strings.Contains(notes[0], "終端") {
			t.Fatal(c.name, notes)
		}
		g.observe(id, screen)
		if len(g.systemMessages(bot)) != 1 {
			t.Fatal(c.name, "同一個選單不重複講")
		}
		g.observe(id, idle)
		notes = g.systemMessages(bot)
		if g.run(id).AgentStatus != "idle" || g.tr.IsOpen(id) || notes[len(notes)-1] != ClosedNote {
			t.Fatal(c.name, notes)
		}
	}
}

func TestANewerHerdrStatusSupersedesTheSyntheticBlockBeforeQueueRelease(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-migration-superseded")
	id := g.fakeRun(bot)
	g.observe(id, fixture(t, "codex-0.157-model-migration.txt"))
	g.exec("UPDATE runs SET agent_status='working' WHERE id=?", id)
	g.takeFlushes(bot)
	g.observe(id, idle)
	if g.run(id).AgentStatus != "working" || g.tr.IsOpen(id) {
		t.Fatal("do not overwrite herdr's newer state; episode superseded")
	}
	eq(t, g.systemMessages(bot), []string{WaitingHint, ClosedNote})
	if n := g.takeFlushes(bot); n != 1 {
		t.Fatal(n)
	}
}

func TestAnEndedRunReleasesTheSyntheticBlockedEpisode(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-migration-ended")
	id := g.fakeRun(bot)
	g.observe(id, fixture(t, "codex-0.157-model-migration.txt"))
	g.exec("UPDATE runs SET state='exited' WHERE id=?", id)
	g.takeFlushes(bot)
	g.observe(id, idle)
	run := g.run(id)
	if run.State != "exited" || run.AgentStatus != "blocked" || g.tr.IsOpen(id) {
		t.Fatal(run.State, run.AgentStatus)
	}
	eq(t, g.systemMessages(bot), []string{WaitingHint})
	if g.takeFlushes(bot) != 0 {
		t.Fatal("an ended run cannot wake the queue")
	}
}

func TestAFailedRestoreKeepsTheEpisodeUntilALaterPatrolSucceeds(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-migration-restore")
	id := g.fakeRun(bot)
	g.observe(id, fixture(t, "codex-0.157-model-migration.txt"))
	conv, err := db.EnsureConversationID(g.ctx, g.store, bot)
	if err != nil {
		t.Fatal(err)
	}
	g.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES (?,?,'web','queued','pending','next prompt',?)", db.NewULID(), conv, db.Now())
	g.takeFlushes(bot)
	g.exec(`CREATE TRIGGER refuse_codex_migration_restore BEFORE UPDATE OF agent_status ON runs
             WHEN OLD.agent_status='blocked' AND NEW.agent_status='idle' BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	g.observe(id, idle)
	if g.run(id).AgentStatus != "blocked" || !g.tr.IsOpen(id) || g.takeFlushes(bot) != 0 {
		t.Fatal("restore did not commit; episode retained; queue not woken")
	}
	eq(t, g.systemMessages(bot), []string{WaitingHint})
	g.exec("DROP TRIGGER refuse_codex_migration_restore")
	g.observe(id, idle)
	if g.run(id).AgentStatus != "idle" || g.tr.IsOpen(id) || g.takeFlushes(bot) != 1 {
		t.Fatal("later patrol restores once")
	}
	eq(t, g.systemMessages(bot), []string{WaitingHint, ClosedNote})
	g.observe(id, idle)
	eq(t, g.systemMessages(bot), []string{WaitingHint, ClosedNote})
	if g.takeFlushes(bot) != 0 {
		t.Fatal("resolved episode wakes the queue once")
	}
}

func TestADialogThatTurnsIntoAnotherDialogUpdatesTheReasonAndHint(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-dialog-swap")
	id := g.fakeRun(bot)
	g.exec("UPDATE runs SET agent_status='blocked' WHERE id=?", id)
	update := fixture(t, "codex-0.155-update-menu.txt")
	g.observe(id, fixture(t, "codex-0.157-model-migration.txt"))
	if d, ok := g.tr.OpenDialog(id); !ok || d != Migration {
		t.Fatal(d, ok)
	}
	g.observe(id, update)
	if d, ok := g.tr.OpenDialog(id); !ok || d != UpdateMenu {
		t.Fatal(d, ok)
	}
	msgs := g.systemMessages(bot)
	if slices.Index(msgs, WaitingHint) < 0 || slices.Index(msgs, UpdateWaitingHint) < 0 || len(msgs) != 2 {
		t.Fatal(msgs)
	}
	g.observe(id, update)
	if len(g.systemMessages(bot)) != len(msgs) {
		t.Fatal("the same dialog is not announced again")
	}
}

func TestTheHookReviewBoxBlocksWithARestartHintAndSurvivesADaemonRestart(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-hook-review")
	id := g.fakeRun(bot)
	review := fixture(t, "codex-0.169.1-hooks-review.txt")
	if d, ok := DialogOf(review); !ok || d != HookReview {
		t.Fatal(d, ok)
	}
	g.observe(id, review)
	if g.run(id).AgentStatus != "blocked" {
		t.Fatal("blocked expected")
	}
	if d, _ := g.tr.OpenDialog(id); d.Reason().Code != "codex_hook_review" {
		t.Fatal(d)
	}
	notes := g.systemMessages(bot)
	eq(t, notes, []string{HookReviewWaitingHint})
	if !strings.Contains(notes[0], "重新啟動這顆 bot 即可") || !strings.Contains(notes[0], "不會自動按鍵") {
		t.Fatal(notes[0])
	}
	g.tr.drop(id)
	g.observe(id, review)
	if !g.tr.IsOpen(id) {
		t.Fatal("重啟後重新接手這個框")
	}
	if d, _ := g.tr.OpenDialog(id); d.Reason().Code != "codex_hook_review" {
		t.Fatal(d)
	}
	eq(t, g.systemMessages(bot), []string{HookReviewWaitingHint})
	g.observe(id, idle)
	if g.run(id).AgentStatus != "idle" || g.tr.IsOpen(id) {
		t.Fatal("框關掉後還原")
	}
	eq(t, g.systemMessages(bot), []string{HookReviewWaitingHint, ClosedNote})
}

func TestAnEpisodeOfARunThatEndedIsDropped(t *testing.T) {
	g := newRig(t)
	for _, id := range []string{"cmm-gone", "cmm-kept"} {
		g.tr.open[id] = &episode{dialog: Migration}
	}
	g.tr.RetainRuns([]string{"cmm-kept"})
	if g.tr.IsOpen("cmm-gone") || !g.tr.IsOpen("cmm-kept") {
		t.Fatal("retain")
	}
}

func TestObserveReadsThePaneAndSkipsNonCodexBots(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-observe")
	id := g.fakeRun(bot)
	g.panes.SetPlain("pane-"+bot, fixture(t, "codex-0.157-model-migration.txt"))
	g.tr.OnBlocked(g.run(id))
	deadline := time.Now().Add(5 * time.Second)
	for !g.tr.IsOpen(id) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !g.tr.IsOpen(id) || g.run(id).AgentStatus != "blocked" {
		t.Fatal("OnBlocked observes after the settle delay")
	}
	g.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('cl','p','cl','claude','h-cl','t')")
	cl := g.fakeRun("cl")
	g.panes.SetPlain("pane-cl", fixture(t, "codex-0.157-model-migration.txt"))
	g.tr.Observe(g.ctx, g.run(cl))
	if g.tr.IsOpen(cl) || g.run(cl).AgentStatus != "idle" {
		t.Fatal("non-codex bot must be ignored")
	}
}

func (g *rig) openEpisode(bot string) string {
	g.t.Helper()
	g.panes.SetPlain("pane-"+bot, fixture(g.t, "codex-0.157-model-migration.txt"))
	id := g.fakeRun(bot)
	g.observe(id, fixture(g.t, "codex-0.157-model-migration.txt"))
	if !g.tr.IsOpen(id) {
		g.t.Fatal("episode")
	}
	g.panes.SetPlain("pane-"+bot, fixture(g.t, "codex-0.172-cwd-fork-prompt.txt"))
	g.takeFlushes(bot)
	return id
}

func TestAShownCwdPromptIsAnsweredUnderTheBotLockAndReleasesTheQueue(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-cwd")
	id := g.openEpisode(bot)
	g.cwd.answer = true
	g.tr.Observe(g.ctx, g.run(id))
	if g.cwd.calls != 1 || g.cwd.unlocked != 0 {
		t.Fatal("answered once while holding the bot lock", g.cwd.calls, g.cwd.unlocked)
	}
	if g.changed[bot] != 1 || g.takeFlushes(bot) != 1 || !g.tr.IsOpen(id) {
		t.Fatal("an answered prompt reports status, flushes the queue and skips the dialog pass", g.changed[bot], g.tr.IsOpen(id))
	}
	if guard, ok := g.locks.TryLockBot(ports.BotID(bot)); !ok {
		t.Fatal("the bot lock is released")
	} else {
		guard.Unlock()
	}
}

func TestACwdPromptFallsThroughToTheDialogPassWhenNotAnswered(t *testing.T) {
	for name, set := range map[string]func(g *rig, bot string) func(){
		"lock busy": func(g *rig, bot string) func() {
			guard, _ := g.locks.TryLockBot(ports.BotID(bot))
			g.cwd.answer = true
			return guard.Unlock
		},
		"not answered": func(g *rig, _ string) func() { return func() {} },
		"answer error": func(g *rig, _ string) func() {
			g.cwd.answer, g.cwd.err = true, errors.New("pane gone")
			return func() {}
		},
	} {
		g := newRig(t)
		bot := g.codexBot("codex-cwd")
		id := g.openEpisode(bot)
		release := set(g, bot)
		g.tr.Observe(g.ctx, g.run(id))
		release()
		wantCalls := 1
		if name == "lock busy" {
			wantCalls = 0
		}
		if g.cwd.calls != wantCalls || g.changed[bot] != 0 {
			t.Fatal(name, "calls", g.cwd.calls, "status", g.changed[bot])
		}
		if g.tr.IsOpen(id) || g.run(id).AgentStatus != "idle" {
			t.Fatal(name, "the dialog pass still runs and closes the episode")
		}
		if n := g.takeFlushes(bot); n != 1 {
			t.Fatal(name, "only the episode close flushes the queue, not the failed answer:", n)
		}
	}
}

func TestAScreenWithoutTheCwdPromptNeverAsksToAnswerIt(t *testing.T) {
	g := newRig(t)
	bot := g.codexBot("codex-cwd")
	id := g.openEpisode(bot)
	g.panes.SetPlain("pane-"+bot, idle)
	g.cwd.answer = true
	g.tr.Observe(g.ctx, g.run(id))
	if g.cwd.calls != 0 || g.tr.IsOpen(id) {
		t.Fatal(g.cwd.calls, g.tr.IsOpen(id))
	}
}

func TestSQLMatchesTheRustSourcesVerbatim(t *testing.T) {
	base, err := os.ReadFile("../../../../crates/am-base/src/db.rs")
	if err != nil {
		t.Fatal(err)
	}
	mig, err := os.ReadFile("../../../../daemon/src/runners/codex_model_migration.rs")
	if err != nil {
		t.Fatal(err)
	}
	consts, err := os.ReadFile("../../../../crates/am-lifecycle/src/codex_model_migration.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		src  []byte
		want string
	}{
		{base, `"` + sqlCASAgentStatus + `"`},
		{base, `"` + sqlIsCurrentRun + `"`},
		{mig, `"` + sqlLastMessage + `"`},
		{mig, "const SETTLE: Duration = Duration::from_millis(800);"},
		{consts, `"` + WaitingHint + `"`},
		{consts, `"` + UpdateWaitingHint + `"`},
		{consts, `"` + RateLimitWaitingHint + `"`},
		{consts, `"` + HookReviewWaitingHint + `"`},
		{consts, `"` + ClosedNote + `"`},
	} {
		if !strings.Contains(string(c.src), c.want) {
			t.Errorf("drifted from Rust: %s", c.want)
		}
	}
	for _, d := range []Dialog{Migration, UpdateMenu, RateLimitSwitch, HookReview} {
		r := d.Reason()
		if !strings.Contains(string(consts), `code: "`+r.Code+`", text: "`+r.Text+`".into()`) {
			t.Errorf("reason drifted: %+v", r)
		}
	}
	if Settle != 800*time.Millisecond {
		t.Fatal(Settle)
	}
}
