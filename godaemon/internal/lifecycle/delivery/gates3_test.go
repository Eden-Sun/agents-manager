package delivery

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
)

const codexFoot = "  GPT-6.2-Sol default · /tmp/am-codex-popup\n"

func TestCodexCompletionMenusAreToldApartRowByRow(t *testing.T) {
	draft := codexCompletionDraftScreen
	for _, c := range []struct {
		screen string
		want   bool
		why    string
	}{
		{"no matches\n\n  enter insert\n\n" + draft, false, "insert hint without esc close"},
		{"› Ping  [App] Ping the server\n↓\n  enter insert · esc close\n\n" + draft, true, "an app"},
		{"› Pets  [Plugin] Pets\n↓\n  enter insert · esc close\n\n" + draft, true, "a plugin"},
		{"› plain row\n↓\n  enter insert · esc close\n\n" + draft, false, "insert hint over nothing it offers"},
		{"  path\n\n  enter/tab insert · esc close · ↑/↓ select\n\n" + draft, true, "mention picker with select"},
		{"  Mentions\n  path\n\n  enter/tab insert · esc close\n\n" + draft, true, "mention picker header"},
		{"  path\n\n  enter/tab insert · esc close\n\n" + draft, false, "mention hint over nothing"},
		{"› /model  choose what model\n• some output\n› /mo\n" + codexFoot, false, "output between the option and the prompt"},
		{"› /model\n› /mo\n" + codexFoot, false, "an option without a description"},
		{"› /fast  2x speed\n› /mo\n" + codexFoot, false, "an option that does not match the prefix"},
	} {
		eq(t, CodexCompletionOpen(c.screen), c.want, c.why)
	}
}

func TestPrepareNeedsItsCollaboratorsAndAFreshPane(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		set  func(r *liveRig)
		want Delivered
	}{
		{func(r *liveRig) { r.s.DeadPanes = nil }, *notAttempted("host_unreadable")},
		{func(r *liveRig) { r.s.DeadPanes = fakeStale(true) }, Delivered{Kind: NotAttempted, Reason: "pane_reused"}},
		{func(r *liveRig) { r.s.Marker = nil }, *notAttempted("pane_typed_unwritable")},
	} {
		r := newRig(t, wide("claude"))
		plan := r.plan(t, "hello there")
		reads := r.lp.reads
		c.set(r)
		_, refusal := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, "hello there", plan)
		eq(t, refusal != nil && *refusal == c.want, true, c.want.Reason)
		eq(t, r.lp.reads, reads, "refused before reading")
	}
}

func TestTheHistoryMarkIsKeptOnlyWhenTaken(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("codex"))
	h := &countHistory{}
	r.s.History = h
	ready, refusal := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, "hello there", r.plan(t, "hello there"))
	if refusal != nil {
		t.Fatalf("%+v", *refusal)
	}
	eq(t, ready.mark, any("m"), "mark kept")
	eq(t, h.marks, 1, "marked once")

	r = newRig(t, wide("codex"))
	r.s.History = h
	h.landed = 0
	d, err := r.s.TypePrepared(ctx, r.lp, r.run, r.bot, "hello there", typed(ProofUnverified))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, d.Kind, Unverified, "unverified")
	eq(t, h.landed, 0, "no mark: history is never asked")
}

func TestHistoryThatLandsAtTheLastReadOverAnEmptyBoxIsSubmitted(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	r.lp.hideEcho = true
	h := &countHistory{at: SubmitChecks + 1}
	r.s.History = h
	ready := typed(ProofEchoRow)
	ready.mark = "m"
	d, err := r.s.TypePrepared(ctx, r.lp, r.run, r.bot, "hello there", ready)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, d, Delivered{Kind: Submitted}, "the last read shows an empty box and history has it")
}

func TestLateProofIsLeftOnlyWhenTheTextIsNotStillInTheBox(t *testing.T) {
	r := newRig(t, wide("claude"))
	r.lp.hideEcho = true
	eq(t, r.deliver(t, "hello there"), unproven("not_proven_submitted"), "empty box, no echo")
	eq(t, len(r.late.noted), 1, "late proof left behind")

	r = newRig(t, wide("claude"))
	r.lp.swallowEnter = true
	r.s.Late = nil
	eq(t, r.deliver(t, "hello there"), unproven("still_in_box"), "no late watcher and the text is still there")

	r = newRig(t, wide("claude"))
	r.lp.hideEcho = true
	r.s.Late = nil
	eq(t, r.deliver(t, "hello there"), unproven("not_proven_submitted"), "no late watcher")
}

func TestSubmitLandedStopsWhenItsWaitIsCutShort(t *testing.T) {
	r := newRig(t, wide("claude"))
	r.s.Clock = faultClock{&autoClock{}, r.lp}
	r.lp.failAt = 1
	got, _ := r.s.SubmitLanded(context.Background(), r.lp, r.run, r.bot, "hello there", typed(ProofEchoRow))
	eq(t, got, LandedUnknown, "unknown")
	eq(t, r.lp.reads, 0, "no read after the cut wait")
}

func TestShowsReadsTheSentProofFromTheLog(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	r.withTranscript(t)
	text := "第一行\n第二行"
	ready, refusal := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, text, r.plan(t, text))
	if refusal != nil {
		t.Fatalf("%+v", *refusal)
	}
	sent, ok := SentProofOf(ready, text)
	eq(t, ok, true, "transcript proof")
	eq(t, r.s.Shows(ctx, sent), false, "not yet")
	r.lp.composer = []string{"第一行", "第二行"}
	r.lp.submit()
	eq(t, r.s.Shows(ctx, sent), true, "now in the log")
	r.s.Files = unreadableLog{r.s.Files}
	eq(t, r.s.Shows(ctx, sent), false, "unreadable is not shown")
	_, ok = SentProofOf(typed(ProofEchoRow), text)
	eq(t, ok, false, "screen echo cannot be shown later")
}

func TestOnlyCodexDeliveriesAreCountedAsCodexEvidence(t *testing.T) {
	before := codexrollout.CurrentCounts()
	r := newRig(t, wide("grok"))
	_ = r.deliver(t, "第一行\n第二行")
	eq(t, codexrollout.CurrentCounts(), before, "grok is not counted")

	r = newRig(t, wide("codex"))
	d, err := r.s.TypePrepared(context.Background(), r.lp, r.run, r.bot, "hello there", typed(ProofUnverified))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, d.Kind, Unverified, "unverified")
	after := codexrollout.CurrentCounts()
	eq(t, after.ScreenFallback, before.ScreenFallback+1, "codex screen evidence counted")
	eq(t, after.RolloutFallback, before.RolloutFallback, "not the rollout")
}

func TestAgyClearingStopsWhenTheBoxIsNoLongerShown(t *testing.T) {
	text := fixture(t, "agy-mid.sent.txt")
	r, _ := agyRig(t)
	r.lp.dropHeadOver = 100
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "ctrl+u" {
			lp.overlay = "Thinking about it\nstill thinking\nalmost there\n"
			return true
		}
		return false
	}
	eq(t, r.typeText(t, text, typed(ProofEchoRow)).Done, unproven("paste_truncated_uncleared"), "the box went away")
	eq(t, strings.Count(strings.Join(r.lp.keys, ","), "ctrl+u"), 1, "one ctrl+u")
}

func readsBetweenPasteAndEnter(lp *livePane) int {
	n, typing := 0, false
	for _, c := range lp.calls {
		switch c {
		case "pane.send_text":
			typing = true
		case "pane.send_keys":
			return n
		case "pane.read":
			if typing {
				n++
			}
		}
	}
	return n
}

func TestTheUnverifiedWaitStopsAsSoonAsTheTextShows(t *testing.T) {
	lp := wide("grok")
	lp.swallowText = true
	lp.afterRead = redrawAfterSend([]string{"第一行", "第二行"}, 2)
	r := newRig(t, lp)
	_ = r.deliver(t, "第一行\n第二行")
	eq(t, readsBetweenPasteAndEnter(lp), 3, "the read that shows the text ends the wait")

	lp = wide("claude")
	r = newRig(t, lp)
	r.lp.afterTyped = func(lp *livePane) { lp.submit() }
	eq(t, r.deliver(t, "hello there"), Delivered{Kind: Submitted}, "echo already there")
	eq(t, readsBetweenPasteAndEnter(lp), 1, "a proven run never enters the unverified wait")
}

func TestARepasteThatShowsLateIsReadOnceMore(t *testing.T) {
	lp := wide("claude")
	lp.swallowText = true
	seen := 0
	lp.afterRead = func(lp *livePane, _ int) {
		if lp.count("pane.send_text") == 2 {
			seen++
			if seen == 1 {
				lp.swallowText = false
				lp.composer = []string{"Reply with PONG please"}
			}
		}
	}
	r := newRig(t, lp)
	d := r.deliver(t, "Reply with PONG please")
	eq(t, lp.count("pane.send_text"), 2, "pasted once more")
	eq(t, d.Kind != NotAttempted && d != unproven("nothing_typed"), true, "the late frame after the repaste counts")

	lp = wide("claude")
	lp.swallowText = true
	lp.afterTyped = func(lp *livePane) {
		if lp.count("pane.send_text") == 2 {
			lp.swallowText = false
			lp.composer = []string{"Reply with PONG please"}
		}
	}
	r = newRig(t, lp)
	_ = r.deliver(t, "Reply with PONG please")
	eq(t, readsBetweenPasteAndEnter(lp), 1+LatePasteRounds+2, "after a repaste lands one more read looks for the first paste arriving on top of it")
}

func TestACodexRunProvenByItsLogCountsAsRolloutEvidence(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	r.withTranscript(t)
	text := "第一行\n第二行"
	ready, refusal := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, text, r.plan(t, text))
	if refusal != nil {
		t.Fatalf("%+v", *refusal)
	}
	r.lp.composer = []string{"第一行", "第二行"}
	r.lp.submit()
	before := codexrollout.CurrentCounts()
	codex := r.bot
	codex.Kind = "codex"
	d, err := r.s.ConfirmSubmitted(ctx, r.lp, r.run, codex, text, ready)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, d, Delivered{Kind: Submitted}, "log proves it")
	after := codexrollout.CurrentCounts()
	eq(t, after.RolloutFallback, before.RolloutFallback+1, "rollout")
	eq(t, after.ScreenFallback, before.ScreenFallback, "not the screen")
}

func TestTextStillInTheBoxLeavesNoLateProof(t *testing.T) {
	r := newRig(t, wide("claude"))
	r.lp.swallowEnter = true
	eq(t, r.deliver(t, "hello there"), unproven("still_in_box"), "still there")
	eq(t, len(r.late.noted), 0, "the text is visible: nothing to prove later")
}
