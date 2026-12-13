package claudelive

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestSweepObservesOnlyRunningClaudeRunsWithAPaneAndRetainsAllActive(t *testing.T) {
	w, b, ctx := newWorld(), NewBaselines(), context.Background()
	pane := "w1:p1"
	w.bot("c", "child", nil, nil)
	w.bot("x", "child", nil, nil)
	w.bot("m", "child", nil, nil)
	runs := []db.Run{
		{ID: "r1", BotID: "c", State: "running", PaneID: &pane},
		{ID: "r2", BotID: "x", State: "running", PaneID: &pane},
		{ID: "r3", BotID: "c", State: "starting", PaneID: &pane},
		{ID: "r4", BotID: "m", State: "running", PaneID: &pane},
	}
	for _, r := range runs {
		w.runs[r.ID] = &db.Run{ID: r.ID, BotID: r.BotID, PaneID: r.PaneID}
	}
	w.screens["c"], w.screens["x"], w.screens["m"] = screen, screen, screen
	b.StartFresh("gone")
	var read []string
	b.Sweep(ctx, w, SweepDeps{
		KindOf: func(_ context.Context, id string) (string, bool) {
			switch id {
			case "c":
				return "claude", true
			case "m":
				return "muse-claude", true
			}
			return "codex", true
		},
		Read: func(_ context.Context, run db.Run) (string, bool) {
			read = append(read, run.ID)
			return screen, true
		},
	}, runs)
	if len(read) != 2 || read[0] != "r1" || read[1] != "r4" {
		t.Fatalf("read = %v", read)
	}
	eq(t, w.runs["r1"].RuntimeModel, p("claude-sonnet-5-5"), "running claude 的 run 被觀察")
	eq(t, w.runs["r4"].RuntimeModel, p("claude-sonnet-5-5"), "running muse-claude 的 run 被觀察")
	eq(t, w.runs["r2"].RuntimeModel, nil, "codex 不觀察")
	if b.Has("gone") {
		t.Fatal("不在清單的 run 要清掉基準")
	}
}

type herdrFake struct {
	ports.HerdrPort
	text string
	err  error
}

func (h herdrFake) PaneRead(context.Context, ports.HostFence, ports.SessionID, string, ports.PaneReadSource, uint32) (ports.HerdrPaneRead, error) {
	if h.err != nil {
		return ports.HerdrPaneRead{}, h.err
	}
	return ports.HerdrPaneRead{Text: h.text}, nil
}

func TestFreshVisibleIsUnknownWhenThePaneIsMissingOrTheReadFails(t *testing.T) {
	ctx := context.Background()
	pane := "p"
	withPaneRun := db.Run{ID: "r", PaneID: &pane}
	withPane := func(ok bool) func(context.Context, db.Run) (Pane, bool) {
		return func(context.Context, db.Run) (Pane, bool) { return Pane{}, ok }
	}
	if txt, ok := (Store{Herdr: herdrFake{text: "x"}, PaneFor: withPane(true)}).FreshVisible(ctx, withPaneRun); !ok || txt != "x" {
		t.Fatal("讀得到就回畫面")
	}
	if _, ok := (Store{Herdr: herdrFake{err: errors.New("gone")}, PaneFor: withPane(true)}).FreshVisible(ctx, withPaneRun); ok {
		t.Fatal("讀失敗不算讀到")
	}
	if _, ok := (Store{Herdr: herdrFake{text: "x"}, PaneFor: withPane(false)}).FreshVisible(ctx, withPaneRun); ok {
		t.Fatal("找不到 pane 不算讀到")
	}
}

type readCall struct {
	fence         ports.HostFence
	session, pane string
	source        ports.PaneReadSource
	lines         uint32
}

type sessionHerdr struct {
	ports.HerdrPort
	calls []readCall
}

func (h *sessionHerdr) PaneRead(_ context.Context, fence ports.HostFence, session ports.SessionID, pane string, src ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	h.calls = append(h.calls, readCall{fence, session, pane, src, lines})
	return ports.HerdrPaneRead{Text: "screen of " + session}, nil
}

func TestTwoRunsOnTheSamePaneNameReadThroughTheirOwnSessions(t *testing.T) {
	ctx := context.Background()
	h := &sessionHerdr{}
	st := Store{Herdr: h, PaneFor: func(_ context.Context, r db.Run) (Pane, bool) {
		if r.HerdrSession == nil {
			return Pane{}, false
		}
		return Pane{Fence: fenceOf(r.ID), Session: *r.HerdrSession}, true
	}}
	pane, a, b := "w1:p1", "sA", "sB"
	for _, r := range []db.Run{{ID: "cur", PaneID: &pane, HerdrSession: &a}, {ID: "old", PaneID: &pane, HerdrSession: &b}} {
		if txt, ok := st.FreshVisible(ctx, r); !ok || txt != "screen of "+*r.HerdrSession {
			t.Fatalf("%s 讀自己的 session：%q", r.ID, txt)
		}
	}
	want := []readCall{{fenceOf("cur"), "sA", "w1:p1", ports.PaneReadVisible, 80}, {fenceOf("old"), "sB", "w1:p1", ports.PaneReadVisible, 80}}
	if len(h.calls) != 2 || h.calls[0] != want[0] || h.calls[1] != want[1] {
		t.Fatalf("依 run 的 fence、session、pane 讀 visible 80 行：%+v", h.calls)
	}
	if _, ok := st.FreshVisible(ctx, db.Run{ID: "nopane", HerdrSession: &a}); ok || len(h.calls) != 2 {
		t.Fatal("沒有 pane 的 run 不讀")
	}
}

func fenceOf(runID string) ports.HostFence {
	return ports.HostFence{HostID: "h-" + runID, Generation: 7, Ticket: 42}
}
