package agylive

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const samePaneSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model) VALUES ('kid','p','kid','agy','h1','t','child','gemini-3.8-flash-low');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model) VALUES ('oth','p','oth','agy','h2','t','user','gemini-3.8-flash-low');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, status_json) VALUES ('rk','kid','running','idle','w1:p1','sA','t','{"s":"rk"}');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, ended_at, runtime_model, status_json) VALUES ('old','kid','exited','idle','w1:p1','sB','t','t','old-model','{"s":"old"}');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, runtime_model, status_json) VALUES ('ro','oth','running','idle','w1:p9','sA','t','oth-model','{"s":"ro"}');`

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
	return ports.HerdrPaneRead{Text: h.screens[session+"/"+string(src)]}, nil
}

type observed struct {
	Store
	lock   *lockFake
	checks []bool
	writes []bool
}

func (o *observed) ActiveRunID(ctx context.Context, botID string) (string, bool) {
	o.checks = append(o.checks, o.lock.held)
	return o.Store.ActiveRunID(ctx, botID)
}
func (o *observed) WriteRuntimeModel(ctx context.Context, runID, model string) error {
	o.writes = append(o.writes, o.lock.held)
	return o.Store.WriteRuntimeModel(ctx, runID, model)
}
func (o *observed) FollowChildModel(ctx context.Context, botID, model string) error {
	o.writes = append(o.writes, o.lock.held)
	return o.Store.FollowChildModel(ctx, botID, model)
}

type samePaneFx struct {
	d      *observed
	herdr  *sessionHerdr
	live   *Live
	comp   *noCompaction
	status []string
}

func newSamePane(t *testing.T) *samePaneFx {
	t.Helper()
	store, _ := testdb.ShadowStore(t, samePaneSeed)
	f := &samePaneFx{comp: &noCompaction{}}
	lock := &lockFake{}
	f.herdr = &sessionHerdr{lock: lock, screens: map[string]string{
		"sA/recent":  "Antigravity CLI 1.4.0\nGemini 3.8 Flash (High)\n",
		"sB/recent":  "Antigravity CLI 1.4.0\nGemini 3.8 Flash (Low)\n",
		"sA/visible": screen("  ? for shortcuts      Gemini 3.8 Flash · high"),
		"sB/visible": screen("  ? for shortcuts      Gemini 3.8 Flash · low"),
	}}
	f.d = &observed{lock: lock, Store: Store{DB: store, Locks: lock, Herdr: f.herdr,
		PaneFor: func(_ context.Context, r db.Run) (Pane, bool) {
			if r.HerdrSession == nil {
				return Pane{}, false
			}
			return Pane{Fence: fenceOf(r.ID), Session: *r.HerdrSession}, true
		},
		Emit:     func(context.Context, string, map[string]any) {},
		EmitStat: func(_ context.Context, id string) { f.status = append(f.status, id) }}}
	f.live = &Live{Compactions: f.comp, Banners: NewBanners()}
	return f
}

func (f *samePaneFx) cols(t *testing.T, id string) string {
	t.Helper()
	r, err := f.d.Store.Run(context.Background(), id)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	return s(r.RuntimeModel) + " " + s(r.StatusJSON)
}

func (f *samePaneFx) neighboursUntouched(t *testing.T) {
	t.Helper()
	if got := f.cols(t, "old"); got != `old-model {"s":"old"}` {
		t.Fatalf("同 bot 的歷史 run 不動：%s", got)
	}
	if got := f.cols(t, "ro"); got != `oth-model {"s":"ro"}` {
		t.Fatalf("別顆 bot 的 run 不動：%s", got)
	}
}

func allTrue(v []bool) bool {
	for _, b := range v {
		if !b {
			return false
		}
	}
	return len(v) > 0
}

func TestTheBannerIsReadFromTheRunsOwnSessionAndRecordedUnderTheBotLock(t *testing.T) {
	f, ctx := newSamePane(t), context.Background()
	f.live.SyncRuntime(ctx, f.d, "kid", "rk", "w1:p1", "沒有框底\n")
	want := readCall{fenceOf("rk"), "sA", "w1:p1", ports.PaneReadRecent, 1000, false}
	if len(f.herdr.calls) != 1 || f.herdr.calls[0] != want {
		t.Fatalf("鎖外讀現役 run 自己 session 的 recent：%+v", f.herdr.calls)
	}
	if len(f.d.lock.keys) != 1 || f.d.lock.keys[0] != "kid" || !allTrue(f.d.checks) || !allTrue(f.d.writes) {
		t.Fatalf("鎖 bot ID，核對與寫入都在鎖內：%v %v %v", f.d.lock.keys, f.d.checks, f.d.writes)
	}
	if got := f.cols(t, "rk"); got != `gemini-3.8-flash-high {"s":"rk"}` {
		t.Fatalf("寫 sA 的橫幅：%s", got)
	}
	f.neighboursUntouched(t)
}

func TestTheVisibleReReadUsesTheRunsOwnSessionAndNotTheHint(t *testing.T) {
	f, ctx := newSamePane(t), context.Background()
	f.comp.next = `{"s":"compacted"}`
	f.live.SyncRuntime(ctx, f.d, "kid", "rk", "w1:p1", screen("  ? for shortcuts      Gemini 3.8 Flash · low"))
	want := readCall{fenceOf("rk"), "sA", "w1:p1", ports.PaneReadVisible, 60, true}
	if len(f.herdr.calls) != 1 || f.herdr.calls[0] != want {
		t.Fatalf("鎖內讀現役 run 自己 session 的 visible 60 行：%+v", f.herdr.calls)
	}
	if len(f.d.lock.keys) != 1 || f.d.lock.keys[0] != "kid" || !allTrue(f.d.checks) || !allTrue(f.d.writes) {
		t.Fatalf("鎖 bot ID，核對與寫入都在鎖內：%v %v %v", f.d.lock.keys, f.d.checks, f.d.writes)
	}
	if got := f.cols(t, "rk"); got != `gemini-3.8-flash-high {"s":"compacted"}` {
		t.Fatalf("用重讀的畫面、不用 hint：%s", got)
	}
	f.neighboursUntouched(t)
}

func TestARunWhosePaneDoesNotMatchIsNotRead(t *testing.T) {
	f, ctx := newSamePane(t), context.Background()
	for _, c := range []struct{ run, pane string }{{"rk", "w1:p9"}, {"nope", "w1:p1"}} {
		if _, ok := f.d.Read(ctx, c.run, c.pane, "visible", 60); ok {
			t.Fatalf("%s/%s 不讀", c.run, c.pane)
		}
	}
	if err := f.d.Store.DB.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET pane_id = NULL WHERE id = 'ro'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.d.Read(ctx, "ro", "", "visible", 60); ok {
		t.Fatal("沒有 pane 的 run 不讀")
	}
	if len(f.herdr.calls) != 0 {
		t.Fatalf("%+v", f.herdr.calls)
	}
}

func fenceOf(runID string) ports.HostFence {
	return ports.HostFence{HostID: "h-" + runID, Generation: 7, Ticket: 42}
}

func TestAHintForARunWhosePaneIsMissingOrDifferentChangesNothing(t *testing.T) {
	for name, c := range map[string]struct{ run, pane string }{"pane 不符": {"rk", "w1:p9"}, "pane 是 NULL": {"ro", "w1:p9"}} {
		t.Run(name, func(t *testing.T) {
			f, ctx := newSamePane(t), context.Background()
			if name == "pane 是 NULL" {
				if err := f.d.Store.DB.Write(ctx, func(q db.CoreConn) error {
					_, err := q.ExecContext(ctx, "UPDATE runs SET pane_id = NULL WHERE id = 'ro'")
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			f.comp.next = `{"s":"compacted"}`
			before := f.cols(t, c.run)
			f.live.SyncRuntime(ctx, f.d, "kid", c.run, c.pane, screen("  ? for shortcuts      Gemini 3.8 Flash · high"))
			if f.cols(t, c.run) != before || len(f.status) != 0 || len(f.herdr.calls) != 0 || f.comp.calls != 0 {
				t.Fatalf("不讀、不寫、不發事件：%s→%s status %v reads %v comp %d", before, f.cols(t, c.run), f.status, f.herdr.calls, f.comp.calls)
			}
		})
	}
	f, ctx := newSamePane(t), context.Background()
	f.comp.next = `{"s":"compacted"}`
	f.live.SyncRuntime(ctx, f.d, "kid", "rk", "w1:p1", "沒有框底\n")
	if got := f.cols(t, "rk"); !strings.HasSuffix(got, `{"s":"compacted"}`) || len(f.status) == 0 {
		t.Fatalf("pane 對的照常壓縮：%s %v", got, f.status)
	}
}
