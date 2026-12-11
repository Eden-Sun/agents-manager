package delivery

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAHookReviewMissingAnOptionOrWithAFarFooterIsNotOpen(t *testing.T) {
	review := fixture(t, "codex-0.169.1-hooks-review.txt")
	eq(t, ReviewOpen(strings.Replace(review, "1. Review hooks", "1. Something else", 1)), false, "no option one")
	swapped := strings.Replace(strings.Replace(review, "  2. Trust all and continue\n", "", 1), "     won't run)\n", "     won't run)\n  2. Trust all and continue\n", 1)
	eq(t, ReviewOpen(swapped), false, "options out of order")
	short := withoutLinesContaining(withoutLinesContaining(withoutLinesContaining(review, "are new or changed"), "outside the sandbox"), "after you trust")
	eq(t, ReviewOpen(short), true, "short intro still open")
	eq(t, ReviewOpen(strings.Replace(short, "     won't run)\n", "     won't run)\n\n\n\n", 1)), false, "footer too far below option three")
}

func TestACwdPromptWithoutTheSessionLineIsNotOpen(t *testing.T) {
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	eq(t, CwdPromptOpen(withoutLinesContaining(fork, "Session = latest cwd")), false, "no session line")
}

func TestAFollowupArrowWithoutTheQueuedHeaderIsNotAQueue(t *testing.T) {
	eq(t, CodexHasQueuedFollowup("• Working\n  ↳ a quoted arrow\n\n› \n  gpt-5 · ~/p\n"), false, "arrow only")
}

func TestAnAgyDialogOrAClaudeResumeMenuMakesTheBoxUnready(t *testing.T) {
	agyIdle := "──────\n>\n──────\n? for shortcuts                Gemini 3.8 Flash · high\n"
	eq(t, Recognizers{AgyBlockingDialog: func(string) bool { return false }}.BoxState("agy", agyIdle), composer.BoxEmpty, "agy idle")
	r := Recognizers{AgyBlockingDialog: func(string) bool { return true }}
	eq(t, r.BoxState("agy", agyIdle), composer.BoxUnready, "agy dialog")
	menu := "---\n❯ 1. Yes\n  2. No\n---"
	eq(t, composer.BoxStateFor("claude", menu) != composer.BoxUnready, true, "composer alone does not see the menu")
	eq(t, Recognizers{}.BoxState("claude", menu), composer.BoxUnready, "open menu")
	eq(t, Recognizers{}.BoxStateWithin("claude", menu, 40), composer.BoxUnready, "open menu within")
	eq(t, Services{}.recognizers().BoxState("agy", agyIdle), composer.BoxUnready, "agy screen reader not wired")
}

func TestAnAgyScreenWithoutAComposerIsNotOurs(t *testing.T) {
	eq(t, AgyComposerIsOurs("", "hello"), false, "empty screen")
	eq(t, AgyComposerIsOurs("just output\n", "hello"), false, "no composer")
}

func TestARefreshThatCannotReachThePaneKeepsThePendingReason(t *testing.T) {
	ctx := context.Background()
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	cold := fixture(t, "claude-2.1.304-cold-resume-unsent-synthetic.txt")
	host := &fakeHost{pane: &fakePane{screens: []string{codexEmpty}}}
	s := Services{Notices: &fakeNotices{}, CwdPrompt: fakeCwd{}, Resume: fakeResume{}, Host: host}
	noPane := db.Run{ID: "r1"}
	notAttemptedWith(t, s.ComposerReady(ctx, noPane, "codex", fork), CodexCwdPromptReason, true)
	notAttemptedWith(t, s.ComposerReady(ctx, noPane, "claude", cold), ClaudeResumePendingReason, true)
	host.paneErr = errors.New("host gone")
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "codex", fork), CodexCwdPromptReason, true)
	host.paneErr = nil
	host.pane = &fakePane{screens: []string{codexEmpty}, readErr: errors.New("read failed")}
	notAttemptedWith(t, s.ComposerReady(ctx, runWithPane(), "codex", fork), CodexCwdPromptReason, true)
}

func TestAQueuedFollowupAboveAnEmptyCodexBoxIsBusy(t *testing.T) {
	s := Services{Notices: &fakeNotices{}}
	screen := "• Done.\n\n  Queued follow-up inputs\n  ↳ next\n\n› \n\n  gpt-5 · ~/project\n"
	eq(t, CodexHasQueuedFollowup(screen), true, "queued")
	notAttemptedWith(t, s.ComposerReady(context.Background(), runWithPane(), "codex", screen), "composer_busy", true)
}

func TestAPromptTooLongToProveIsNeverPlanned(t *testing.T) {
	s := newPlanServices(&fakeHost{hostLocal: true})
	pane := &fakePane{screens: []string{claudeEmpty}}
	_, d := s.PlanDelivery(context.Background(), pane, runWithPane(), db.Bot{Kind: "claude"}, strings.Repeat("x", MaxProvableChars+1), false, false)
	eq(t, d != nil && d.Reason == "prompt_too_long_to_prove", true, "refused")
	eq(t, pane.reads, 0, "screen not read")
}

func TestACompletionCheckWithoutACodexComposerIsClosed(t *testing.T) {
	eq(t, CodexCompletionOpen(""), false, "empty")
	eq(t, CodexCompletionOpen("plain output\n"), false, "no composer")
	eq(t, CodexCompletionOpen("mod  switch model\n› /mo\n\n  gpt-5 · ~/project\n"), false, "row above is not a slash option")
}

type statFailsOnce struct {
	ports.LocalFS
	failed bool
}

func (s *statFailsOnce) Stat(ctx context.Context, path string) (fs.FileInfo, error) {
	if !s.failed {
		s.failed = true
		return nil, errors.New("stat failed")
	}
	return s.LocalFS.Stat(ctx, path)
}

func TestATranscriptThatCannotBeMeasuredStopsBeforeTyping(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, wide("claude"))
	r.withTranscript(t)
	text := "第一行\n第二行"
	plan := r.plan(t, text)
	eq(t, plan.Proof.Kind, ProofTranscript, "transcript proof")
	r.s.Files = &statFailsOnce{LocalFS: r.s.Files}
	_, not := r.s.PrepareDelivery(ctx, r.lp, r.run, r.bot, text, plan)
	eq(t, not != nil && *not == not_("transcript_unreadable"), true, "length unknown")
	eq(t, len(r.lp.texts)+len(r.lp.keys), 0, "nothing typed")
}
