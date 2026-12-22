package claudelive

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type world struct {
	bots          map[string]*db.Bot
	runs          map[string]*db.Run
	screens       map[string]string
	failBot       bool
	failRuntime   bool
	changed, stat []string
	locks, writes int
}

func newWorld() *world {
	return &world{bots: map[string]*db.Bot{}, runs: map[string]*db.Run{}, screens: map[string]string{}}
}

func (w *world) bot(id, managedBy string, model, effort *string) {
	w.bots[id] = &db.Bot{ID: id, Name: id, ManagedBy: managedBy, Model: model, Effort: effort}
}

func (w *world) run(id, bot string) db.Run {
	pane := "w1:p1"
	r := &db.Run{ID: id, BotID: bot, PaneID: &pane}
	w.runs[id] = r
	return *r
}

func (w *world) LockBot(context.Context, string) (func(), error) {
	w.locks++
	return func() {}, nil
}
func (w *world) FreshVisible(_ context.Context, run db.Run) (string, bool) {
	s, ok := w.screens[run.BotID]
	return s, ok
}
func (w *world) Bot(_ context.Context, id string) (*db.Bot, error) {
	b := *w.bots[id]
	return &b, nil
}
func (w *world) Run(_ context.Context, id string) (*db.Run, error) {
	r := *w.runs[id]
	return &r, nil
}
func (w *world) ClearChildEffort(_ context.Context, id string) error {
	if w.failBot {
		return errors.New("boom")
	}
	w.bots[id].Effort = nil
	return nil
}
func (w *world) WriteRuntime(_ context.Context, id string, model, effort *string) error {
	w.writes++
	if w.failRuntime {
		return errors.New("boom")
	}
	if model != nil {
		w.runs[id].RuntimeModel = model
	}
	if effort != nil {
		w.runs[id].RuntimeEffort = effort
	}
	return nil
}
func (w *world) WriteBot(_ context.Context, id string, model, effort *string) error {
	if w.failBot {
		return errors.New("boom")
	}
	if model != nil {
		w.bots[id].Model = model
	}
	if effort != nil {
		w.bots[id].Effort = effort
	}
	return nil
}
func (w *world) EmitBotChanged(_ context.Context, id string) { w.changed = append(w.changed, id) }
func (w *world) EmitBotStatus(_ context.Context, id string)  { w.stat = append(w.stat, id) }

func eq(t *testing.T, got, want *string, msg string) {
	t.Helper()
	if !same(got, want) {
		g, w := "<nil>", "<nil>"
		if got != nil {
			g = *got
		}
		if want != nil {
			w = *want
		}
		t.Fatalf("%s: got %s want %s", msg, g, w)
	}
}

func TestAChildFollowsTheSwitchAndAUserBotOnlyAfterItsBaseline(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("kid", "child", p("claude-opus-5-5"), p("xhigh"))
	run := w.run("r1", "kid")
	w.screens["kid"] = screen
	b.Observe(ctx, w, run, screen)
	eq(t, w.bots["kid"].Model, p("claude-sonnet-5-5"), "子 agent 的設定跟著改")
	eq(t, w.bots["kid"].Effort, p("high"), "子 agent 的 effort")
	eq(t, w.runs["r1"].RuntimeModel, p("claude-sonnet-5-5"), "runtime")

	w.bot("user", "user", nil, nil)
	run = w.run("r2", "user")
	w.screens["user"] = screen
	b.Observe(ctx, w, run, screen)
	eq(t, w.runs["r2"].RuntimeModel, nil, "第一次看到的只當基準")
	later := screen + "\n❯ /model haiku\n  ⎿  Set model to Haiku 4.5 and saved\n"
	w.screens["user"] = later
	b.Observe(ctx, w, run, later)
	eq(t, w.runs["r2"].RuntimeModel, p("claude-haiku-4-5"), "之後變了才採用")
	eq(t, w.bots["user"].Model, nil, "一般 bot 的設定不動")
}

func TestAChildWhoseModelMatchesItsSettingStillRecordsTheRuntimeModel(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("kid", "child", p("claude-sonnet-5-5"), nil)
	run := w.run("r1", "kid")
	w.screens["kid"] = screen
	b.Observe(ctx, w, run, screen)
	eq(t, w.runs["r1"].RuntimeModel, p("claude-sonnet-5-5"), "model")
	eq(t, w.runs["r1"].RuntimeEffort, p("high"), "effort")
}

func TestASwitchTypedBeforeTheFirstSweepOfAFreshRunIsAdopted(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("fresh", "user", nil, nil)
	run := w.run("r1", "fresh")
	b.StartFresh("r1")
	w.screens["fresh"] = screen
	b.Observe(ctx, w, run, screen)
	eq(t, w.runs["r1"].RuntimeModel, p("claude-sonnet-5-5"), "model 第一輪就採用")
	eq(t, w.runs["r1"].RuntimeEffort, p("high"), "effort 第一輪就採用")
	eq(t, w.bots["fresh"].Model, nil, "一般 bot 的設定不動")
}

func TestAChildWhoseBotUpdateFailedIsCaughtUpOnTheNextSweep(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("kid", "child", p("claude-opus-5-5"), p("xhigh"))
	run := w.run("r1", "kid")
	w.screens["kid"] = screen
	w.failBot = true
	b.Observe(ctx, w, run, screen)
	eq(t, w.runs["r1"].RuntimeModel, p("claude-sonnet-5-5"), "run 已寫入")
	eq(t, w.bots["kid"].Model, p("claude-opus-5-5"), "bot 還沒跟上")
	w.failBot = false
	b.Observe(ctx, w, run, screen)
	eq(t, w.bots["kid"].Model, p("claude-sonnet-5-5"), "下一輪補上 model")
	eq(t, w.bots["kid"].Effort, p("high"), "下一輪補上 effort")
}

func childWithEffort(w *world, id, managedBy string, runtime *string) db.Run {
	w.bot(id, managedBy, nil, p("high"))
	run := w.run("run-"+id, id)
	w.runs["run-"+id].RuntimeEffort = runtime
	w.screens[id] = auto
	return run
}

func TestEffortAutoClearsAChildsSettingButNeverStoresTheWordDefault(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	run := childWithEffort(w, "kid", "child", p("high"))
	b.Observe(ctx, w, run, auto)
	eq(t, w.bots["kid"].Effort, nil, "設定清成 NULL")
	eq(t, w.runs[run.ID].RuntimeEffort, p("default"), "runtime 記 default")
}

func TestEffortAutoDoesNotClearWhenUnknownAlreadyDefaultOrNotAChild(t *testing.T) {
	for _, c := range []struct {
		name, managedBy string
		runtime         *string
	}{{"unk", "child", nil}, {"dflt", "child", p("default")}, {"user", "user", p("high")}} {
		w, b, ctx := newWorld(), NewBaselines(), context.Background()
		run := childWithEffort(w, c.name, c.managedBy, c.runtime)
		if c.managedBy == "user" {
			b.StartFresh(run.ID)
		}
		b.Observe(ctx, w, run, auto)
		eq(t, w.bots[c.name].Effort, p("high"), c.name+"：設定不動")
		eq(t, w.runs[run.ID].RuntimeEffort, p("default"), c.name+"：runtime 照畫面")
	}
}

func TestAFailedClearKeepsRuntimeUnconvergedSoTheNextSweepRetries(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	run := childWithEffort(w, "kid", "child", p("high"))
	w.failBot = true
	b.Observe(ctx, w, run, auto)
	eq(t, w.bots["kid"].Effort, p("high"), "設定沒動")
	eq(t, w.runs[run.ID].RuntimeEffort, p("high"), "runtime 沒動")
	w.failBot = false
	b.Observe(ctx, w, run, auto)
	eq(t, w.bots["kid"].Effort, nil, "下一輪清掉")
	eq(t, w.runs[run.ID].RuntimeEffort, p("default"), "下一輪補上")
}

func TestAFailedRuntimeWriteAfterClearConvergesOnTheNextSweep(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	run := childWithEffort(w, "kid", "child", p("high"))
	w.failRuntime = true
	b.Observe(ctx, w, run, auto)
	eq(t, w.bots["kid"].Effort, nil, "設定已清")
	eq(t, w.runs[run.ID].RuntimeEffort, p("high"), "runtime 還沒收斂")
	w.failRuntime = false
	b.Observe(ctx, w, run, auto)
	eq(t, w.bots["kid"].Effort, nil, "不回頭寫回")
	eq(t, w.runs[run.ID].RuntimeEffort, p("default"), "runtime 補上")
}

func TestToolOutputDoesNotChangeAChildRuntimeOrConfiguredModel(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("kid", "child", p("claude-opus-5-5"), p("xhigh"))
	run := w.run("r1", "kid")
	tool := "⏺ Bash(cat source.rs)\n  ⎿ Set model to Sonnet 5.5 and saved as your default for new sessions\n" +
		"⏺ Bash(cat tests.rs)\n  ⎿ Set effort level to high (saved as your default for new sessions): output\n"
	w.screens["kid"] = tool
	b.Observe(ctx, w, run, tool)
	eq(t, w.bots["kid"].Model, p("claude-opus-5-5"), "model 不動")
	eq(t, w.bots["kid"].Effort, p("xhigh"), "effort 不動")
	eq(t, w.runs["r1"].RuntimeModel, nil, "runtime model 不動")
	eq(t, w.runs["r1"].RuntimeEffort, nil, "runtime effort 不動")
}

func TestAStaleScreenSnapshotDoesNotOverwriteASwitchAlreadyOnThePane(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	fresh := "❯ /model haiku\n  ⎿  Set model to Haiku 4.5 and saved\n"
	w.bot("kid", "child", p("claude-opus-5-5"), p("high"))
	run := w.run("r1", "kid")
	w.screens["kid"] = fresh
	b.Observe(ctx, w, run, screen)
	eq(t, w.bots["kid"].Model, p("claude-haiku-4-5"), "採用鎖內重讀")
	if len(w.changed) == 0 {
		t.Fatal("bot_changed 要發")
	}
	w.bot("user", "user", p("claude-opus-5-5"), nil)
	run = w.run("r2", "user")
	b.StartFresh("r2")
	w.screens["user"] = fresh
	b.Observe(ctx, w, run, screen)
	eq(t, w.bots["user"].Model, p("claude-opus-5-5"), "母 bot 設定不被畫面蓋掉")
	eq(t, w.runs["r2"].RuntimeModel, p("claude-haiku-4-5"), "runtime 照重讀")
}

func TestAUserSwitchWhoseRunWriteFailedIsAdoptedOnTheNextSweep(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("user", "user", nil, nil)
	run := w.run("r1", "user")
	base := "❯ /model opus\n  ⎿  Set model to Opus 5.5 and saved as your default for new sessions\n"
	w.screens["user"] = base
	b.Observe(ctx, w, run, base)
	w.failRuntime = true
	w.screens["user"] = screen
	b.Observe(ctx, w, run, screen)
	eq(t, w.runs["r1"].RuntimeModel, nil, "寫入失敗，什麼都沒記")
	w.failRuntime = false
	b.Observe(ctx, w, run, screen)
	eq(t, w.runs["r1"].RuntimeModel, p("claude-sonnet-5-5"), "下一輪補上")
}

func TestRetainRunsDropsFinishedRuns(t *testing.T) {
	b := NewBaselines()
	b.StartFresh("a")
	b.StartFresh("b")
	b.RetainRuns([]string{"b"})
	if b.Has("a") || !b.IsFresh("b") {
		t.Fatal("只留還在跑的 run")
	}
}

func TestAScreenWithoutASwitchTakesNoLockAndReadsNothing(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("kid", "child", nil, nil)
	run := w.run("r1", "kid")
	w.screens["kid"] = screen
	b.Observe(ctx, w, run, "❯ hello\n")
	if w.locks != 0 || w.writes != 0 {
		t.Fatalf("畫面上沒有切換就不拿鎖：locks=%d writes=%d", w.locks, w.writes)
	}
}

func TestAUserBotSeeingTheSameSwitchAgainWritesNothing(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("user", "user", nil, nil)
	run := w.run("r1", "user")
	w.screens["user"] = screen
	b.Observe(ctx, w, run, screen)
	b.Observe(ctx, w, run, screen)
	if w.writes != 0 || len(w.stat) != 0 {
		t.Fatalf("跟基準一樣就不寫：writes=%d stat=%v", w.writes, w.stat)
	}
	eq(t, w.runs["r1"].RuntimeModel, nil, "runtime 不動")
}

func TestARuntimeAlreadyMatchingIsNotRewrittenAndAChangeEmitsStatusOnce(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("kid", "child", p("claude-sonnet-5-5"), p("high"))
	run := w.run("r1", "kid")
	w.runs["r1"].RuntimeModel, w.runs["r1"].RuntimeEffort = p("claude-sonnet-5-5"), p("high")
	w.screens["kid"] = screen
	b.Observe(ctx, w, run, screen)
	if w.writes != 0 || len(w.stat) != 0 || len(w.changed) != 0 {
		t.Fatalf("已經一致就不寫、不推：writes=%d stat=%v changed=%v", w.writes, w.stat, w.changed)
	}
	w.runs["r1"].RuntimeModel = p("claude-opus-5-5")
	b.Observe(ctx, w, run, screen)
	if w.writes != 1 || len(w.stat) != 1 || w.stat[0] != "kid" {
		t.Fatalf("變了寫一次、推一次 bot_status：writes=%d stat=%v", w.writes, w.stat)
	}
}

func TestAFreshRunStopsBeingFreshOnceASwitchIsAdopted(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	w.bot("user", "user", nil, nil)
	run := w.run("r1", "user")
	b.StartFresh("r1")
	if !b.IsFresh("r1") || b.IsFresh("other") {
		t.Fatal("剛起的 run 才算 fresh")
	}
	w.screens["user"] = screen
	b.Observe(ctx, w, run, screen)
	if b.IsFresh("r1") || !b.Has("r1") {
		t.Fatal("採用過切換之後就不是 fresh")
	}
}

func TestAChildLaunchedByTurboNeverSavesFableAsItsOwnModel(t *testing.T) {
	const fable = "❯ /model fable\n  ⎿  Set model to Fable 5.2 and saved as your default for new sessions\n"
	for _, c := range []struct {
		name, rev string
		kept      bool
	}{{"turbo", "abc.turbo", true}, {"own choice", "abc", false}} {
		w, b, ctx := newWorld(), NewBaselines(), context.Background()
		w.bot("kid", "child", p("claude-opus-5-5"), nil)
		run := w.run("r1", "kid")
		w.runs["r1"].PolicyRev = p(c.rev)
		w.screens["kid"] = fable
		b.Observe(ctx, w, run, fable)
		if got := *w.bots["kid"].Model; (got == "claude-opus-5-5") != c.kept {
			t.Fatal(c.name, got)
		}
	}
}
