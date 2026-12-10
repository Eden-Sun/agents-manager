package codexquestion

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/blockedreason"
)

const collapsed = "• Working (39s • esc to interrupt)\n• Queued follow-up inputs\n  ? 1 question · 7s\n    shift+← to answer\n› Ask Codex to do anything\n"

type world struct {
	kind, host string
	screen     string
	readable   bool
	live       string
	rollout    string
	current    RunCheck
	emits      int
	blocked    *blockedreason.Tracker
}

func (w *world) observer() Observer {
	w.blocked = blockedreason.New(blockedreason.Deps{}, blockedreason.Sources{})
	return Observer{D: Deps{
		Bot:      func(context.Context, string) (string, string, bool) { return w.kind, w.host, w.kind != "" },
		ReadPane: func(context.Context, db.Run, string, uint32) (string, bool) { return w.screen, w.readable },
		LiveSession: func(context.Context, db.Run, string) (string, bool) {
			return w.live, w.live != ""
		},
		RolloutTail:   func(context.Context, string, string) (string, bool) { return w.rollout, w.rollout != "" },
		CurrentRun:    func(context.Context, string) (RunCheck, bool) { return w.current, true },
		SetReason:     w.blockedSet,
		EmitBotStatus: func(context.Context, string) { w.emits++ },
	}}
}

func (w *world) blockedSet(runID string, text *string) bool {
	return w.blocked.SetCodexAsync(runID, text)
}

func blockedRun() db.Run {
	pane := "pane-async-q"
	return db.Run{ID: "r", BotID: "b", State: "running", AgentStatus: "blocked", PaneID: &pane, StartedAt: "t"}
}

func newWorld() *world {
	r := blockedRun()
	return &world{kind: "codex", host: LocalHost, screen: collapsed, readable: true, current: RunCheck{AgentStatus: "blocked", State: r.State, PaneID: r.PaneID, StartedAt: r.StartedAt}}
}

func TestTheCollapsedPromptWithoutARolloutStillSaysThereIsAQuestion(t *testing.T) {
	w := newWorld()
	o := w.observer()
	ctx := context.Background()
	o.Observe(ctx, blockedRun())
	r, ok := w.blocked.Of("r")
	if !ok || r.Code != "codex_async_question" || !strings.Contains(r.Text, "1 題非同步提問") {
		t.Fatalf("reason = %+v %v", r, ok)
	}
	w.screen = "› Ask Codex to do anything\n"
	o.Observe(ctx, blockedRun())
	if w.blocked.JSON("r") != nil || w.emits != 2 {
		t.Fatalf("畫面上沒了就清掉：%v %d", w.blocked.JSON("r"), w.emits)
	}
}

func TestOnlyBlockedCodexRunsAreObserved(t *testing.T) {
	w := newWorld()
	o := w.observer()
	ctx := context.Background()
	working := blockedRun()
	working.AgentStatus = "working"
	o.Observe(ctx, working)
	if w.blocked.JSON("r") != nil {
		t.Fatal("不是 blocked 的 run 不動")
	}
	w.kind = "claude"
	o.Observe(ctx, blockedRun())
	if w.blocked.JSON("r") != nil {
		t.Fatal("不是 codex 的 bot 不動")
	}
}

func TestTheReasonNamesTheQuestion(t *testing.T) {
	q := func(title string) codexasync.Question { return codexasync.Question{CallID: "c", Title: title} }
	two := codexasync.Screen{Count: 2}
	if got := ReasonText(Snapshot{Screen: codexasync.Screen{Count: 1}, Questions: []codexasync.Question{q("你說的\n選單是哪個？")}}); got != "codex 提問等你回答：你說的 選單是哪個？" {
		t.Fatal(got)
	}
	if got := ReasonText(Snapshot{Screen: two, Questions: []codexasync.Question{q("第一題？"), q("第二題？")}}); got != "codex 提問等你回答（共 2 題）：第一題？" {
		t.Fatal(got)
	}
	if got := ReasonText(Snapshot{Screen: two, Questions: []codexasync.Question{q(strings.Repeat("長", 120))}}); !strings.HasSuffix(got, "…") {
		t.Fatal(got)
	}
}

func TestTheRolloutNamesTheQuestionAndAStaleRunIsLeftAlone(t *testing.T) {
	w := newWorld()
	w.live = "sess"
	w.rollout = `{"type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"c1","arguments":"{\"questions\":[{\"title\":\"Which color?\"}]}"}}`
	o := w.observer()
	ctx := context.Background()
	o.Observe(ctx, blockedRun())
	if r, _ := w.blocked.Of("r"); r.Text != "codex 提問等你回答：Which color?" {
		t.Fatalf("%+v", r)
	}
	w.live = ""
	w.blocked.Forget("r")
	o.Observe(ctx, blockedRun())
	if r, _ := w.blocked.Of("r"); !strings.Contains(r.Text, "1 題非同步提問") {
		t.Fatalf("沒有 live session 時畫面上看不到原文就降級成題數：%+v", r)
	}
	w.blocked.Forget("r")
	w.current.State = "stopping"
	o.Observe(ctx, blockedRun())
	if w.blocked.JSON("r") != nil {
		t.Fatal("run 已經變了就不寫")
	}
	w.current.State = "running"
	w.readable = false
	o.Observe(ctx, blockedRun())
	if w.blocked.JSON("r") != nil {
		t.Fatal("讀不到畫面什麼都不動")
	}
	w.readable = true
	w.host = "m4p"
	o.Observe(ctx, blockedRun())
	if w.blocked.JSON("r") != nil {
		t.Fatal("遠端尚未移植，不該寫")
	}
}

func TestTextsMatchTheRustSource(t *testing.T) {
	src := mustRead(t, "../../../../daemon/src/runners/codex_async_question.rs")
	for _, s := range []string{"codex 有 {n} 題非同步提問等你回答（終端按 shift+← 展開）", "codex 提問等你回答：{title}", "codex 提問等你回答（共 {n} 題）：{title}", `pane_read(pane, "visible", 200)`, "title.chars().count() > 80"} {
		if !strings.Contains(src, s) {
			t.Errorf("codex_async_question.rs 找不到 %q", s)
		}
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
