package judge

import (
	"context"
	"math"
	"strings"
	"testing"
)

func TestThresholdIsFailOpenAndOnlySuppressesConfidentLowScores(t *testing.T) {
	for _, p := range []float64{0, 0.12, 0.34} {
		if ShouldNotifyProb(p) {
			t.Fatalf("ShouldNotifyProb(%v) = true, want suppressed", p)
		}
	}
	for _, p := range []float64{0.35, 0.5, 0.95, math.NaN()} {
		if !ShouldNotifyProb(p) {
			t.Fatalf("ShouldNotifyProb(%v) = false, want notified", p)
		}
	}
}

func TestRequestCarriesPromptAndReplyForTheShouldNotifyQuestion(t *testing.T) {
	b := PushWorthRequestBody("jev-1", "修一下首頁", "已分配任務給 cc0-op-1")
	state := b["state"].(map[string]any)
	if b["model"] != "jev-1" || state["user_prompt"] != "修一下首頁" || state["reply"] != "已分配任務給 cc0-op-1" {
		t.Fatalf("body = %v", b)
	}
	q := b["questions"].(map[string]any)[pushQuestion].(map[string]any)
	if q["type"] != "noul" {
		t.Fatalf("question = %v", q)
	}
}

func TestPreviewLineStripsControlsAndClipsLongLines(t *testing.T) {
	long := "\n  " + strings.Repeat("字", 150) + "\nsecond"
	p := previewLine(long)
	if n := len([]rune(p)); n != pushMatchedLineChars+1 || !strings.HasSuffix(p, "…") {
		t.Fatalf("preview runes = %d, %q", n, p)
	}
	if got := previewLine("a\x07b\n"); got != "ab" {
		t.Fatalf("preview = %q, want control stripped", got)
	}
}

func TestPushWorthIsSilentWhenJudgeIsOffAndFailsOpenOnError(t *testing.T) {
	llm := &scriptedLLM{reply: noulReply("should_notify", 0.1)}
	svc, store, _ := newRig(t, llm)
	seedProject(t, store, "P1", "agents-manager")
	seedBot(t, store, "bot-pw", "P1", "pw", "claude", "", "")
	smp := PushWorthSample{BotID: "bot-pw", ProjectID: "P1", Kind: "claude", TurnID: "turn-pw", UserPrompt: "做", Reply: "已分配任務"}
	got, err := svc.EvaluatePushWorth(context.Background(), cfgFor(false, "P1"), smp)
	if err != nil || got != nil || llm.count() != 0 {
		t.Fatalf("disabled: got %v, %v, calls %d", got, err, llm.count())
	}
	got, err = svc.EvaluatePushWorth(context.Background(), cfgFor(true, "P1"), smp)
	if err != nil || got == nil || *got != 0.1 || ShouldNotifyProb(*got) {
		t.Fatalf("enabled: got %v, %v; want 0.1 suppressed", got, err)
	}
}
