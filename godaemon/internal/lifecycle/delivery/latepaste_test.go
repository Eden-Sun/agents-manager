package delivery

import (
	"strings"
	"testing"
)

const lateText = "any updates"

func TestAPasteThatShowsUpOnTheThirdRereadIsNotPastedAgain(t *testing.T) {
	lp := wide("claude")
	lp.swallowText = true
	reads := 0
	lp.afterRead = func(lp *livePane, _ int) {
		if lp.count("pane.send_text") == 0 {
			return
		}
		if reads++; reads == 3 {
			lp.composer = []string{lateText}
		}
	}
	r := newRig(t, lp)
	eq(t, r.deliver(t, lateText), Delivered{Kind: Submitted}, "the late paste is submitted as it is")
	eq(t, lp.count("pane.send_text"), 1, "a paste that is merely late is never pasted again")
	eq(t, strings.Count(lp.render(), lateText), 1, "the bot received the text once")
}

func TestAPasteThatNeverShowsUpIsPastedExactlyOnceMore(t *testing.T) {
	lp := wide("claude")
	lp.swallowText = true
	r := newRig(t, lp)
	eq(t, r.deliver(t, lateText), unproven("nothing_typed"), "nothing ever reached the box")
	eq(t, lp.count("pane.send_text"), 2, "one repaste after the full wait")
	eq(t, readsBetweenPasteAndEnter(lp) >= 1+LatePasteRounds, true, "the box was reread for the whole wait before the repaste")
	eq(t, strings.Contains(strings.Join(lp.keys, ","), "enter"), false, "no Enter")
}

func doubledAfterRepaste(lp *livePane) {
	lp.swallowText = true
	lp.afterTyped = func(lp *livePane) {
		if lp.count("pane.send_text") == 2 && lp.swallowText {
			lp.swallowText = false
			lp.composer = []string{lateText + lateText}
		}
	}
}

func TestAFirstPasteLandingOnTopOfTheRepasteIsClearedAndTypedOnce(t *testing.T) {
	lp := wide("claude")
	doubledAfterRepaste(lp)
	r := newRig(t, lp)
	eq(t, r.deliver(t, lateText), Delivered{Kind: Submitted}, "cleared, typed once and submitted")
	eq(t, lp.count("pane.send_text"), 3, "the doubled text is replaced by one paste")
	eq(t, strings.Count(strings.Join(lp.keys, ","), "ctrl+c"), 1, "cleared the way a lost head is cleared")
	eq(t, strings.Contains(lp.render(), lateText+lateText), false, "doubled text never reaches the bot")
	eq(t, strings.Count(lp.render(), lateText), 1, "the bot received the text once")

	r, _ = agyRig(t)
	doubledAfterRepaste(r.lp)
	ty := r.typeText(t, lateText, typed(ProofEchoRow))
	eq(t, ty.Ready, true, "agy: cleared with ctrl+u and typed once")
	eq(t, strings.Join(r.lp.composer, "\n"), lateText, "agy: the box holds the text once")
	eq(t, r.lp.count("pane.send_text"), 3, "agy: one paste after the clear")
	eq(t, strings.Count(strings.Join(r.lp.keys, ","), "ctrl+u") > 0, true, "agy: cleared with ctrl+u")
}

func TestADoubledPasteThatWillNotClearIsUnprovenAndNeverSubmitted(t *testing.T) {
	lp := wide("claude")
	doubledAfterRepaste(lp)
	lp.onKey = func(_ *livePane, k string) bool { return k == "ctrl+c" }
	r := newRig(t, lp)
	eq(t, r.deliver(t, lateText), unproven("paste_doubled_uncleared"), "claude: the clear did not take")
	eq(t, lp.count("pane.send_text"), 2, "nothing more is typed onto doubled text")
	eq(t, strings.Contains(strings.Join(lp.keys, ","), "enter"), false, "no Enter")

	r, _ = agyRig(t)
	doubledAfterRepaste(r.lp)
	r.lp.onKey = func(*livePane, string) bool { return true }
	eq(t, r.typeText(t, lateText, typed(ProofEchoRow)).Done, unproven("paste_doubled_uncleared"), "agy: the clear did not take")
	eq(t, strings.Contains(strings.Join(r.lp.keys, ","), "enter"), false, "agy: no Enter")

	r, st := agyRig(t)
	st.inserting = true
	doubledAfterRepaste(r.lp)
	eq(t, r.typeText(t, lateText, typed(ProofEchoRow)).Done, unproven("paste_doubled_uncleared"), "agy insert mode is never cleared")
	eq(t, len(r.lp.keys), 0, "no key while inserting")
}

func TestPasteDoubledNeedsExactlyTwoCopiesInOurOwnBox(t *testing.T) {
	box := func(rows ...string) string {
		lp := wide("claude")
		lp.composer = rows
		return lp.render()
	}
	for name, c := range map[string]struct {
		screen string
		want   bool
	}{
		"twice":          {box(lateText + lateText), true},
		"twice wrapped":  {box(lateText+"any", "updates"), true},
		"once":           {box(lateText), false},
		"three times":    {box(lateText + lateText + lateText), false},
		"twice and more": {box(lateText + lateText + " please"), false},
		"empty":          {box(), false},
		"two folds":      {box("[Pasted text #1 +9 lines][Pasted text #2 +9 lines]"), true},
		"one fold":       {box("[Pasted text #1 +9 lines]"), false},
	} {
		eq(t, PasteDoubled("claude", c.screen, lateText, 30), c.want, name)
	}
	eq(t, PasteDoubled("codex", box(lateText+lateText), lateText, 30), false, "kinds without a known clear are left alone")
	eq(t, PasteDoubled("claude", box("x"), " \n", 30), false, "blank text is never doubled")
}
