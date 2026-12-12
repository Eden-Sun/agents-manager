package delivery

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type closableHistoryMark struct{ closes int }

func (m *closableHistoryMark) Close() error { m.closes++; return nil }

type closingHistory struct {
	mark *closableHistoryMark
	seen []string
}

func (h *closingHistory) Mark(context.Context, db.Bot, db.Run) (any, bool) { return h.mark, true }
func (h *closingHistory) Landed(_ context.Context, mark any, text string) bool {
	if mark != h.mark || h.mark.closes != 0 {
		return false
	}
	h.seen = append(h.seen, text)
	return true
}

func TestConfirmingThroughCodexHistoryClosesItsMarkExactlyOnce(t *testing.T) {
	rig := newRig(t, wide("codex"))
	rig.lp.hideEcho = true
	hist := &closingHistory{mark: &closableHistoryMark{}}
	rig.s.History = hist
	ready := typed(ProofEchoRow)
	ready.mark = hist.mark
	got, err := rig.s.ConfirmSubmitted(t.Context(), rig.lp, rig.run, rig.bot, "a prompt", ready)
	if err != nil || got.Kind != Submitted || len(hist.seen) != 1 || hist.seen[0] != "a prompt" || hist.mark.closes != 1 {
		t.Fatalf("confirmation = %+v (%v), history calls = %v, closes = %d", got, err, hist.seen, hist.mark.closes)
	}
}
