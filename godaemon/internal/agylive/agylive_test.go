package agylive

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const rule = "───────────────────────────────────────────────────────────────"

func screen(footer string) string {
	return "● Ran 12 commands\n⣯  Running command...\n" + rule + "\n>\n" + rule + "\n" + footer + "\n\n"
}

func footer(t *testing.T, s string) string {
	t.Helper()
	v, ok := ParseFooter(s)
	if !ok {
		return ""
	}
	return v
}

func banner(s string) string {
	v, _ := ParseBanner(s)
	return v
}

func TestReadsTheModelAndEffortOffTheFooter(t *testing.T) {
	if got := footer(t, screen("  Press up to edit queued messages                                              Gemini 3.8 Flash · high")); got != "gemini-3.8-flash-high" {
		t.Fatal(got)
	}
	if got := footer(t, screen("  ? for shortcuts      Gemini 3.8 Flash · low")); got != "gemini-3.8-flash-low" {
		t.Fatal(got)
	}
}

func TestConversationTextAndTheBannerAreNotTheFooter(t *testing.T) {
	for _, s := range []string{
		"    ▀▀▀▀▀▀▀▀      Gemini 3.8 Flash (High)\n" + rule + "\n> 你好\n",
		"我們用 Gemini 3.8 Flash · low 試過\n" + rule + "\n>\n" + rule + "\n  esc to cancel\n",
		"沒有框 Gemini 3.8 Flash · high\n",
	} {
		if got := footer(t, s); got != "" {
			t.Fatalf("%q => %s", s, got)
		}
	}
}

func TestAnOrchestratorFooterNamesThePlannerNotTheModelSoItIsUnread(t *testing.T) {
	if got := footer(t, screen("  auto · Orchestrator · Gemini 4 Neon · xhigh")); got != "" {
		t.Fatal("框底的 Gemini 4 Neon 是規劃者，不是 orchestrator 本身：", got)
	}
}

func TestAMenuCoveringTheFooterIsUnread(t *testing.T) {
	menu := rule + "\n  Gemini 3.8 Flash · low\n"
	for i := 0; i < 3; i++ {
		menu += "  " + string(rune('0'+i)) + ". option\n"
	}
	if got := footer(t, menu); got != "" {
		t.Fatal("選單蓋住框底就是讀不到：", got)
	}
}

func TestModelsAgyDoesNotTakeAreIgnored(t *testing.T) {
	for _, f := range []string{"  Gemini 3.1 Pro · high", "  Gemini 3.8 Flash · 高"} {
		if got := footer(t, screen(f)); got != "" {
			t.Fatalf("%q => %s", f, got)
		}
	}
}

func TestABannerWrappedByANarrowPaneStillReads(t *testing.T) {
	for in, want := range map[string]string{
		"% agy --da\nngerously-\n\n      ▄▀▀▄\n  Antigrav\nity CLI 1.\n4.0\n me@\nexample.com\n(Google AI\n Pro)\n  Gemini 3\n.8 Flash (\nHigh)\n─────────\n> 你負責第\n": "gemini-3.8-flash-high",
		"      ▄▀▀▄        Antigravity CLI 1.3.5\n     ▀▀▀▀▀▀       me@example.com (Google AI Pro)\n    ▀▀▀▀▀▀▀▀      Gemini 3.8 Flash (Low)\n":                       "gemini-3.8-flash-low",
		"Antigravity CLI 1.4.0\nx@y (Google AI Pro)\nGemini 3.8\nFlash (High)\n": "gemini-3.8-flash-high",
		"Antigravity\nCLI 1.4.0\nGemini 3.8 Flash (High\n)\n":                    "gemini-3.8-flash-high",
	} {
		if got := banner(in); got != want {
			t.Fatalf("%q => %q want %q", in, got, want)
		}
	}
}

func TestTheLastBannerWinsAndTextWithoutOneIsUnread(t *testing.T) {
	if got := banner("Antigravity CLI 1.3.5\nGemini 3.8 Flash (Low)\n...\nAntigravity CLI 1.4.0\nGemini 3.8 Flash (High)\n"); got != "gemini-3.8-flash-high" {
		t.Fatal("重啟後的新橫幅才是現況：", got)
	}
	for _, s := range []string{
		"我們用 Gemini 3.8 Flash (High) 試過\n",
		"關於 Antigravity CLI 的說明：Gemini 3.8 Flash (High)\n",
		"Antigravity CLI 1.4.0\nGemini 3.1 Pro (High)\n",
	} {
		if got := banner(s); got != "" {
			t.Fatalf("%q => %s", s, got)
		}
	}
}

func TestTheBannerIsLookedForABoundedNumberOfSweeps(t *testing.T) {
	b := NewBanners()
	for i := 0; i < BannerTries; i++ {
		if !b.Try("r") {
			t.Fatal(i)
		}
	}
	if b.Try("r") {
		t.Fatal("找不到就不再每輪多讀一次捲動紀錄")
	}
	b.RetainRuns(nil)
	if !b.Try("r") {
		t.Fatal("run 結束後紀錄清掉")
	}
}

func TestAnUnsetRuntimeIsFilledOnlyForAChild(t *testing.T) {
	m, mid := "gemini-3.8-flash-high", "gemini-3.8-flash-medium"
	if v, ok := moved(m, true, nil); !ok || v != m {
		t.Fatal("child 未知也補")
	}
	if _, ok := moved(m, false, nil); ok {
		t.Fatal("一般 bot 未知不補")
	}
	if v, ok := moved(m, false, &mid); !ok || v != m {
		t.Fatal("一般 bot 已知且不同要改")
	}
	if _, ok := moved(m, true, &m); ok {
		t.Fatal("一樣不改")
	}
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model) VALUES ('kid','p','kid','agy','h1','t','child','gemini-3.8-flash-low');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model) VALUES ('usr','p','usr','agy','h2','t','user','gemini-3.8-flash-low');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rk','kid','running','idle','w1:p1','test','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('ru','usr','running','idle','w1:p2','test','t');`

type noCompaction struct {
	calls int
	next  string
}

func (c *noCompaction) Update(string, *string, string, uint64) (string, bool) {
	c.calls++
	return c.next, c.next != ""
}

func (c *noCompaction) Unapply(string) {}

type fx struct {
	st      Store
	live    *Live
	comp    *noCompaction
	changed []string
	status  []string
	active  string
	reads   []string
	texts   map[string]string
}

func newFx(t *testing.T) *fx {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	f := &fx{comp: &noCompaction{}, texts: map[string]string{}}
	f.live = &Live{Compactions: f.comp, Banners: NewBanners()}
	f.st = Store{DB: store,
		Emit: func(_ context.Context, _ string, p map[string]any) {
			f.changed = append(f.changed, p["bot_id"].(string))
		},
		EmitStat: func(_ context.Context, id string) { f.status = append(f.status, id) }}
	return f
}

type syncDeps struct {
	Store
	f *fx
}

func (x syncDeps) LockBot(context.Context, string) (func(), error) { return func() {}, nil }
func (x syncDeps) ActiveRunID(context.Context, string) (string, bool) {
	return x.f.active, x.f.active != ""
}
func (x syncDeps) Read(_ context.Context, _, _ string, source string, lines uint32) (string, bool) {
	x.f.reads = append(x.f.reads, source)
	if (source == "recent") != (lines == BannerLines) {
		panic("recent 讀 1000 行、visible 讀 60 行")
	}
	t, ok := x.f.texts[source]
	return t, ok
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

func s(v *string) string {
	if v == nil {
		return "<nil>"
	}
	return *v
}

func TestAChildFollowsTheFooterAndAUserBotWithUnknownRuntimeDoesNot(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	high := screen("  ? for shortcuts      Gemini 3.8 Flash · high")
	if !f.live.CorrectRuntimeFromScreen(ctx, f.st, "rk", high) {
		t.Fatal("child 未知也補")
	}
	if s(f.run(t, "rk").RuntimeModel) != "gemini-3.8-flash-high" || s(f.bot(t, "kid").Model) != "gemini-3.8-flash-high" {
		t.Fatal("child 的 runtime 與設定都跟著")
	}
	if len(f.changed) != 1 || len(f.status) != 1 {
		t.Fatalf("changed %v status %v", f.changed, f.status)
	}
	if f.live.CorrectRuntimeFromScreen(ctx, f.st, "ru", high) {
		t.Fatal("一般 bot 未知的 runtime 不補")
	}
	if f.run(t, "ru").RuntimeModel != nil || s(f.bot(t, "usr").Model) != "gemini-3.8-flash-low" {
		t.Fatal("一般 bot 都不動")
	}
	if f.comp.calls != 2 {
		t.Fatalf("每次校正都先看壓縮行：%d", f.comp.calls)
	}
}

func TestSyncRuntimeFallsBackToTheBannerOnlyForAChildWithNoRuntime(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	d := syncDeps{f.st, f}
	f.active = "rk"
	f.texts["recent"] = "Antigravity CLI 1.4.0\nGemini 3.8 Flash (High)\n"
	f.live.SyncRuntime(ctx, d, "kid", "rk", "w1:p1", "沒有框底\n")
	if s(f.run(t, "rk").RuntimeModel) != "gemini-3.8-flash-high" {
		t.Fatal("child 框底讀不到改看橫幅")
	}
	f.live.SyncRuntime(ctx, d, "usr", "ru", "w1:p2", "沒有框底\n")
	if len(f.reads) != 1 {
		t.Fatalf("一般 bot 不看橫幅：%v", f.reads)
	}
}

func TestSyncRuntimeReReadsUnderTheLockOnlyWhenTheHintMoves(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	d := syncDeps{f.st, f}
	low := screen("  ? for shortcuts      Gemini 3.8 Flash · low")
	high := screen("  ? for shortcuts      Gemini 3.8 Flash · high")
	if err := f.st.WriteRuntimeModel(ctx, "rk", "gemini-3.8-flash-low"); err != nil {
		t.Fatal(err)
	}
	f.active = "rk"
	f.live.SyncRuntime(ctx, d, "kid", "rk", "w1:p1", low)
	if len(f.reads) != 0 {
		t.Fatal("跟 runtime 一樣就不讀")
	}
	f.active = "other"
	f.live.SyncRuntime(ctx, d, "kid", "rk", "w1:p1", high)
	if len(f.reads) != 0 {
		t.Fatal("不是現役 run 就不讀")
	}
	f.active = "rk"
	f.texts["visible"] = high
	f.live.SyncRuntime(ctx, d, "kid", "rk", "w1:p1", high)
	if strings.Join(f.reads, ",") != "visible" || s(f.run(t, "rk").RuntimeModel) != "gemini-3.8-flash-high" {
		t.Fatalf("reads %v model %s", f.reads, s(f.run(t, "rk").RuntimeModel))
	}
}

func TestSyncRuntimeYieldsToTheStatuslineOnceItKnowsTheModel(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	d := syncDeps{f.st, f}
	if err := f.st.WriteStatusJSON(ctx, "rk", `{"_agm_statusline":true,"model":{"id":"gemini-3.8-flash-low"}}`); err != nil {
		t.Fatal(err)
	}
	if err := f.st.WriteRuntimeModel(ctx, "rk", "gemini-3.8-flash-low"); err != nil {
		t.Fatal(err)
	}
	f.active = "rk"
	f.texts["visible"] = screen("  ? for shortcuts      Gemini 3.8 Flash · high")
	f.live.SyncRuntime(ctx, d, "kid", "rk", "w1:p1", f.texts["visible"])
	if len(f.reads) != 0 || s(f.run(t, "rk").RuntimeModel) != "gemini-3.8-flash-low" {
		t.Fatalf("有 statusLine 就不爬畫面：%v %s", f.reads, s(f.run(t, "rk").RuntimeModel))
	}
}

func TestABannerTooFarFromItsVersionOrWithAnOddEffortIsUnread(t *testing.T) {
	far := "Antigravity CLI 1.4.0\n" + strings.Repeat("x", 320) + "\nGemini 3.8 Flash (High)\n"
	if got := banner(far); got != "" {
		t.Fatal("版本號後 300 字內才找 Gemini：", got)
	}
	if got := banner("Antigravity CLI 1.4.0\nGemini 3.8 Flash (Hi-gh)\n"); got != "" {
		t.Fatal("effort 只收英數：", got)
	}
}

type failingFollow struct {
	syncDeps
	follows int
}

func (x *failingFollow) FollowChildModel(context.Context, string, string) error {
	x.follows++
	return context.DeadlineExceeded
}

func TestAChildWhoseSettingsCannotFollowKeepsItsRuntimeForTheNextSweep(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	x := &failingFollow{syncDeps: syncDeps{f.st, f}}
	if Record(ctx, x, "rk", "gemini-3.8-flash-high") || x.follows != 1 {
		t.Fatal("設定跟不上就整筆不算")
	}
	if f.run(t, "rk").RuntimeModel != nil || len(f.status) != 0 {
		t.Fatal("runtime 不先寫，下一輪才會再試")
	}
}

func TestTheBannerIsOnlyReadForAChildWhoseRuntimeIsUnknown(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	d := syncDeps{f.st, f}
	if err := f.st.WriteRuntimeModel(ctx, "rk", "gemini-3.8-flash-low"); err != nil {
		t.Fatal(err)
	}
	f.active = "rk"
	f.texts["recent"] = "Antigravity CLI 1.4.0\nGemini 3.8 Flash (High)\n"
	f.live.SyncRuntime(ctx, d, "kid", "rk", "w1:p1", "沒有框底\n")
	if len(f.reads) != 0 {
		t.Fatalf("runtime 已知就不翻橫幅：%v", f.reads)
	}
}

func TestABannerReadForARunThatIsNoLongerActiveIsNotRecorded(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	d := syncDeps{f.st, f}
	f.active = "newer"
	f.texts["recent"] = "Antigravity CLI 1.4.0\nGemini 3.8 Flash (High)\n"
	f.live.SyncRuntime(ctx, d, "kid", "rk", "w1:p1", "沒有框底\n")
	if len(f.reads) != 1 || f.run(t, "rk").RuntimeModel != nil {
		t.Fatalf("讀完發現已經不是現役 run 就不寫：%v %s", f.reads, s(f.run(t, "rk").RuntimeModel))
	}
}

type failingStatus struct {
	Store
}

func (failingStatus) WriteStatusJSON(context.Context, string, string) error {
	return context.DeadlineExceeded
}

func TestACompactionLineIsRecordedOnlyForAgyBotsAndOnlyWhenItIsWritten(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	f.comp.next = `{"compactions":1}`
	if f.live.CorrectRuntimeFromScreen(ctx, failingStatus{f.st}, "rk", "沒有框底\n") {
		t.Fatal("寫不進去不算校正")
	}
	if len(f.status) != 0 || f.run(t, "rk").StatusJSON != nil {
		t.Fatalf("寫不進去就不推：%v", f.status)
	}
	if !f.live.CorrectRuntimeFromScreen(ctx, f.st, "rk", "沒有框底\n") || s(f.run(t, "rk").StatusJSON) != `{"compactions":1}` || len(f.status) != 1 {
		t.Fatalf("寫進去才推：%v", f.status)
	}
	f.st.exec(ctx, "UPDATE bots SET kind='claude' WHERE id='usr'")
	calls := f.comp.calls
	if f.live.CorrectRuntimeFromScreen(ctx, f.st, "ru", "沒有框底\n") || f.comp.calls != calls {
		t.Fatal("不是 agy 的 bot 不看壓縮行")
	}
}

func TestStoreFollowChildModelWritesOnlyChildrenAndEmitsOnlyOnChange(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	for _, c := range []struct{ bot, model string }{{"kid", "gemini-3.8-flash-high"}, {"kid", "gemini-3.8-flash-high"}, {"usr", "gemini-3.8-flash-high"}} {
		if err := f.st.FollowChildModel(ctx, c.bot, c.model); err != nil {
			t.Fatal(err)
		}
	}
	if s(f.bot(t, "kid").Model) != "gemini-3.8-flash-high" || s(f.bot(t, "usr").Model) != "gemini-3.8-flash-low" {
		t.Fatal("只改 child")
	}
	if len(f.changed) != 1 {
		t.Fatalf("真的改到才推 bot_changed：%v", f.changed)
	}
}

type herdrFake struct {
	ports.HerdrPort
	source ports.PaneReadSource
	err    error
}

func (h *herdrFake) PaneRead(_ context.Context, _ ports.HostFence, _ ports.SessionID, _ string, src ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	h.source = src
	if h.err != nil {
		return ports.HerdrPaneRead{}, h.err
	}
	return ports.HerdrPaneRead{Text: "x"}, nil
}

func TestStoreReadPassesTheSourceAndAFailedReadIsUnknown(t *testing.T) {
	ctx := context.Background()
	h := &herdrFake{}
	st := newFx(t).st
	st.Herdr, st.PaneFor = h, func(context.Context, db.Run) (Pane, bool) { return Pane{}, true }
	if txt, ok := st.Read(ctx, "rk", "w1:p1", "recent", BannerLines); !ok || txt != "x" || h.source != ports.PaneReadSource("recent") {
		t.Fatalf("%q %v %q", txt, ok, h.source)
	}
	h.err = errors.New("gone")
	if _, ok := st.Read(ctx, "rk", "w1:p1", "visible", 60); ok {
		t.Fatal("讀失敗不算讀到")
	}
	st.PaneFor = func(context.Context, db.Run) (Pane, bool) { return Pane{}, false }
	h.err = nil
	if _, ok := st.Read(ctx, "rk", "w1:p1", "visible", 60); ok {
		t.Fatal("找不到 pane 不算讀到")
	}
}
