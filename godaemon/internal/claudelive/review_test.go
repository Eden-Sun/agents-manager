package claudelive

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const scopeSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('kid','p','kid','claude','h1','t','child','opus','max');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('kid2','p','kid2','claude','h2','t','child','opus','max');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, runtime_model, runtime_effort) VALUES ('rk','kid','running','idle','w1:p1','sA','t','opus','max');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, ended_at, runtime_model, runtime_effort) VALUES ('rk-old','kid','exited','idle','w1:p1','sB','t','t','old-m','old-e');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, runtime_model, runtime_effort) VALUES ('r2','kid2','running','idle','w1:p2','sA','t','opus','max');`

type scopeFx struct {
	st      Store
	locks   *appstate.BotLocks
	changed []string
	status  []string
}

func newScopeFx(t *testing.T) *scopeFx {
	t.Helper()
	store, _ := testdb.ShadowStore(t, scopeSeed)
	f := &scopeFx{locks: appstate.NewBotLocks()}
	f.st = Store{DB: store, Locks: f.locks,
		Emit: func(_ context.Context, kind string, p map[string]any) {
			if kind == "bot_changed" {
				f.changed = append(f.changed, p["bot_id"].(string))
			}
		},
		EmitStat: func(_ context.Context, id string) { f.status = append(f.status, id) }}
	return f
}

func (f *scopeFx) runCols(t *testing.T, id string) string {
	t.Helper()
	r, err := f.st.Run(context.Background(), id)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	return str(r.RuntimeModel) + "/" + str(r.RuntimeEffort)
}

func (f *scopeFx) botCols(t *testing.T, id string) string {
	t.Helper()
	b, err := f.st.Bot(context.Background(), id)
	if err != nil || b == nil {
		t.Fatal(err)
	}
	return str(b.Model) + "/" + str(b.Effort)
}

func str(v *string) string {
	if v == nil {
		return "<nil>"
	}
	return *v
}

func TestWriteRuntimeChangesOnlyTheNamedRunAndOnlyTheGivenColumn(t *testing.T) {
	f, ctx := newScopeFx(t), context.Background()
	if err := f.st.WriteRuntime(ctx, "rk", nil, ptr("low")); err != nil {
		t.Fatal(err)
	}
	if got := f.runCols(t, "rk"); got != "opus/low" {
		t.Fatalf("只改 effort：%s", got)
	}
	if err := f.st.WriteRuntime(ctx, "rk", ptr("sonnet"), nil); err != nil {
		t.Fatal(err)
	}
	if got := f.runCols(t, "rk"); got != "sonnet/low" {
		t.Fatalf("只改 model：%s", got)
	}
	if f.runCols(t, "rk-old") != "old-m/old-e" || f.runCols(t, "r2") != "opus/max" {
		t.Fatalf("同 bot 其他 run 與別顆 bot 的 run 不動：%s %s", f.runCols(t, "rk-old"), f.runCols(t, "r2"))
	}
}

func TestWriteBotChangesOnlyTheNamedBotAndOnlyTheGivenColumn(t *testing.T) {
	f, ctx := newScopeFx(t), context.Background()
	if err := f.st.WriteBot(ctx, "kid", nil, ptr("low")); err != nil {
		t.Fatal(err)
	}
	if got := f.botCols(t, "kid"); got != "opus/low" {
		t.Fatalf("只改 effort：%s", got)
	}
	if err := f.st.WriteBot(ctx, "kid", ptr("sonnet"), nil); err != nil {
		t.Fatal(err)
	}
	if got := f.botCols(t, "kid"); got != "sonnet/low" {
		t.Fatalf("只改 model：%s", got)
	}
	if got := f.botCols(t, "kid2"); got != "opus/max" {
		t.Fatalf("別顆 bot 不動：%s", got)
	}
}

type guarded struct {
	Store
	locks   *appstate.BotLocks
	blocked map[string]bool
}

func (g *guarded) probe(step, botID string) {
	if lk, ok := g.locks.TryLockBot(ports.BotID(botID)); ok {
		lk.Unlock()
		g.blocked[step] = false
		return
	}
	g.blocked[step] = true
}

func (g *guarded) FreshVisible(_ context.Context, run db.Run) (string, bool) {
	g.probe("read", run.BotID)
	return screen, true
}
func (g *guarded) WriteRuntime(ctx context.Context, runID string, m, e *string) error {
	g.probe("runtime", "kid")
	return g.Store.WriteRuntime(ctx, runID, m, e)
}
func (g *guarded) WriteBot(ctx context.Context, botID string, m, e *string) error {
	g.probe("bot", botID)
	return g.Store.WriteBot(ctx, botID, m, e)
}

func TestObserveHoldsTheBotLockSoAnotherWriterIsBlockedThroughReadAndWrites(t *testing.T) {
	f, ctx := newScopeFx(t), context.Background()
	g := &guarded{Store: f.st, locks: f.locks, blocked: map[string]bool{}}
	run := db.Run{ID: "rk", BotID: "kid", State: "running", PaneID: ptr("w1:p1")}
	NewBaselines().Observe(ctx, g, run, screen)
	for _, step := range []string{"read", "runtime", "bot"} {
		if blocked, seen := g.blocked[step]; !seen || !blocked {
			t.Fatalf("%s 時同一顆 bot 的另一個寫入者要被擋住：%v", step, g.blocked)
		}
	}
	if lk, ok := f.locks.TryLockBot("kid"); !ok {
		t.Fatal("Observe 結束後要放鎖")
	} else {
		lk.Unlock()
	}
	if len(f.changed) != 1 || f.changed[0] != "kid" || len(f.status) != 1 || f.status[0] != "kid" {
		t.Fatalf("bot_changed 與 bot_status 都送 bot ID：%v %v", f.changed, f.status)
	}
	if f.runCols(t, "rk-old") != "old-m/old-e" || f.runCols(t, "r2") != "opus/max" || f.botCols(t, "kid2") != "opus/max" {
		t.Fatal("旁列不動")
	}
}

type vanishing struct {
	Store
	noBot, noRun bool
	writes       int
}

func (v *vanishing) FreshVisible(context.Context, db.Run) (string, bool) { return screen, true }
func (v *vanishing) Bot(ctx context.Context, id string) (*db.Bot, error) {
	if v.noBot {
		return nil, nil
	}
	return v.Store.Bot(ctx, id)
}
func (v *vanishing) Run(ctx context.Context, id string) (*db.Run, error) {
	if v.noRun {
		return nil, nil
	}
	return v.Store.Run(ctx, id)
}
func (v *vanishing) WriteRuntime(context.Context, string, *string, *string) error {
	v.writes++
	return nil
}

func TestABotOrRunThatVanishedBeforeTheReReadIsLeftAlone(t *testing.T) {
	for name, v := range map[string]*vanishing{"bot": {noBot: true}, "run": {noRun: true}} {
		f, ctx := newScopeFx(t), context.Background()
		v.Store = f.st
		NewBaselines().Observe(ctx, v, db.Run{ID: "rk", BotID: "kid", PaneID: ptr("w1:p1")}, screen)
		if v.writes != 0 || len(f.status) != 0 {
			t.Fatalf("%s 消失就不寫：%d %v", name, v.writes, f.status)
		}
	}
}

func TestSweepSkipsRunsWithoutAPaneOrAKnownKindAndKeepsActiveBaselines(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	pane := "w1:p1"
	w.bot("c", "child", nil, nil)
	runs := []db.Run{
		{ID: "nopane", BotID: "c", State: "running"},
		{ID: "unknown", BotID: "u", State: "running", PaneID: &pane},
		{ID: "base", BotID: "c", State: "starting", PaneID: &pane},
	}
	b.m["base"] = Switch{Model: ptr("x")}
	var read []string
	b.Sweep(ctx, w, SweepDeps{
		KindOf: func(_ context.Context, id string) (string, bool) { return "claude", id == "c" },
		Read: func(_ context.Context, r db.Run) (string, bool) {
			read = append(read, r.ID)
			return "", false
		},
	}, runs)
	if len(read) != 0 {
		t.Fatalf("沒有 pane、kind 查不到的不讀：%v", read)
	}
	if !b.Has("base") {
		t.Fatal("還在的 run 保留基準")
	}
}

func ptr(s string) *string { return &s }

func TestClearChildEffortClearsOnlyTheNamedChild(t *testing.T) {
	f, ctx := newScopeFx(t), context.Background()
	if err := f.st.ClearChildEffort(ctx, "kid"); err != nil {
		t.Fatal(err)
	}
	if f.botCols(t, "kid") != "opus/<nil>" || f.botCols(t, "kid2") != "opus/max" {
		t.Fatalf("只清這顆：%s %s", f.botCols(t, "kid"), f.botCols(t, "kid2"))
	}
}

func TestAStaleSnapshotWhosePaneChangedOrRunVanishedIsNeitherReadNorWritten(t *testing.T) {
	for name, change := range map[string]string{
		"pane 換掉": "UPDATE runs SET pane_id = 'w1:p2' WHERE id = 'rk'",
		"pane 清空": "UPDATE runs SET pane_id = NULL WHERE id = 'rk'",
		"run 已刪除": "DELETE FROM runs WHERE id = 'rk'",
	} {
		t.Run(name, func(t *testing.T) {
			f, ctx := newScopeFx(t), context.Background()
			h := &screenHerdr{&sessionHerdr{}}
			f.st.Herdr = h
			f.st.PaneFor = func(_ context.Context, r db.Run) (Pane, bool) {
				return Pane{Fence: fenceOf(r.ID), Session: *r.HerdrSession}, r.HerdrSession != nil
			}
			snap, err := f.st.Run(ctx, "rk")
			if err != nil || snap == nil {
				t.Fatal(err)
			}
			if err := f.st.DB.Write(ctx, func(q db.CoreConn) error {
				_, err := q.ExecContext(ctx, change)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			NewBaselines().Observe(ctx, f.st, *snap, screen)
			if len(h.calls) != 0 || len(f.changed) != 0 || len(f.status) != 0 || f.botCols(t, "kid") != "opus/max" {
				t.Fatalf("不讀不寫：reads %+v changed %v status %v bot %s", h.calls, f.changed, f.status, f.botCols(t, "kid"))
			}
			if name != "run 已刪除" && f.runCols(t, "rk") != "opus/max" {
				t.Fatalf("run 不動：%s", f.runCols(t, "rk"))
			}
		})
	}
}

type screenHerdr struct{ *sessionHerdr }

func (h *screenHerdr) PaneRead(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string, src ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	_, _ = h.sessionHerdr.PaneRead(ctx, fence, session, pane, src, lines)
	return ports.HerdrPaneRead{Text: screen}, nil
}

func TestAMatchingSnapshotReadsTheCurrentRunAndWrites(t *testing.T) {
	f, ctx := newScopeFx(t), context.Background()
	h := &screenHerdr{&sessionHerdr{}}
	f.st.Herdr = h
	f.st.PaneFor = func(_ context.Context, r db.Run) (Pane, bool) {
		return Pane{Fence: fenceOf(r.ID), Session: *r.HerdrSession}, r.HerdrSession != nil
	}
	snap, _ := f.st.Run(ctx, "rk")
	snap.HerdrSession = ptr("stale")
	NewBaselines().Observe(ctx, f.st, *snap, screen)
	if len(h.calls) != 1 || h.calls[0].session != "sA" || f.runCols(t, "rk") == "opus/max" {
		t.Fatalf("讀現存 run 的 session 並寫入：%+v %s", h.calls, f.runCols(t, "rk"))
	}
}
