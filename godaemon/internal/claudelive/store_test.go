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
	runs := []db.Run{
		{ID: "r1", BotID: "c", State: "running", PaneID: &pane},
		{ID: "r2", BotID: "x", State: "running", PaneID: &pane},
		{ID: "r3", BotID: "c", State: "starting", PaneID: &pane},
	}
	for _, r := range runs {
		w.runs[r.ID] = &db.Run{ID: r.ID, BotID: r.BotID}
	}
	w.screens["c"], w.screens["x"] = screen, screen
	b.StartFresh("gone")
	var read []string
	b.Sweep(ctx, w, SweepDeps{
		KindOf: func(_ context.Context, id string) (string, bool) {
			if id == "c" {
				return "claude", true
			}
			return "codex", true
		},
		Read: func(_ context.Context, run db.Run) (string, bool) {
			read = append(read, run.ID)
			return screen, true
		},
	}, runs)
	if len(read) != 1 || read[0] != "r1" {
		t.Fatalf("read = %v", read)
	}
	eq(t, w.runs["r1"].RuntimeModel, p("claude-sonnet-5-5"), "running claude 的 run 被觀察")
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
	withPane := func(ok bool) func(context.Context, db.Run) (Pane, bool) {
		return func(context.Context, db.Run) (Pane, bool) { return Pane{PaneID: "p"}, ok }
	}
	if txt, ok := (Store{Herdr: herdrFake{text: "x"}, PaneFor: withPane(true)}).FreshVisible(ctx, db.Run{}); !ok || txt != "x" {
		t.Fatal("讀得到就回畫面")
	}
	if _, ok := (Store{Herdr: herdrFake{err: errors.New("gone")}, PaneFor: withPane(true)}).FreshVisible(ctx, db.Run{}); ok {
		t.Fatal("讀失敗不算讀到")
	}
	if _, ok := (Store{Herdr: herdrFake{text: "x"}, PaneFor: withPane(false)}).FreshVisible(ctx, db.Run{}); ok {
		t.Fatal("找不到 pane 不算讀到")
	}
}
