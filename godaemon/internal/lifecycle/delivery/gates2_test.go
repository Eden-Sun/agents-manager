package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type unreadableLog struct{ ports.LocalFS }

func (unreadableLog) OpenRegular(context.Context, string) (ports.FileHandle, error) {
	return nil, errors.New("permission denied")
}

func TestAReadErrorBeforeTypingIsNeverTrustedEvenWithAScreen(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	plan := r.plan(t, "hello there")
	r.lp.readFail = func(int) bool { return true }
	_, refusal := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, "hello there", plan)
	eq(t, refusal != nil && *refusal == not_("composer_unreadable"), true, "prepare")

	r = newRig(t, wide("claude"))
	r.lp.readFail = func(int) bool { return true }
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("composer_unreadable", true), "type")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing sent though the failed read showed an empty box")

	r, st := agyRig(t)
	st.inserting = true
	r.lp.readFail = func(n int) bool { return n == 2 }
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("composer_unreadable", true), "agy reread")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing sent")
}

func not_(reason string) Delivered { return *notAttempted(reason) }

func TestAnEvidenceBaselineThatCannotBeReadStopsBeforeTyping(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	r.withTranscript(t)
	text := "第一行\n第二行"
	plan := r.plan(t, text)
	eq(t, plan.Proof.Kind, ProofTranscript, "transcript proof")
	r.s.Files = unreadableLog{r.s.Files}
	_, not := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, text, plan)
	eq(t, not != nil && *not == not_("transcript_unreadable"), true, "stat works, the read does not")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing typed")
}

func TestASecurityBannerOverOurDraftIsNotReadyAfterEscape(t *testing.T) {
	lines := strings.Split(rustFixture(t, "codex-0.159.3-security-setup-banner.txt"), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "› Ask Codex") {
			lines[i] = "› hello world"
		}
	}
	screen := strings.Join(lines, "\n")
	eq(t, ComposerStillHolds("codex", screen, "hello world"), true, "our draft is there")
	eq(t, CodexCompletionOpen(screen), false, "no menu")
	eq(t, CodexDraftReadyAfterEscape(screen, "hello world"), false, "the banner would take the Enter")
}

func TestAPrepareRefusalStopsBeforeTheBaselineAndTyping(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	r.withTranscript(t)
	text := "第一行\n第二行"
	plan := r.plan(t, text)
	r.lp.composer = []string{"someone else's draft"}
	marks := &countHistory{}
	r.s.History = marks
	_, not := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, text, plan)
	eq(t, not != nil && not.Reason == "composer_busy", true, "busy")
	eq(t, marks.marks, 0, "no history mark for a refused prepare")
}

type countHistory struct {
	marks  int
	landed int
	at     int
}

func (h *countHistory) Mark(context.Context, db.Bot, db.Run) (any, bool) {
	h.marks++
	return "m", true
}

func (h *countHistory) Landed(context.Context, any, string) bool {
	h.landed++
	return h.at > 0 && h.landed >= h.at
}

func TestAfterTheColdResumeMenuIsAcceptedTheScreenIsReadAgain(t *testing.T) {
	ctx := context.Background()
	cold := fixture(t, "claude-2.1.304-cold-resume-unsent-synthetic.txt")
	r := newRig(t, wide("claude"))
	shown := false
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "enter" && !shown {
			shown = true
			lp.overlay = cold
			return true
		}
		return false
	}
	r.s.Resume = resumeThat(func() { r.lp.overlay = "" })
	h := &countHistory{}
	r.s.History = h
	ready := typed(ProofUnverified)
	ready.mark = "m"
	d, err := r.s.TypePrepared(ctx, r.lp, r.run, r.bot, "hello there", ready)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, strings.Join(r.lp.keys, ","), "enter,enter", "after accepting, our text still in the box gets its one retry")
	eq(t, d.Kind, Unverified, "then the box is empty")
	eq(t, h.landed, 2, "the menu screen itself is never judged: only the two reads after accepting")
}

func TestAnEmptyBoxWithoutEvidenceYetKeepsPollingForProof(t *testing.T) {
	r := newRig(t, wide("claude"))
	r.lp.hideEcho = true
	r.lp.afterRead = func(lp *livePane, n int) {
		if lp.count("pane.send_keys") > 0 && n >= 4 {
			lp.hideEcho = false
			lp.transcript = append(lp.transcript, "❯ hello there")
		}
	}
	eq(t, r.deliver(t, "hello there"), Delivered{Kind: Submitted}, "echo that shows up later still proves it")
}

func TestHistoryThatLandsOnlyAtTheLastReadDoesNotOverrideTextStillInTheBox(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("codex"))
	r.lp.swallowEnter = true
	h := &countHistory{at: SubmitChecks + 1}
	r.s.History = h
	ready := typed(ProofUnverified)
	ready.mark = "m"
	d, err := r.s.TypePrepared(ctx, r.lp, r.run, r.bot, "hello there", ready)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, d, unproven("still_in_box"), "history landed late but our text is still there")
}

func TestSubmitLandedIgnoresAGrownLogFromAnotherSession(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	r.withTranscript(t)
	text := "第一行\n第二行"
	ready, not := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, text, r.plan(t, text))
	if not != nil {
		t.Fatalf("%+v", *not)
	}
	r.lp.composer = []string{"第一行", "第二行"}
	r.lp.submit()
	execSQL(t, r.store, "UPDATE runs SET native_session_id = 'sess-2' WHERE id = 'r1'")
	got, _ := r.s.SubmitLanded(ctx, r.lp, r.run, r.bot, text, ready)
	eq(t, got, LandedUnknown, "the box is empty and the log grew, but in another session")
}
