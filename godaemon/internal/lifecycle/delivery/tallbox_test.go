package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func tallClaudeText() string {
	var b strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&b, "逐字稿第 %d 行：與會者討論專案進度與下週分工，記錄原文不作摘要。\n", i)
	}
	return b.String()
}

func tallClaudeScreen(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var b strings.Builder
	for _, l := range lines[len(lines)-40:] {
		b.WriteString("  " + l + "\n")
	}
	b.WriteString(liveRule + "\n")
	b.WriteString("  user. | web | OP5 61% | 5h:53% | 7d:95%\n")
	return b.String()
}

func enterPresses(lp *livePane) int {
	n := 0
	for _, k := range lp.keys {
		if k == "enter" {
			n++
		}
	}
	return n
}

func TestATallClaudeBoxWhoseTopIsOffScreenGetsExactlyOneRetryPress(t *testing.T) {
	ctx := context.Background()
	text := tallClaudeText()
	r := newRig(t, wide("claude"))
	r.lp.overlay = tallClaudeScreen(text)
	eq(t, r.s.boxStateTyped("claude", r.lp.overlay, text), composer.BoxUnready, "plain reader cannot see the marker")
	eq(t, r.s.submittedBoxState("claude", r.lp.overlay, text), composer.BoxNonEmpty, "tail reads as our text")
	d, err := r.s.ConfirmSubmitted(ctx, r.lp, r.run, r.bot, text, typed(ProofUnverified))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, enterPresses(r.lp), 1, "exactly one retry press")
	eq(t, d, unproven("still_in_box"), "the screen never changes, so it is reported as still in the box")
}

func TestAnEmptyClaudeBoxAfterSubmitIsNotRetriedAndStaysUnverified(t *testing.T) {
	ctx := context.Background()
	text := tallClaudeText()
	r := newRig(t, wide("claude"))
	d, err := r.s.ConfirmSubmitted(ctx, r.lp, r.run, r.bot, text, typed(ProofUnverified))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, d, Delivered{Kind: Unverified}, "empty box with no lossless proof")
	eq(t, enterPresses(r.lp), 0, "no press on an empty box")
}
