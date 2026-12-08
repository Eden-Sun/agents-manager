package judge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const autoModeScreen = "Auto mode\n\n  Auto mode lets the agent handle permission prompts on its own.\n  ❯ 1. keep bypass permissions\n    2. turn it off\n"

const idleScreen = "⏺ 做完了。\n────────\n❯\n────────\n  x | agents-manager | Opus 5 | 5h:96%\n"

func stuckRig(t *testing.T, p float64) (*Service, *scriptedLLM, *fakeDeps, Stuck) {
	t.Helper()
	llm := &scriptedLLM{reply: noulReply("blocked_by_dialog", p)}
	svc, store, _ := newRig(t, llm)
	seedProject(t, store, "P1", "agents-manager")
	seedBot(t, store, "bot-stuck-01", "P1", "stuck", "claude", "", "")
	seedRun(t, store, "run-01", "bot-stuck-01", "running", "idle", "pane-01", "")
	seedQueuedTurn(t, store, "turn-01", "bot-stuck-01")
	deps := &fakeDeps{keyReady: true, pane: autoModeScreen, paneOK: true}
	cands, err := StuckCandidates(context.Background(), store, time.Now(), StuckAfterSecs)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 {
		t.Fatalf("candidates = %d, want 1", len(cands))
	}
	return svc, llm, deps, cands[0]
}

func TestAQueuedPromptBehindAnUnknownDialogRaisesOneInboxEventAndPressesNothing(t *testing.T) {
	svc, llm, deps, c := stuckRig(t, 0.93)
	cfg := cfgFor(true, "P1")
	ctx := context.Background()
	if c.TurnID != "turn-01" || c.WaitedSecs < 1 {
		t.Fatalf("candidate = %+v", c)
	}
	p, err := svc.InspectStuck(ctx, cfg, deps, c)
	if err != nil || p == nil || *p != 0.93 {
		t.Fatalf("inspect = %v, %v; want 0.93", p, err)
	}
	if llm.count() != 1 {
		t.Fatalf("jev calls = %d, want 1", llm.count())
	}
	state := llm.bodies[0]["state"].(map[string]any)
	if !strings.Contains(state["screen"].(string), "keep bypass permissions") {
		t.Fatalf("screen not sent: %v", state["screen"])
	}
	if strings.Contains(string(mustJSON(t, llm.bodies[0])), "bot-stuck-01") {
		t.Fatal("request carries a bot identity")
	}
	if kinds := inboxKinds(t, svc.store); len(kinds) != 1 || kinds[0] != "judge_stuck_screen" {
		t.Fatalf("inbox = %v", kinds)
	}
	pl := inboxPayloads(t, svc.store, "judge_stuck_screen")[0]
	if pl["suggested_by"] != "jev" || pl["source_label"] != "Jev 建議" || pl["suggestion_only"] != true || pl["probability_pct"] != float64(93) {
		t.Fatalf("source marks = %v", pl)
	}
	action, _ := pl["action"].(string)
	if !strings.HasPrefix(action, "🤖 Jev 建議") || !strings.Contains(action, "93%") || !strings.Contains(action, "只是建議，不會自動動作") {
		t.Fatalf("action = %q", action)
	}
	if len(deps.events) != 1 || deps.events[0] != "supervisor_changed" {
		t.Fatalf("events = %v", deps.events)
	}
	if p, err := svc.InspectStuck(ctx, cfg, deps, c); err != nil || p != nil {
		t.Fatalf("second inspect = %v, %v; want nil", p, err)
	}
	if llm.count() != 1 || len(inboxKinds(t, svc.store)) != 1 {
		t.Fatal("same screen asked or notified twice")
	}
	if n := countWhere2(t, svc, "SELECT COUNT(*) FROM judge_shadow WHERE regex_verdict='stuck_queued' AND jev_is_live_ui=0.93"); n != 1 {
		t.Fatalf("stuck_queued rows = %d, want 1", n)
	}
}

func TestAStuckPromptReadsThePaneThroughItsRunAndNeverSendsKeys(t *testing.T) {
	svc, llm, deps, c := stuckRig(t, 0.93)
	if _, err := svc.InspectStuck(context.Background(), cfgFor(true, "P1"), deps, c); err != nil {
		t.Fatal(err)
	}
	if len(deps.reads) != 1 || deps.reads[0].ID != "run-01" {
		t.Fatalf("pane read through run = %+v", deps.reads)
	}
	if llm.count() != 1 || len(inboxKinds(t, svc.store)) != 1 {
		t.Fatal("remote-routed prompt not asked and notified once")
	}
}

func TestLowProbabilityIdleComposerAndDisabledAreAllQuiet(t *testing.T) {
	svc, llm, deps, c := stuckRig(t, 0.2)
	cfg := cfgFor(true, "P1")
	ctx := context.Background()
	if p, err := svc.InspectStuck(ctx, cfg, deps, c); err != nil || p == nil || *p != 0.2 {
		t.Fatalf("low inspect = %v, %v", p, err)
	}
	if kinds := inboxKinds(t, svc.store); len(kinds) != 0 {
		t.Fatalf("low probability notified: %v", kinds)
	}
	deps.pane = idleScreen
	if p, err := svc.InspectStuck(ctx, cfg, deps, c); err != nil || p != nil {
		t.Fatalf("idle composer inspect = %v, %v; want nil", p, err)
	}
	if llm.count() != 1 {
		t.Fatalf("idle composer asked: calls = %d", llm.count())
	}
}

func TestADisabledJudgeSendsNothingAndSaysWhy(t *testing.T) {
	svc, llm, deps, c := stuckRig(t, 0.99)
	_, err := svc.InspectStuck(context.Background(), cfgFor(false, "P1"), deps, c)
	var skip *SkipError
	if !errors.As(err, &skip) || skip.Skip != SkipDisabled {
		t.Fatalf("err = %v, want SkipDisabled", err)
	}
	if llm.count() != 0 || len(inboxKinds(t, svc.store)) != 0 {
		t.Fatal("disabled judge asked or notified")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func countWhere2(t *testing.T, svc *Service, stmt string) int64 {
	t.Helper()
	n, err := countWhere(context.Background(), svc.store, stmt)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
