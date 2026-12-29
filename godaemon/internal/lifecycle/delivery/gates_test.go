package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeAgyState struct {
	refuse    string
	inserting bool
	screen    string
	asked     int
}

func (a *fakeAgyState) RefuseBeforeTyping(context.Context, Typist, db.Run, string, string) (string, bool) {
	a.asked++
	return a.refuse, a.refuse != ""
}
func (a *fakeAgyState) IsInserting(ports.RunID) bool { return a.inserting }
func (a *fakeAgyState) ScreenRefusal(_ ports.RunID, screen string) (string, bool) {
	if a.screen != "" && strings.Contains(screen, a.screen) {
		return "agy_screen_changed", true
	}
	return "", false
}

const agySurvey = " How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts      Gemini 4 Neon · high\n"
const agyHelp = " Keyboard Shortcuts\n > /   Open slash commands\n  [1-14 of 27 items]\n Keyboard: ↑/↓ Navigate  ←/→ Switch View  esc Close\n"

func agyRig(t *testing.T) (*liveRig, *fakeAgyState) {
	r := newRig(t, wide("agy"))
	st := &fakeAgyState{}
	r.s.AgyScreen, r.s.AgyInsert, r.s.AgyState = fakeAgy{}, fakeAgy{}, st
	return r, st
}

func closesOn(key string) func(lp *livePane, k string) bool {
	return func(lp *livePane, k string) bool {
		if k == key && lp.overlay != "" {
			lp.overlay = ""
			return true
		}
		return false
	}
}

func TestTypeTextRereadsThePaneAndSendsNothingWhenItCannot(t *testing.T) {
	r := newRig(t, wide("claude"))
	r.lp.readFail = func(int) bool { return true }
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("composer_unreadable", true), "unreadable")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing sent")
}

func TestAComposerChangedAfterPrepareIsBusyAndNotTypedInto(t *testing.T) {
	lp := wide("claude")
	lp.composer = []string{"someone else's draft"}
	r := newRig(t, lp)
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("composer_busy", true), "busy")
	eq(t, len(lp.texts)+len(lp.keys), 0, "nothing sent")
}

func TestTheAgyInsertGatesAreTheLastCheckBeforeTyping(t *testing.T) {
	r, st := agyRig(t)
	st.refuse = "agy_busy"
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("agy_busy", true), "refused before typing")
	eq(t, st.asked, 1, "asked")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing sent")

	r, st = agyRig(t)
	st.inserting, st.screen = true, "Antigravity"
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("agy_screen_changed", true), "screen refusal while inserting")
	eq(t, r.lp.count("pane.read"), 2, "reread while inserting")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing sent")

	r, st = agyRig(t)
	st.inserting = true
	r.lp.readFail = func(n int) bool { return n == 2 }
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("composer_unreadable", true), "reread fails")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing sent")

	r, st = agyRig(t)
	st.screen = "Antigravity"
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Ready, true, "screen refusal only applies while inserting")

	r, _ = agyRig(t)
	r.s.AgyState = nil
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("composer_unreadable", true), "unwired agy state")
}

func TestAgyShortcutsHelpOrSurveyBeforeTypingIsDismissedNotTypedInto(t *testing.T) {
	r, _ := agyRig(t)
	r.lp.overlay = agyHelp
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("shortcuts_help_open", true), "help")
	eq(t, strings.Join(r.lp.keys, ","), "esc", "closed with esc")
	eq(t, len(r.lp.texts), 0, "nothing typed")

	r, _ = agyRig(t)
	r.lp.overlay = agySurvey
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, not("feedback_survey_open", true), "survey stays")
	eq(t, strings.Join(r.lp.keys, ","), "0", "skip pressed once")
	eq(t, len(r.lp.texts), 0, "nothing typed")

	r, _ = agyRig(t)
	r.lp.overlay = agySurvey
	r.lp.onKey = closesOn("0")
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Ready, true, "survey skipped, then typed")
	eq(t, strings.Join(r.lp.texts, ""), "hello there", "typed")
	eq(t, strings.Join(r.lp.keys, ","), "0", "no backspace without a stray zero")

	r, _ = agyRig(t)
	r.lp.overlay = agySurvey
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "0" {
			lp.overlay, lp.composer = "", []string{"0"}
			return true
		}
		if k == "backspace" {
			lp.composer = nil
			return true
		}
		return false
	}
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Ready, true, "stray zero removed")
	eq(t, strings.Join(r.lp.keys, ","), "0,backspace", "backspace after a stray zero")
}

func TestASurveyOrShortcutsAfterTypingWhileInsertingIsUnprovenWithNoKey(t *testing.T) {
	for _, overlay := range []string{agySurvey, agyHelp} {
		r, st := agyRig(t)
		st.inserting = true
		r.lp.afterTyped = func(lp *livePane) { lp.overlay = overlay }
		eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, unproven("screen_changed_after_typing"), "inserting")
		eq(t, len(r.lp.keys), 0, "no key while inserting")
	}
}

func TestAgyShortcutsOrSurveyAfterTypingAreDismissed(t *testing.T) {
	r, _ := agyRig(t)
	r.lp.afterTyped = func(lp *livePane) { lp.overlay = agyHelp }
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, Delivered{Kind: NotAttempted, Reason: "shortcuts_help_open", Retry: true, InBox: true}, "help after typing")
	eq(t, strings.Join(r.lp.keys, ","), "esc", "esc")

	r, _ = agyRig(t)
	r.lp.afterTyped = func(lp *livePane) { lp.overlay = agySurvey }
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, Delivered{Kind: NotAttempted, Reason: "feedback_survey_open", Retry: true, InBox: true}, "survey stays after typing")
	eq(t, strings.Join(r.lp.keys, ","), "0", "skip")

	r, _ = agyRig(t)
	r.lp.afterTyped = func(lp *livePane) { lp.overlay = agySurvey }
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "0" {
			lp.overlay = ""
			lp.composer[len(lp.composer)-1] += "0"
			return true
		}
		if k == "backspace" {
			last := lp.composer[len(lp.composer)-1]
			lp.composer[len(lp.composer)-1] = strings.TrimSuffix(last, "0")
			return true
		}
		return false
	}
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Ready, true, "typed text kept")
	eq(t, strings.Join(r.lp.keys, ","), "0,backspace", "stray zero after the typed text removed")
	eq(t, strings.Join(r.lp.composer, ""), "hello there", "only our text")
}

func TestADigitLedClaudePromptWaitsForTheSurvey(t *testing.T) {
	const survey = "⏺ How is Claude doing this session? (optional)\n  1: Bad    2: Fine   3: Good   0: Dismiss\n\n────────────────────\n❯\n────────────────────\n  user | desk | 5h:87%\n"
	r := newRig(t, wide("claude"))
	r.lp.overlay = survey
	eq(t, r.typeText(t, "1. 先做", typed(ProofEchoRow)).Done, not("feedback_survey_open", true), "digit waits")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing typed")
	_ = r.typeText(t, "先做 1.", typed(ProofEchoRow))
	eq(t, len(r.lp.texts) > 0 && r.lp.texts[0] == "先做 1.", true, "other text is typed")
}

func TestAColdResumeMenuAfterTypingIsAcceptedOrLeftUnproven(t *testing.T) {
	cold := fixture(t, "claude-2.1.304-cold-resume-unsent-synthetic.txt")
	for _, c := range []struct {
		resume ClaudeResumeMenu
		want   Typing
	}{
		{nil, done(unproven(ClaudeResumePendingReason))},
		{fakeResume{err: errors.New("moved")}, done(unproven(ClaudeResumePendingReason))},
	} {
		r := newRig(t, wide("claude"))
		r.s.Resume = c.resume
		r.lp.afterTyped = func(lp *livePane) { lp.overlay = cold }
		eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, c.want.Done, "pending")
		eq(t, len(r.lp.keys), 0, "no key")
	}
	r := newRig(t, wide("claude"))
	r.lp.afterTyped = func(lp *livePane) { lp.overlay = cold }
	r.s.Resume = resumeThat(func() { r.lp.overlay = "" })
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Ready, true, "accepted, reread, ready")
}

type resumeThat func()

func (f resumeThat) AcceptIfShown(context.Context, db.Run) error {
	f()
	return nil
}

func TestAColdResumeMenuWhileConfirmingIsAcceptedOrLeftUnproven(t *testing.T) {
	cold := fixture(t, "claude-2.1.304-cold-resume-unsent-synthetic.txt")
	r := newRig(t, wide("claude"))
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "enter" {
			lp.overlay = cold
			return true
		}
		return false
	}
	eq(t, r.deliver(t, "hello there"), unproven(ClaudeResumePendingReason), "no resume menu handler")

	r = newRig(t, wide("claude"))
	shown := false
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "enter" && !shown {
			shown = true
			lp.overlay = cold
			return true
		}
		return false
	}
	r.s.Resume = resumeThat(func() { r.lp.overlay = ""; r.lp.submit() })
	eq(t, r.deliver(t, "hello there"), Delivered{Kind: Submitted}, "accepted, then proven")
	eq(t, strings.Join(r.lp.keys, ","), "enter", "no extra Enter")
}

func TestAnEmptyBoxWithGrownEvidenceIsSubmittedWithoutEnter(t *testing.T) {
	r := newRig(t, wide("claude"))
	r.lp.afterTyped = func(lp *livePane) { lp.submit() }
	d := r.deliver(t, "hello there")
	eq(t, d, Delivered{Kind: Submitted}, "submitted by the paste")
	eq(t, len(r.lp.keys), 0, "no Enter")

	r = newRig(t, wide("claude"))
	r.lp.afterTyped = func(lp *livePane) { lp.composer = nil }
	eq(t, r.deliver(t, "hello there"), unproven("nothing_typed"), "empty box without evidence")
	eq(t, len(r.lp.keys), 0, "no Enter")
}

func TestAnUnreadableBoxAfterTypingIsUnprovenWithoutEnter(t *testing.T) {
	r := newRig(t, wide("claude"))
	r.lp.afterTyped = func(lp *livePane) { lp.overlay = "garbage" }
	eq(t, r.typeText(t, "hello there", typed(ProofEchoRow)).Done, unproven("composer_unreadable"), "unreadable")
	eq(t, len(r.lp.keys), 0, "no key")
}

func TestTheThreeTruncatedAgyPathsNeverPressEnter(t *testing.T) {
	text := fixture(t, "agy-mid.sent.txt")
	r, st := agyRig(t)
	st.inserting = true
	r.lp.dropHeadOver = 100
	eq(t, r.typeText(t, text, typed(ProofEchoRow)).Done, unproven("paste_truncated_inserting"), "inserting")
	eq(t, len(r.lp.keys), 0, "no key while inserting")

	r, _ = agyRig(t)
	r.lp.afterTyped = func(lp *livePane) { lp.composer = []string{"別人打的字"} }
	eq(t, r.typeText(t, text, typed(ProofEchoRow)).Done, unproven("paste_truncated_foreign"), "foreign")
	eq(t, len(r.lp.keys), 0, "someone else's text is not cleared")

	r, _ = agyRig(t)
	r.lp.dropHeadOver = 100
	r.lp.onKey = func(*livePane, string) bool { return true }
	eq(t, r.typeText(t, text, typed(ProofEchoRow)).Done, unproven("paste_truncated_uncleared"), "uncleared")
	eq(t, strings.Contains(strings.Join(r.lp.keys, ","), "enter"), false, "no Enter")
	eq(t, strings.Count(strings.Join(r.lp.keys, ","), "ctrl+u") > 0, true, "tried ctrl+u")
}

func TestAClaudeTruncatedPasteThatWillNotClearIsUnproven(t *testing.T) {
	r := pasteRig(t, "claude", 100)
	r.lp.onKey = func(_ *livePane, k string) bool { return k == "ctrl+c" }
	text := strings.Join(rustLines(longPaste())[:20], "\n")
	eq(t, r.deliver(t, text), unproven("paste_truncated_uncleared"), "uncleared")
	eq(t, strings.Contains(strings.Join(r.lp.keys, ","), "enter"), false, "no Enter")
}

func TestInvisibleCharsReviewIsNeverAnsweredWithEnter(t *testing.T) {
	r := newRig(t, wide("claude"))
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "enter" {
			lp.notice = "Removed 1 invisible character · review and press Enter to send"
			return true
		}
		return false
	}
	eq(t, r.deliver(t, "hello there"), unproven("invisible_chars_review"), "review")
	eq(t, strings.Join(r.lp.keys, ","), "enter", "one Enter only")
}

const codexMenu = "no matches\n\n  enter insert · esc close\n\n"

func codexRig(t *testing.T, draft string) *liveRig {
	r := newRig(t, wide("codex"))
	r.lp.afterTyped = func(lp *livePane) { lp.overlay = codexMenu + lp.renderPlain() }
	return r
}

func (lp *livePane) renderPlain() string {
	o := lp.overlay
	lp.overlay = ""
	s := lp.render()
	lp.overlay = o
	return s
}

func TestTheCodexCompletionMenuIsClosedOnlyOverOurDraft(t *testing.T) {
	text := "第一行\n第二行 $AM_OUTBOX"
	r := codexRig(t, text)
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "escape" {
			lp.overlay = ""
			return true
		}
		return false
	}
	eq(t, r.typeText(t, text, typed(ProofUnverified)).Ready, true, "menu closed over our draft")
	eq(t, strings.Join(r.lp.keys, ","), "escape", "one Escape")

	r = codexRig(t, text)
	r.lp.onKey = func(*livePane, string) bool { return true }
	eq(t, r.typeText(t, text, typed(ProofUnverified)).Done, unproven("codex_completion_unresolved"), "menu stays open")
	eq(t, strings.Join(r.lp.keys, ","), "escape", "one Escape, no Enter")

	r = codexRig(t, text)
	r.lp.afterTyped = func(lp *livePane) { lp.overlay = codexMenu + "› 別人的草稿\n\n  gpt-6-astra low · ~/proj\n" }
	eq(t, r.typeText(t, text, typed(ProofUnverified)).Done.Kind == Unproven, true, "draft not ours")
	eq(t, len(r.lp.keys), 0, "no Escape over someone else's draft")

	r = codexRig(t, text)
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "escape" {
			lp.overlay, lp.composer = "", []string{"第一行"}
			return true
		}
		return false
	}
	eq(t, r.typeText(t, text, typed(ProofUnverified)).Done, unproven("codex_completion_unresolved"), "draft changed under the menu")
	eq(t, strings.Join(r.lp.keys, ","), "escape", "no Enter after the draft changed")
}

func TestSubmitLandedReadsTheEvidenceTheBoxAndTheSession(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	path := r.withTranscript(t)
	plan := r.plan(t, "第一行\n第二行")
	ready, refusedReady := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, "第一行\n第二行", plan)
	if refusedReady != nil {
		t.Fatalf("%+v", *refusedReady)
	}
	r.lp.composer = []string{"第一行", "第二行"}
	r.lp.submit()
	got, d := r.s.SubmitLanded(ctx, r.lp, r.run, r.bot, "第一行\n第二行", ready)
	eq(t, got == LandedYes && d.Kind == Submitted, true, "transcript proves it")

	execSQL(t, r.store, "UPDATE runs SET native_session_id = 'sess-2' WHERE id = 'r1'")
	r.lp.composer = []string{"第一行", "第二行"}
	got, _ = r.s.SubmitLanded(ctx, r.lp, r.run, r.bot, "第一行\n第二行", ready)
	eq(t, got, LandedNo, "another session's log does not count; the box still holds it")
	_ = path

	r = newRig(t, wide("grok"))
	r.lp.composer = nil
	got, d = r.s.SubmitLanded(ctx, r.lp, r.run, r.bot, "x\ny", typed(ProofUnverified))
	eq(t, got == LandedYes && d.Kind == Unverified, true, "empty box without evidence is unverified")

	r = newRig(t, wide("claude"))
	r.lp.transcript = []string{"❯ hello there"}
	got, d = r.s.SubmitLanded(ctx, r.lp, r.run, r.bot, "hello there", typed(ProofEchoRow))
	eq(t, got == LandedYes && d.Kind == Submitted, true, "echo row grew")

	r = newRig(t, wide("claude"))
	got, _ = r.s.SubmitLanded(ctx, r.lp, r.run, r.bot, "hello there", typed(ProofEchoRow))
	eq(t, got, LandedUnknown, "empty box, no echo")

	r = newRig(t, wide("claude"))
	r.lp.readFail = func(int) bool { return true }
	got, _ = r.s.SubmitLanded(ctx, r.lp, r.run, r.bot, "hello there", typed(ProofEchoRow))
	eq(t, got, LandedUnknown, "unreadable")
	eq(t, r.lp.reads, SubmitChecks, "tried every check")
}

func TestRetrySubmitReadyOnlyForCodexAndOnlyOverOurDraft(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	ok, err := r.s.RetrySubmitReady(ctx, r.lp, "claude", "x", typed(ProofEchoRow))
	eq(t, ok && err == nil, true, "other kinds always ready")
	eq(t, r.lp.reads, 0, "no read")

	text := "第一行\n第二行"
	r = newRig(t, wide("codex"))
	r.lp.readFail = func(int) bool { return true }
	_, err = r.s.RetrySubmitReady(ctx, r.lp, "codex", text, typed(ProofUnverified))
	eq(t, err != nil, true, "read error")

	r = newRig(t, wide("codex"))
	r.lp.composer = []string{"別人的草稿"}
	ok, _ = r.s.RetrySubmitReady(ctx, r.lp, "codex", text, typed(ProofUnverified))
	eq(t, ok, false, "not our draft")

	r = newRig(t, wide("codex"))
	r.lp.composer = []string{"第一行", "第二行"}
	ok, _ = r.s.RetrySubmitReady(ctx, r.lp, "codex", text, typed(ProofUnverified))
	eq(t, ok, true, "our draft")
	eq(t, len(r.lp.keys), 0, "no menu, no key")

	r = newRig(t, wide("codex"))
	r.lp.composer = []string{"第一行", "第二行"}
	r.lp.overlay = codexMenu + r.lp.renderPlain()
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "escape" {
			lp.overlay = ""
			return true
		}
		return false
	}
	ok, _ = r.s.RetrySubmitReady(ctx, r.lp, "codex", text, typed(ProofUnverified))
	eq(t, ok, true, "menu closed")
	eq(t, strings.Join(r.lp.keys, ","), "escape", "escape")
}

func TestAgyClearingStopsOnceTheComposerIsNoLongerOurs(t *testing.T) {
	text := fixture(t, "agy-mid.sent.txt")
	r, _ := agyRig(t)
	r.lp.dropHeadOver = 100
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "ctrl+u" {
			lp.composer = []string{"別人打的字"}
			return true
		}
		return false
	}
	eq(t, r.typeText(t, text, typed(ProofEchoRow)).Done, unproven("paste_truncated_uncleared"), "uncleared")
	eq(t, strings.Count(strings.Join(r.lp.keys, ","), "ctrl+u"), 1, "one ctrl+u, then hands off")
}

func TestRetrySubmitReadyRefusesTheInvisibleCharsReview(t *testing.T) {
	text := "第一行\n第二行"
	r := newRig(t, wide("codex"))
	r.lp.composer = []string{"第一行", "第二行"}
	r.lp.overlay = r.lp.renderPlain() + "Removed 1 invisible character · review and press Enter to send\n"
	ok, _ := r.s.RetrySubmitReady(context.Background(), r.lp, "codex", text, typed(ProofUnverified))
	eq(t, ok, false, "review notice")
	r.lp.overlay = ""
	ok, _ = r.s.RetrySubmitReady(context.Background(), r.lp, "codex", text, typed(ProofUnverified))
	eq(t, ok, true, "same draft without the notice")
}

func TestAnUnreadableSessionNeverCountsTheTranscriptAsProof(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	r.withTranscript(t)
	text := "第一行\n第二行"
	ready, not := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, text, r.plan(t, text))
	if not != nil {
		t.Fatalf("%+v", *not)
	}
	eq(t, ready.Proof.Kind, ProofTranscript, "transcript proof")
	ty := r.typeText(t, text, ready)
	eq(t, ty.Ready, true, "typed")
	if err := PressSubmit(ctx, r.lp, ty.Typed); err != nil {
		t.Fatal(err)
	}
	r.s.Store = nil
	d, err := r.s.ConfirmSubmitted(ctx, r.lp, r.run, r.bot, text, ty.Typed)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, d, unproven("not_proven_submitted"), "the grown transcript is not proof without the session")
}

func TestACompletionMenuThatWillNotCloseStopsTheRetryEnter(t *testing.T) {
	r := newRig(t, wide("codex"))
	r.lp.onKey = func(lp *livePane, k string) bool {
		if k == "enter" {
			lp.overlay = codexMenu + lp.renderPlain()
		}
		return true
	}
	d := r.deliver(t, "第一行\n第二行")
	eq(t, d.Kind, Unproven, "unproven")
	eq(t, strings.Join(r.lp.keys, ","), "enter,escape", "one Escape, no retry Enter")
}

func TestAStartingAgyWaitsLongerOnlyWhileItSignsIn(t *testing.T) {
	signing := "Antigravity CLI\n⠋ Signing in...\n"
	if got := readyBudget("agy", signing, false); got != youngRunReadyWait {
		t.Fatalf("signing in: %v", got)
	}
	if got := readyBudget("agy", "Antigravity CLI\nhello\n", false); got != unreadableRetryWait {
		t.Fatalf("settled agy: %v", got)
	}
	if got := readyBudget("claude", "", true); got != youngRunReadyWait {
		t.Fatalf("young claude: %v", got)
	}
	if got := readyBudget("claude", "", false); got != unreadableRetryWait {
		t.Fatalf("old claude: %v", got)
	}
}
