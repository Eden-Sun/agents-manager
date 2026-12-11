package groklive

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const footerLow = "  ⏺ Switched to Grok 4.7 (low effort)\n\n" +
	"  ╭────────────────────────────────────────────────╮\n" +
	"  │ ❯                                              │\n" +
	"  ╰────────────── Grok 4.7 (low) · always-approve ─╯\n\n" +
	"  Shift+Tab:mode  │  Ctrl+.:shortcuts\n"

func s(v *string) string {
	if v == nil {
		return "<nil>"
	}
	return *v
}

func TestReadsModelAndEffortOffTheComposerFooter(t *testing.T) {
	r, ok := ParseFooter(footerLow)
	if !ok || s(r.Model) != "grok-4.7" || s(r.Effort) != "low" {
		t.Fatalf("%v %s %s", ok, s(r.Model), s(r.Effort))
	}
}

func TestConversationTextIsNotTheFooter(t *testing.T) {
	if _, ok := ParseFooter("  ⏺ Switched to Grok 4.7 (low effort)\n  我們用 Grok 4.6 (high) 試過\n"); ok {
		t.Fatal("對話不是框底")
	}
	if _, ok := ParseFooter("  ╰──────────────╯\n"); ok {
		t.Fatal("純線條的框底不是模型")
	}
	quoted := "  ╰── Grok 4.6 (high) · always-approve ─╯\n  ⏺ 舊框\n" + footerLow
	if r, _ := ParseFooter(quoted); s(r.Effort) != "low" {
		t.Fatalf("取最下面那個框底：%s", s(r.Effort))
	}
}

func TestAQuotedFooterAboveAWrappedComposerIsNotTheRuntime(t *testing.T) {
	screen := "  ⏺ 框底長這樣：\n" +
		"  ╰────────────── Grok 4.7 (low) · always-approve ─╯\n\n" +
		"  ╭────────────────────────────────────────────────╮\n" +
		"  │ ❯                                              │\n" +
		"  ╰────────────── Grok\n" +
		"  4.7 (high) · always-approve ─╯\n"
	r, ok := ParseFooter(screen)
	if !ok || s(r.Model) != "grok-4.7" || s(r.Effort) != "high" {
		t.Fatalf("%v %s %s", ok, s(r.Model), s(r.Effort))
	}
}

func TestAQuotedFooterWithNoComposerBoxInTheTailIsUnread(t *testing.T) {
	screen := "  ╰────────────── Grok 4.7 (low) · always-approve ─╯\n" + strings.Repeat("  1. low\n", 8)
	if _, ok := ParseFooter(screen); ok {
		t.Fatal("底部沒有框就是讀不到")
	}
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('kid','p','kid','grok','h1','t','child','grok-4.6','high');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('usr','p','usr','grok','h2','t','user','grok-4.6','high');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rk','kid','running','idle','w1:p1','test','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, runtime_model) VALUES ('ru','usr','running','idle','w1:p2','test','t','grok-4.6');`

type fx struct {
	st      Store
	changed []string
	status  []string
}

func newFx(t *testing.T) *fx {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	f := &fx{}
	f.st = Store{DB: store,
		Emit: func(_ context.Context, _ string, p map[string]any) {
			f.changed = append(f.changed, p["bot_id"].(string))
		},
		EmitStat: func(_ context.Context, id string) { f.status = append(f.status, id) }}
	return f
}

func (f *fx) run(t *testing.T, id string) db.Run {
	r, err := f.st.Run(context.Background(), id)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	return *r
}

func (f *fx) bot(t *testing.T, id string) db.Bot {
	b, err := f.st.Bot(context.Background(), id)
	if err != nil || b == nil {
		t.Fatal(err)
	}
	return *b
}

func TestAChildFollowsTheFooterIntoRuntimeAndSettings(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	if !CorrectRuntimeFromScreen(ctx, f.st, "rk", footerLow) {
		t.Fatal("child 未知的 runtime 也要補")
	}
	r, b := f.run(t, "rk"), f.bot(t, "kid")
	if s(r.RuntimeModel) != "grok-4.7" || s(r.RuntimeEffort) != "low" || s(b.Model) != "grok-4.7" || s(b.Effort) != "low" {
		t.Fatalf("run %s/%s bot %s/%s", s(r.RuntimeModel), s(r.RuntimeEffort), s(b.Model), s(b.Effort))
	}
	if len(f.changed) != 1 || len(f.status) != 1 {
		t.Fatalf("changed %v status %v", f.changed, f.status)
	}
	if CorrectRuntimeFromScreen(ctx, f.st, "rk", footerLow) {
		t.Fatal("一樣的框底不再改")
	}
}

func TestAUserBotOnlyCorrectsKnownRuntimeAndNeverItsSettings(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	if !CorrectRuntimeFromScreen(ctx, f.st, "ru", footerLow) {
		t.Fatal("已知的 model 要校正")
	}
	r, b := f.run(t, "ru"), f.bot(t, "usr")
	if s(r.RuntimeModel) != "grok-4.7" || r.RuntimeEffort != nil {
		t.Fatalf("model 校正、未知的 effort 不補：%s/%s", s(r.RuntimeModel), s(r.RuntimeEffort))
	}
	if s(b.Model) != "grok-4.6" || s(b.Effort) != "high" || len(f.changed) != 0 {
		t.Fatalf("一般 bot 設定不動：%s/%s %v", s(b.Model), s(b.Effort), f.changed)
	}
}

type syncFx struct {
	*Store
	active string
	screen string
	reads  int
}

func (x *syncFx) LockBot(context.Context, string) (func(), error) { return func() {}, nil }
func (x *syncFx) ActiveRunID(context.Context, string) (string, bool) {
	return x.active, x.active != ""
}
func (x *syncFx) ReadVisible(_ context.Context, _, _ string, lines uint32) (string, bool) {
	x.reads++
	if lines != 60 {
		panic("grok 讀 60 行")
	}
	return x.screen, true
}

func TestSyncRuntimeSkipsTheReadWhenTheHintMatchesAndTheRunIsStale(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	x := &syncFx{Store: &f.st, active: "rk", screen: footerLow}
	same := "  ╭──╮\n  ╰── Grok 4.6 (high) · always-approve ─╯\n"
	if err := f.st.WriteRuntime(ctx, "rk", p("grok-4.6"), p("high")); err != nil {
		t.Fatal(err)
	}
	SyncRuntime(ctx, x, "kid", "rk", "w1:p1", &same)
	if x.reads != 0 {
		t.Fatal("hint 跟 runtime 一樣就不讀")
	}
	x.active = "other"
	SyncRuntime(ctx, x, "kid", "rk", "w1:p1", nil)
	if x.reads != 0 {
		t.Fatal("不是現役 run 就不讀")
	}
	x.active = "rk"
	SyncRuntime(ctx, x, "kid", "rk", "w1:p1", &footerLowVar)
	if x.reads != 1 || s(f.run(t, "rk").RuntimeEffort) != "low" {
		t.Fatalf("reads %d effort %s", x.reads, s(f.run(t, "rk").RuntimeEffort))
	}
}

var footerLowVar = footerLow

func p(v string) *string { return &v }

func TestAFooterWithoutAnEffortLeavesTheEffortUnknown(t *testing.T) {
	screen := "  ╭──────────╮\n  │ ❯        │\n  ╰── Grok 4.7 · always-approve ─╯\n"
	r, ok := ParseFooter(screen)
	if !ok || s(r.Model) != "grok-4.7" || r.Effort != nil {
		t.Fatalf("%v %s %s", ok, s(r.Model), s(r.Effort))
	}
	if _, ok := ParseFooter("  ╭──────────╮\n  │ ❯        │\n  ╰── Grok beta · always-approve ─╯\n"); ok {
		t.Fatal("框底沒有模型也沒有 effort 就不算讀到")
	}
}

type followFx struct {
	*Store
	fail    bool
	follows int
	runErr  bool
	active  string
	reads   int
}

func (x *followFx) FollowChild(ctx context.Context, bot string, model, effort *string) error {
	x.follows++
	if x.fail {
		return context.DeadlineExceeded
	}
	return x.Store.FollowChild(ctx, bot, model, effort)
}
func (x *followFx) Run(ctx context.Context, id string) (*db.Run, error) {
	if x.runErr {
		return nil, context.Canceled
	}
	return x.Store.Run(ctx, id)
}
func (x *followFx) LockBot(context.Context, string) (func(), error) { return func() {}, nil }
func (x *followFx) ActiveRunID(context.Context, string) (string, bool) {
	return x.active, x.active != ""
}
func (x *followFx) ReadVisible(context.Context, string, string, uint32) (string, bool) {
	x.reads++
	return footerLow, true
}

func TestAChildWhoseSettingsCannotFollowKeepsItsRuntimeForTheNextSweep(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	x := &followFx{Store: &f.st, fail: true}
	if CorrectRuntimeFromScreen(ctx, x, "rk", footerLow) {
		t.Fatal("設定跟不上就整筆不算")
	}
	if r := f.run(t, "rk"); r.RuntimeModel != nil || len(f.status) != 0 {
		t.Fatalf("runtime 不先寫，下一輪才會再試：%s %v", s(r.RuntimeModel), f.status)
	}
}

func TestAUserBotNeverTriesToFollowItsSettings(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	x := &followFx{Store: &f.st}
	CorrectRuntimeFromScreen(ctx, x, "ru", footerLow)
	if x.follows != 0 {
		t.Fatalf("一般 bot 不呼叫 FollowChild：%d", x.follows)
	}
}

func TestAHintThatCannotBeCheckedStillReadsThePane(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	x := &followFx{Store: &f.st, runErr: true, active: "rk"}
	SyncRuntime(ctx, x, "kid", "rk", "w1:p1", &footerLowVar)
	if x.reads != 1 {
		t.Fatalf("hint 判斷不了就照讀：%d", x.reads)
	}
}
