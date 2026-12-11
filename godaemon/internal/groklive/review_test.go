package groklive

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const twoSessionSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('kid','p','kid','grok','h1','t','child','grok-4.6','high');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort) VALUES ('usr','p','usr','grok','h2','t','user','grok-4.6','high');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rk','kid','running','idle','w1:p1','sA','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, runtime_model, runtime_effort) VALUES ('ru','usr','running','idle','w1:p1','sB','t','grok-4.6','high');`

func footer(title string) string {
	return "  ╭────────────────────────────────────────────────╮\n" +
		"  │ ❯                                              │\n" +
		"  ╰────────────── " + title + " · always-approve ─╯\n"
}

type lockFake struct {
	ports.BotLock
	keys []string
	held bool
}

type guardFake struct{ l *lockFake }

func (g guardFake) BotID() ports.BotID { return "" }
func (g guardFake) Held() bool         { return g.l.held }
func (g guardFake) Unlock()            { g.l.held = false }

func (l *lockFake) LockBot(_ context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	l.keys = append(l.keys, string(bot))
	l.held = true
	return guardFake{l}, nil
}

type readCall struct {
	fence         ports.HostFence
	session, pane string
	source        ports.PaneReadSource
	lines         uint32
	locked        bool
}

type sessionHerdr struct {
	ports.HerdrPort
	lock    *lockFake
	screens map[string]string
	calls   []readCall
}

func (h *sessionHerdr) PaneRead(_ context.Context, fence ports.HostFence, session ports.SessionID, pane string, src ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	h.calls = append(h.calls, readCall{fence, session, pane, src, lines, h.lock.held})
	return ports.HerdrPaneRead{Text: h.screens[session]}, nil
}

type sessFx struct {
	st     Store
	lock   *lockFake
	herdr  *sessionHerdr
	status []string
}

func newSessFx(t *testing.T) *sessFx {
	t.Helper()
	store, _ := testdb.ShadowStore(t, twoSessionSeed)
	f := &sessFx{lock: &lockFake{}}
	f.herdr = &sessionHerdr{lock: f.lock, screens: map[string]string{"sA": footer("Grok 4.7 (low)"), "sB": footer("Grok 4.8 (high)")}}
	f.st = Store{DB: store, Locks: f.lock, Herdr: f.herdr,
		PaneFor: func(_ context.Context, r db.Run) (Pane, bool) {
			return Pane{Fence: fenceOf(r.ID), Session: *r.HerdrSession}, r.HerdrSession != nil
		},
		Emit:     func(context.Context, string, map[string]any) {},
		EmitStat: func(_ context.Context, id string) { f.status = append(f.status, id) }}
	return f
}

func (f *sessFx) runtime(t *testing.T, id string) string {
	t.Helper()
	r, err := f.st.Run(context.Background(), id)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	return s(r.RuntimeModel) + "/" + s(r.RuntimeEffort)
}

func TestTwoRunsOnTheSamePaneIDReadThroughTheirOwnSessions(t *testing.T) {
	f, ctx := newSessFx(t), context.Background()
	SyncRuntime(ctx, f.st, "usr", "ru", "w1:p1", nil)
	want := readCall{fenceOf("ru"), "sB", "w1:p1", ports.PaneReadVisible, 60, true}
	if len(f.herdr.calls) != 1 || f.herdr.calls[0] != want {
		t.Fatalf("鎖內依 run 的 session 讀 visible 60 行：%+v", f.herdr.calls)
	}
	if strings.Join(f.lock.keys, ",") != "usr" || strings.Join(f.status, ",") != "usr" {
		t.Fatalf("鎖與 bot_status 都用 bot ID：%v %v", f.lock.keys, f.status)
	}
	if got := f.runtime(t, "ru"); got != "grok-4.8/high" {
		t.Fatalf("用自己 session 的框底：%s", got)
	}
	if got := f.runtime(t, "rk"); got != "<nil>/<nil>" {
		t.Fatalf("另一筆 run 不動：%s", got)
	}
	SyncRuntime(ctx, f.st, "kid", "rk", "w1:p1", nil)
	if len(f.herdr.calls) != 2 || f.herdr.calls[1].session != "sA" || f.runtime(t, "rk") != "grok-4.7/low" || f.runtime(t, "ru") != "grok-4.8/high" {
		t.Fatalf("同 paneID 的另一個 session：%+v %s %s", f.herdr.calls, f.runtime(t, "rk"), f.runtime(t, "ru"))
	}
}

func TestReadVisibleOfAnUnknownRunOrAnotherPaneReadsNothing(t *testing.T) {
	f, ctx := newSessFx(t), context.Background()
	for _, c := range []struct{ run, pane string }{{"nope", "w1:p1"}, {"ru", "w1:p2"}} {
		if _, ok := f.st.ReadVisible(ctx, c.run, c.pane, 60); ok {
			t.Fatalf("%s/%s 不讀", c.run, c.pane)
		}
	}
	if err := f.st.DB.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET pane_id = NULL WHERE id = 'ru'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.st.ReadVisible(ctx, "ru", "", 60); ok || len(f.herdr.calls) != 0 {
		t.Fatalf("沒有 pane 的 run 不讀：%+v", f.herdr.calls)
	}
}

func TestAPartialRuntimeWriteKeepsTheOtherColumnAndOtherRuns(t *testing.T) {
	f, ctx := newSessFx(t), context.Background()
	if err := f.st.WriteRuntime(ctx, "ru", nil, p("low")); err != nil {
		t.Fatal(err)
	}
	if got := f.runtime(t, "ru"); got != "grok-4.6/low" {
		t.Fatalf("只寫 effort，model 留著：%s", got)
	}
	if err := f.st.WriteRuntime(ctx, "ru", p("grok-4.9"), nil); err != nil {
		t.Fatal(err)
	}
	if got := f.runtime(t, "ru"); got != "grok-4.9/low" {
		t.Fatalf("只寫 model，effort 留著：%s", got)
	}
	if got := f.runtime(t, "rk"); got != "<nil>/<nil>" {
		t.Fatalf("只改這一筆 run：%s", got)
	}
}

type faultyDeps struct {
	Store
	botErr, writeErr bool
	reads            int
}

func (x *faultyDeps) Bot(ctx context.Context, id string) (*db.Bot, error) {
	if x.botErr {
		return nil, errors.New("db")
	}
	return x.Store.Bot(ctx, id)
}
func (x *faultyDeps) WriteRuntime(ctx context.Context, id string, m, e *string) error {
	if x.writeErr {
		return errors.New("db")
	}
	return x.Store.WriteRuntime(ctx, id, m, e)
}
func (x *faultyDeps) ReadVisible(ctx context.Context, runID, paneID string, lines uint32) (string, bool) {
	x.reads++
	return x.Store.ReadVisible(ctx, runID, paneID, lines)
}

func TestAHintWhoseBotCannotBeReadStillReadsThePane(t *testing.T) {
	f, ctx := newSessFx(t), context.Background()
	x := &faultyDeps{Store: f.st, botErr: true}
	hint := footer("Grok 4.6 (high)")
	SyncRuntime(ctx, x, "usr", "ru", "w1:p1", &hint)
	if x.reads != 1 {
		t.Fatalf("hint 查不到 bot 就照讀：%d", x.reads)
	}
}

func TestAHintThatOnlyMovesTheEffortStillReads(t *testing.T) {
	f, ctx := newSessFx(t), context.Background()
	x := &faultyDeps{Store: f.st}
	hint := footer("Grok 4.6 (low)")
	SyncRuntime(ctx, x, "usr", "ru", "w1:p1", &hint)
	if x.reads != 1 {
		t.Fatalf("只有 effort 變也要重讀：%d", x.reads)
	}
}

func TestARuntimeThatCannotBeWrittenReportsNothing(t *testing.T) {
	f, ctx := newSessFx(t), context.Background()
	x := &faultyDeps{Store: f.st, writeErr: true}
	if CorrectRuntimeFromScreen(ctx, x, "ru", footer("Grok 4.8 (high)")) || len(f.status) != 0 {
		t.Fatalf("寫不進去不算成功、不推 bot_status：%v", f.status)
	}
}

func TestFollowChildWithNothingToFollowDoesNotTouchTheDB(t *testing.T) {
	f := newSessFx(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.st.FollowChild(ctx, "kid", nil, nil); err != nil {
		t.Fatalf("兩個都 nil 在碰 DB 前就回：%v", err)
	}
}

func fenceOf(runID string) ports.HostFence {
	return ports.HostFence{HostID: "h-" + runID, Generation: 7, Ticket: 42}
}

func TestTheReReadScreenNotTheHintIsWritten(t *testing.T) {
	f, ctx := newSessFx(t), context.Background()
	hint := footer("Grok 4.9 (high)")
	SyncRuntime(ctx, f.st, "kid", "rk", "w1:p1", &hint)
	if len(f.herdr.calls) != 1 || f.runtime(t, "rk") != "grok-4.7/low" {
		t.Fatalf("寫重讀的 4.7/low，不寫 hint 的 4.9/high：%s %+v", f.runtime(t, "rk"), f.herdr.calls)
	}
}

func TestARejectedReReadNeverFallsBackToTheHint(t *testing.T) {
	f, ctx := newSessFx(t), context.Background()
	hint := footer("Grok 4.9 (high)")
	SyncRuntime(ctx, f.st, "kid", "rk", "w1:p9", &hint)
	b, err := f.st.Bot(ctx, "kid")
	if err != nil || b == nil {
		t.Fatal(err)
	}
	if len(f.herdr.calls) != 0 || f.runtime(t, "rk") != "<nil>/<nil>" || s(b.Model) != "grok-4.6" || s(b.Effort) != "high" || len(f.status) != 0 {
		t.Fatalf("pane 不符就不寫：run %s bot %s/%s status %v", f.runtime(t, "rk"), s(b.Model), s(b.Effort), f.status)
	}
}
